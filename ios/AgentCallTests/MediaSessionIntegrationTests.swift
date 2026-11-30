import Network
import XCTest
@testable import AgentCall

/// Runs MediaSession (real URLSessionWebSocketTask) against an in-process
/// WebSocket server on 127.0.0.1 built with Network.framework.
final class MediaSessionIntegrationTests: XCTestCase {
    /// Minimal WebSocket server: one connection at a time, records frames.
    final class LocalServer {
        private let listener: NWListener
        private(set) var connections: [NWConnection] = []
        var onText: ((String) -> Void)?
        var onBinary: ((Data) -> Void)?

        init() throws {
            let params = NWParameters.tcp
            let ws = NWProtocolWebSocket.Options()
            ws.autoReplyPing = true
            params.defaultProtocolStack.applicationProtocols.insert(ws, at: 0)
            listener = try NWListener(using: params, on: .any)
        }

        func start(ready: @escaping (UInt16) -> Void) {
            listener.stateUpdateHandler = { [weak self] state in
                if case .ready = state, let port = self?.listener.port { ready(port.rawValue) }
            }
            listener.newConnectionHandler = { [weak self] connection in
                self?.connections.append(connection)
                connection.start(queue: .main)
                self?.receive(on: connection)
            }
            listener.start(queue: .main)
        }

        func stop() {
            connections.forEach { $0.cancel() }
            listener.cancel()
        }

        /// Drops the current connection (to exercise reconnect).
        func dropCurrent() {
            connections.last?.cancel()
        }

        func sendText(_ text: String) {
            send(Data(text.utf8), opcode: .text)
        }

        func sendBinary(_ data: Data) {
            send(data, opcode: .binary)
        }

        private func send(_ data: Data, opcode: NWProtocolWebSocket.Opcode) {
            let meta = NWProtocolWebSocket.Metadata(opcode: opcode)
            let context = NWConnection.ContentContext(identifier: "frame", metadata: [meta])
            connections.last?.send(content: data, contentContext: context, isComplete: true, completion: .contentProcessed { _ in })
        }

        private func receive(on connection: NWConnection) {
            connection.receiveMessage { [weak self] data, context, _, error in
                guard let self else { return }
                if let data, let meta = context?.protocolMetadata(definition: NWProtocolWebSocket.definition) as? NWProtocolWebSocket.Metadata {
                    switch meta.opcode {
                    case .text: self.onText?(String(decoding: data, as: UTF8.self))
                    case .binary: self.onBinary?(data)
                    default: break
                    }
                }
                if error == nil, connection.state == .ready { self.receive(on: connection) }
            }
        }
    }

    final class Recorder: MediaSessionDelegate {
        var messages: [IncomingMessage] = []
        var audio: [Data] = []
        var failure: String?
        var onMessage: ((IncomingMessage) -> Void)?

        func mediaSession(_ session: MediaSession, didReceive message: IncomingMessage) {
            messages.append(message)
            onMessage?(message)
        }

        func mediaSession(_ session: MediaSession, didReceiveAudio data: Data) {
            audio.append(data)
        }

        func mediaSession(_ session: MediaSession, didFail reason: String) {
            failure = reason
        }
    }

    private func startServer() throws -> (LocalServer, URL) {
        let server = try LocalServer()
        let ready = expectation(description: "listener ready")
        var port: UInt16 = 0
        server.start { p in
            port = p
            ready.fulfill()
        }
        wait(for: [ready], timeout: 5)
        let url = try XCTUnwrap(MediaSession.connectURL(wsURL: URL(string: "ws://127.0.0.1:\(port)/v1/media/c_TEST")!, token: "tok"))
        return (server, url)
    }

    private func object(_ text: String) -> [String: Any] {
        (try? JSONSerialization.jsonObject(with: Data(text.utf8))) as? [String: Any] ?? [:]
    }

