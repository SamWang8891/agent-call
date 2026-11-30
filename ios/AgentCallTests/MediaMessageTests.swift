import XCTest
@testable import AgentCall

final class MediaMessageTests: XCTestCase {
    private func object(_ message: OutgoingMessage, file: StaticString = #filePath, line: UInt = #line) -> NSDictionary {
        let data = Data(message.jsonString.utf8)
        guard let dict = (try? JSONSerialization.jsonObject(with: data)) as? NSDictionary else {
            XCTFail("not a JSON object: \(message.jsonString)", file: file, line: line)
            return [:]
        }
        return dict
    }

    // MARK: - App → server

    func testEncodeEveryOutgoingType() {
        let cases: [(OutgoingMessage, NSDictionary)] = [
            (.hello(callID: "c_A", attempt: 2, appVersion: "1.0.0", state: .ringing),
             ["type": "hello", "call_id": "c_A", "attempt": 2, "app_version": "1.0.0", "state": "ringing"]),
            (.hello(callID: "c_A", attempt: 1, appVersion: "1.0.0", state: .active),
             ["type": "hello", "call_id": "c_A", "attempt": 1, "app_version": "1.0.0", "state": "active"]),
            (.answered, ["type": "answered"]),
            (.declined, ["type": "declined"]),
            (.ended(reason: .userHangup, detail: nil), ["type": "ended", "reason": "user_hangup"]),
            (.ended(reason: .ringTimeout, detail: nil), ["type": "ended", "reason": "ring_timeout"]),
            (.ended(reason: .blocked, detail: "filteredByDoNotDisturb"), ["type": "ended", "reason": "blocked", "detail": "filteredByDoNotDisturb"]),
            (.ended(reason: .error, detail: "system"), ["type": "ended", "reason": "error", "detail": "system"]),
            (.ended(reason: .error, detail: "didActivate timeout"), ["type": "ended", "reason": "error", "detail": "didActivate timeout"]),
            (.playbackDone(seq: 7), ["type": "playback_done", "seq": 7]),
            (.dtmf(digits: "#"), ["type": "dtmf", "digits": "#"]),
            (.muted(on: true), ["type": "muted", "on": true]),
            (.muted(on: false), ["type": "muted", "on": false]),
            (.ping, ["type": "ping"]),
            (.pong, ["type": "pong"]),
            (.log(level: .warn, msg: "x"), ["type": "log", "level": "warn", "msg": "x"]),
        ]
        for (message, expected) in cases {
            XCTAssertEqual(object(message), expected, "\(message)")
        }
    }

    func testMutedEncodesARealBoolean() {
        XCTAssertTrue(OutgoingMessage.muted(on: true).jsonString.contains("\"on\":true"))
    }

