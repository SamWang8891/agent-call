import CallKit
import XCTest
@testable import AgentCall

/// Answers every request with a canned status and body, and records it.
final class StubURLProtocol: URLProtocol {
    static var status = 201
    static var body = Data()
    static var lastRequest: URLRequest?
    static var lastBody: Data?

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        Self.lastRequest = request
        Self.lastBody = request.httpBody ?? Self.read(request.httpBodyStream)
        let response = HTTPURLResponse(url: request.url!, statusCode: Self.status, httpVersion: "HTTP/1.1",
                                       headerFields: ["Content-Type": "application/json"])!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Self.body)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}

    /// URLSession hands the body to protocols as a stream.
    private static func read(_ stream: InputStream?) -> Data? {
        guard let stream else { return nil }
        stream.open()
        defer { stream.close() }
        var data = Data()
        var buffer = [UInt8](repeating: 0, count: 1024)
        while stream.hasBytesAvailable {
            let n = stream.read(&buffer, maxLength: buffer.count)
            if n <= 0 { break }
            data.append(buffer, count: n)
        }
        return data
    }
}

/// Callback sessions: POST /v1/devices/{id}/callback and the media sequence.
final class CallbackTests: XCTestCase {
    override func tearDown() {
        CallManager.shared.endAllCallsForTesting()
    }

    let creds = DeviceCredentials(serverURL: "https://agentcall.example.com", deviceID: "d_01JD8Y2K3M4N5P6Q7R8S9T0V1W",
                                          deviceSecret: "s3cret", name: "sam-iphone")