    func testHelloControlAudioAndClose() throws {
        let (server, url) = try startServer()
        defer { server.stop() }
        var texts: [String] = []
        var binaries: [Data] = []
        var waiters: [(String, XCTestExpectation)] = []
        server.onText = { text in
            texts.append(text)
            let type = self.object(text)["type"] as? String ?? ""
            for (wanted, exp) in waiters where wanted == type { exp.fulfill() }
        }
        let gotAudio = expectation(description: "uplink audio")
        server.onBinary = { data in
            binaries.append(data)
            gotAudio.fulfill()
        }
        func expectServer(_ type: String) -> XCTestExpectation {
            let exp = expectation(description: "server got \(type)")
            waiters.append((type, exp))
            return exp
        }

        let recorder = Recorder()
        let session = MediaSession(url: url) {
            .hello(callID: "c_TEST", attempt: 3, appVersion: "1.0.0", state: .ringing)
        }
        session.delegate = recorder

        let hello = expectServer("hello")
        session.connect()
        wait(for: [hello], timeout: 5)
        let helloObject = object(texts[0])
        XCTAssertEqual(helloObject["call_id"] as? String, "c_TEST")
        XCTAssertEqual(helloObject["attempt"] as? Int, 3)
        XCTAssertEqual(helloObject["state"] as? String, "ringing")

        // Server ping → app pong (handled inside MediaSession).
        let pong = expectServer("pong")
        server.sendText(#"{"type":"ping"}"#)
        wait(for: [pong], timeout: 5)

        // Control + downlink audio; unknown types are not forwarded.
        let gotPlayEnd = expectation(description: "play_end delivered")
        recorder.onMessage = { if case .playEnd = $0 { gotPlayEnd.fulfill() } }
        server.sendText(#"{"type":"play_start","seq":1,"sample_rate":24000}"#)
        server.sendBinary(Data(count: 4800))
        server.sendText(#"{"type":"future_thing","x":1}"#)
        server.sendText(#"{"type":"play_end","seq":1}"#)
        wait(for: [gotPlayEnd], timeout: 5)
        XCTAssertEqual(recorder.messages, [.playStart(seq: 1, sampleRate: 24000), .playEnd(seq: 1)])
        XCTAssertEqual(recorder.audio.map(\.count), [4800])

        // App → server control and audio.
        let answered = expectServer("answered")
        session.send(.answered)
        session.sendAudio(Data(count: 640))
        wait(for: [answered, gotAudio], timeout: 5)
        XCTAssertEqual(binaries.first?.count, 640)

        // Final message goes out before the close.
        let ended = expectServer("ended")
        session.close(sending: .ended(reason: .userHangup, detail: nil))
        wait(for: [ended], timeout: 5)
        XCTAssertEqual(object(texts.last ?? "")["reason"] as? String, "user_hangup")
        XCTAssertTrue(session.isClosed)
        XCTAssertNil(recorder.failure)
    }

    func testReconnectsAndSaysHelloAgain() throws {
        let (server, url) = try startServer()
        defer { server.stop() }
        var hellos = 0
        let firstHello = expectation(description: "first hello")
        let secondHello = expectation(description: "second hello")
        server.onText = { text in
            guard self.object(text)["type"] as? String == "hello" else { return }
            hellos += 1
            if hellos == 1 { firstHello.fulfill() }
            if hellos == 2 { secondHello.fulfill() }
        }
        var state: HelloState = .ringing
        let recorder = Recorder()
        let session = MediaSession(url: url) {
            .hello(callID: "c_TEST", attempt: 1, appVersion: "1.0.0", state: state)
        }
        session.delegate = recorder
        session.connect()
        wait(for: [firstHello], timeout: 5)

        state = .active
        server.dropCurrent()
        // First reconnect waits 1 s.
        wait(for: [secondHello], timeout: 6)
        XCTAssertNil(recorder.failure)
        session.close()
    }

    /// CallKit refused the call: hello(ringing), then ended(blocked, detail), then close.
    func testBlockedCallSendsHelloThenEndedBlocked() throws {
        let (server, url) = try startServer()
        defer { server.stop() }
        var texts: [String] = []
        let gotEnded = expectation(description: "ended received")
        server.onText = { text in
            texts.append(text)
            if self.object(text)["type"] as? String == "ended" { gotEnded.fulfill() }
        }
        var comps = try XCTUnwrap(URLComponents(url: url, resolvingAgainstBaseURL: false))
        comps.query = nil
        let push = CallPush(
            callID: "c_BLOCKED", attempt: 2, callerName: "Hermes", handle: "agentcall", handleType: .generic,
            mode: "text", priority: "urgent", ringTimeout: 45, alarmAt: nil,
            wsURL: try XCTUnwrap(comps.url), callToken: "tok"
        )
        let session = try XCTUnwrap(MediaSession.notifyBlocked(push: push, detail: "filteredByDoNotDisturb", appVersion: "1.0.0"))
        XCTAssertTrue(session.isClosed, "no reconnects after a blocked report")
        wait(for: [gotEnded], timeout: 5)

        let objects = texts.map(object)
        XCTAssertEqual(objects.compactMap { $0["type"] as? String }, ["hello", "ended"])
        XCTAssertEqual(objects[0]["call_id"] as? String, "c_BLOCKED")
        XCTAssertEqual(objects[0]["attempt"] as? Int, 2)
        XCTAssertEqual(objects[0]["state"] as? String, "ringing")
        XCTAssertEqual(objects[1]["reason"] as? String, "blocked")
        XCTAssertEqual(objects[1]["detail"] as? String, "filteredByDoNotDisturb")
    }

    func testGivesUpWhenServerIsGone() throws {
        let (server, url) = try startServer()
        server.stop()
        let recorder = Recorder()
        let session = MediaSession(url: url) {
            .hello(callID: "c_TEST", attempt: 1, appVersion: "1.0.0", state: .ringing)
        }
        session.delegate = recorder
        session.connect()
        // Initial attempt + 3 reconnects at 1, 2, 4 s.
        let deadline = Date().addingTimeInterval(12)
        while recorder.failure == nil && Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.1))
        }
        XCTAssertNotNil(recorder.failure)
        XCTAssertTrue(session.isClosed)
    }
}