    func testEncodingIsStable() {
        XCTAssertEqual(OutgoingMessage.playbackDone(seq: 3).jsonString, #"{"seq":3,"type":"playback_done"}"#)
    }

    // MARK: - Server → app

    func testDecodeEveryIncomingType() {
        let cases: [(String, IncomingMessage)] = [
            (#"{"type":"ring_cancel","reason":"superseded"}"#, .ringCancel(reason: "superseded")),
            (#"{"type":"ring_cancel"}"#, .ringCancel(reason: nil)),
            (#"{"type":"play_start","seq":1,"sample_rate":24000}"#, .playStart(seq: 1, sampleRate: 24000)),
            (#"{"type":"play_start","seq":1}"#, .playStart(seq: 1, sampleRate: 24000)),
            (#"{"type":"play_end","seq":1}"#, .playEnd(seq: 1)),
            (#"{"type":"listen","seq":2,"cue":"beep","max_seconds":30}"#, .listen(seq: 2, cue: .beep, maxSeconds: 30)),
            (#"{"type":"listen","seq":2,"cue":"none"}"#, .listen(seq: 2, cue: .none, maxSeconds: nil)),
            (#"{"type":"listen","seq":2,"cue":"chime"}"#, .listen(seq: 2, cue: .beep, maxSeconds: nil)),
            (#"{"type":"stop_listening","seq":2}"#, .stopListening(seq: 2)),
            (#"{"type":"earcon","name":"processing_loop","loop":true}"#, .earcon(name: "processing_loop", loop: true)),
            (#"{"type":"earcon","name":"done"}"#, .earcon(name: "done", loop: false)),
            (#"{"type":"earcon","name":"done","loop":1}"#, .earcon(name: "done", loop: false)),
            (#"{"type":"earcon_stop"}"#, .earconStop),
            (#"{"type":"hangup","reason":"completed"}"#, .hangup(reason: "completed")),
            (#"{"type":"ping"}"#, .ping),
            (#"{"type":"pong"}"#, .pong),
        ]
        for (text, expected) in cases {
            XCTAssertEqual(IncomingMessage.decode(text), .success(expected), text)
        }
    }

    func testUnknownTypeAndFieldsAreIgnored() {
        XCTAssertEqual(IncomingMessage.decode(#"{"type":"video_start","seq":1}"#), .success(.unknown(type: "video_start")))
        XCTAssertEqual(IncomingMessage.decode(#"{"type":"play_end","seq":4,"future":"x","n":[1]}"#), .success(.playEnd(seq: 4)))
    }

    func testInvalidMessages() {
        XCTAssertEqual(IncomingMessage.decode("not json"), .failure(.notJSON))
        XCTAssertEqual(IncomingMessage.decode("[1]"), .failure(.notJSON))
        XCTAssertEqual(IncomingMessage.decode(#"{"seq":1}"#), .failure(.missingType))
        XCTAssertEqual(IncomingMessage.decode(#"{"type":7}"#), .failure(.missingType))
        XCTAssertEqual(IncomingMessage.decode(#"{"type":"play_start"}"#), .failure(.missingField("seq")))
        XCTAssertEqual(IncomingMessage.decode(#"{"type":"play_end","seq":"1"}"#), .failure(.wrongType("seq")))
        XCTAssertEqual(IncomingMessage.decode(#"{"type":"listen","seq":true}"#), .failure(.wrongType("seq")))
        XCTAssertEqual(IncomingMessage.decode(#"{"type":"play_start","seq":1,"sample_rate":"24k"}"#), .failure(.wrongType("sample_rate")))
        XCTAssertEqual(IncomingMessage.decode(#"{"type":"earcon"}"#), .failure(.missingField("name")))
    }

    func testEarconNamesMatchBundledSounds() {
        for name in ["listen_beep", "processing_loop", "done", "error"] {
            XCTAssertNotNil(Earcon(rawValue: name), name)
        }
    }

    // MARK: - Connection helpers

    func testConnectURLAppendsToken() throws {
        let base = try XCTUnwrap(URL(string: "wss://agentcall.example.com/v1/media/c_A"))
        XCTAssertEqual(MediaSession.connectURL(wsURL: base, token: "abc.def_-")?.absoluteString,
                       "wss://agentcall.example.com/v1/media/c_A?token=abc.def_-")
        let withQuery = try XCTUnwrap(URL(string: "wss://h/v1/media/c_A?x=1&token=old"))
        XCTAssertEqual(MediaSession.connectURL(wsURL: withQuery, token: "new")?.absoluteString, "wss://h/v1/media/c_A?x=1&token=new")
        // "+" must be percent-encoded, or a server's query parser turns it into a space.
        let plus = try XCTUnwrap(MediaSession.connectURL(wsURL: base, token: "a+b/c="))
        XCTAssertFalse(plus.absoluteString.contains("+"))
        let decoded = URLComponents(url: plus, resolvingAgainstBaseURL: false)?.queryItems?.first { $0.name == "token" }?.value
        XCTAssertEqual(decoded, "a+b/c=")
    }

    func testReconnectBackoff() {
        XCTAssertNil(MediaSession.reconnectDelay(afterFailures: 0))
        XCTAssertEqual(MediaSession.reconnectDelay(afterFailures: 1), 1)
        XCTAssertEqual(MediaSession.reconnectDelay(afterFailures: 2), 2)
        XCTAssertEqual(MediaSession.reconnectDelay(afterFailures: 3), 4)
        XCTAssertNil(MediaSession.reconnectDelay(afterFailures: 4))
    }
}