    func stubbedClient(status: Int, json: String) -> APIClient {
        StubURLProtocol.status = status
        StubURLProtocol.body = Data(json.utf8)
        StubURLProtocol.lastRequest = nil
        StubURLProtocol.lastBody = nil
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubURLProtocol.self]
        return APIClient(session: URLSession(configuration: config))
    }

    // MARK: - HTTP

    func testCallbackRequestAndResponse() async throws {
        let api = stubbedClient(status: 201, json: #"{"call_id":"c_CB","ws_url":"wss://agentcall.example.com/v1/media/c_CB","call_token":"tok.sig","missed":2}"#)
        let response = try await api.callback(creds)
        XCTAssertEqual(response, APIClient.CallbackResponse(callID: "c_CB", wsURL: "wss://agentcall.example.com/v1/media/c_CB", callToken: "tok.sig", missed: 2))

        let request = try XCTUnwrap(StubURLProtocol.lastRequest)
        XCTAssertEqual(request.httpMethod, "POST")
        XCTAssertEqual(request.url?.absoluteString, "https://agentcall.example.com/v1/devices/d_01JD8Y2K3M4N5P6Q7R8S9T0V1W/callback")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "Bearer s3cret")
        XCTAssertNil(request.httpBody)
        XCTAssertNil(request.httpBodyStream)
    }

    func testBusyMapsToTheBusyMessage() async {
        let api = stubbedClient(status: 409, json: #"{"error":{"code":"device_busy","message":"a call is running"}}"#)
        do {
            _ = try await api.callback(creds)
            XCTFail("expected an error")
        } catch {
            let apiError = error as? APIClient.APIError
            XCTAssertEqual(apiError?.status, 409)
            XCTAssertEqual(apiError?.code, "device_busy")
            XCTAssertEqual(CallManager.callbackErrorMessage(error), "目前有通話進行中")
        }
    }

    func testOtherErrorsGetAShortMessage() async {
        let api = stubbedClient(status: 401, json: #"{"error":{"code":"unauthorized","message":"bad secret"}}"#)
        do {
            _ = try await api.callback(creds)
            XCTFail("expected an error")
        } catch {
            XCTAssertEqual(CallManager.callbackErrorMessage(error), "回撥失敗：裝置憑證無效，請重新配對")
        }
    }

    func testResponseBecomesACallDescriptor() throws {
        let push = try CallPush.callback(.init(callID: "c_CB", wsURL: "wss://h.example/v1/media/c_CB", callToken: "tok", missed: 0))
        XCTAssertEqual(push.callID, "c_CB")
        XCTAssertEqual(push.attempt, 1)
        XCTAssertEqual(push.callerName, "Agent Call 回撥")
        XCTAssertEqual(push.mode, "callback")
        XCTAssertEqual(push.wsURL.absoluteString, "wss://h.example/v1/media/c_CB")
        XCTAssertThrowsError(try CallPush.callback(.init(callID: "c_CB", wsURL: "https://h.example/x", callToken: "tok", missed: 0))) {
            XCTAssertEqual($0 as? CallbackError, .invalidResponse("ws_url"))
        }
        XCTAssertThrowsError(try CallPush.callback(.init(callID: "c_CB", wsURL: "wss://h/x", callToken: "", missed: 0))) {
            XCTAssertEqual($0 as? CallbackError, .invalidResponse("call_token"))
        }
        XCTAssertThrowsError(try CallPush.callback(.init(callID: "", wsURL: "wss://h/x", callToken: "t", missed: 0)))
    }

    func testHelloStateRule() {
        let outgoing = ActiveCall(uuid: UUID(), push: .pendingCallback, simulated: false, outgoing: true)
        XCTAssertEqual(outgoing.phase, .connecting)
        guard case .hello(_, 1, _, .active) = CallManager.hello(for: outgoing) else { return XCTFail("callback hello must be active") }
        let incoming = ActiveCall(uuid: UUID(), push: .pendingCallback, simulated: false)
        guard case .hello(_, _, _, .ringing) = CallManager.hello(for: incoming) else { return XCTFail("ringing call says ringing") }
        incoming.phase = .active
        guard case .hello(_, _, _, .active) = CallManager.hello(for: incoming) else { return XCTFail("answered call says active") }
    }

    // MARK: - Outgoing call against the local WebSocket server

    /// Starts a real CallKit outgoing call in the simulator; the fetch hands
    /// back a session pointing at the in-process server.
    func testCallbackSendsHelloActiveFirst() throws {
        // Wait for calls left by other tests to end.
        let idleBy = Date().addingTimeInterval(5)
        while CallManager.shared.hasCall && Date() < idleBy { RunLoop.main.run(until: Date().addingTimeInterval(0.1)) }

        let server = try MediaSessionIntegrationTests.LocalServer()
        defer { server.stop() }
        let ready = expectation(description: "listener ready")
        var port: UInt16 = 0
        server.start { p in
            port = p
            ready.fulfill()
        }
        wait(for: [ready], timeout: 5)

        var types: [String] = []
        var objects: [[String: Any]] = []
        let gotHello = expectation(description: "hello")
        server.onText = { text in
            let object = (try? JSONSerialization.jsonObject(with: Data(text.utf8))) as? [String: Any] ?? [:]
            objects.append(object)
            let type = object["type"] as? String ?? "?"
            types.append(type)
            if type == "hello" { gotHello.fulfill() }
        }

        let push = try CallPush.callback(.init(callID: "c_CALLBACK", wsURL: "ws://127.0.0.1:\(port)/v1/media/c_CALLBACK", callToken: "tok", missed: 1))
        var failure: String?
        let fetched = expectation(description: "start action performed, session fetched")
        CallManager.shared.startCallback(fetch: { done in
            fetched.fulfill()
            done(.success(push))
        }, onFailure: { failure = $0 })

        if XCTWaiter().wait(for: [fetched], timeout: 5) != .completed {
            throw XCTSkip("CallKit did not perform the outgoing start action here: \(failure ?? "no error")")
        }
        wait(for: [gotHello], timeout: 5)
        XCTAssertEqual(types.first, "hello")
        XCTAssertEqual(objects.first?["state"] as? String, "active")
        XCTAssertEqual(objects.first?["attempt"] as? Int, 1)
        XCTAssertEqual(objects.first?["call_id"] as? String, "c_CALLBACK")

        // Give CallKit a moment (didActivate → answered), then hang up.
        RunLoop.main.run(until: Date().addingTimeInterval(1.5))
        if let uuid = CallManager.shared.current?.uuid {
            CallManager.shared.requestEnd(uuid)
        }
        let endBy = Date().addingTimeInterval(5)
        while CallManager.shared.hasCall && Date() < endBy { RunLoop.main.run(until: Date().addingTimeInterval(0.1)) }
        RunLoop.main.run(until: Date().addingTimeInterval(0.5))
        XCTAssertFalse(CallManager.shared.hasCall)

        // hello first; answered (if the audio came up) before the final ended.
        XCTAssertEqual(types.filter { $0 == "hello" }.count, 1)
        if let answered = types.firstIndex(of: "answered") {
            XCTAssertGreaterThan(answered, 0)
            if let ended = types.firstIndex(of: "ended") { XCTAssertLessThan(answered, ended) }
        }
        print("callback message sequence: \(types)")
    }
}
