import CallKit
import XCTest
@testable import AgentCall

final class PushPayloadTests: XCTestCase {
    private let validAgentCall: [String: Any] = [
        "v": 1,
        "type": "call",
        "call_id": "c_01JD8Y2K3M4N5P6Q7R8S9T0V1W",
        "attempt": 2,
        "caller_name": "Hermes",
        "handle": "agentcall",
        "handle_type": "phone",
        "mode": "text",
        "priority": "urgent",
        "ring_timeout_s": 45,
        "alarm_at": 1_764_500_000,
        "ws_url": "wss://agentcall.example.com/v1/media/c_01JD8Y2K3M4N5P6Q7R8S9T0V1W",
        "call_token": "abc.def",
    ]

    private func payload(_ agentcall: [String: Any]) -> [AnyHashable: Any] {
        ["aps": [String: Any](), "agentcall": agentcall]
    }

    private func agentcall(_ changes: [String: Any?]) -> [String: Any] {
        var r = validAgentCall
        for (key, value) in changes {
            r[key] = value
        }
        return r
    }

    private func assertPlaceholder(_ plan: PushPlan, _ expected: PushParseError, file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertEqual(plan, .reportPlaceholderAndEnd(.invalidPayload(expected)), file: file, line: line)
        if case .reportPlaceholderAndEnd(let reason) = plan {
            XCTAssertEqual(reason.endReason, .failed, file: file, line: line)
        }
    }

    // MARK: - Valid payloads

    func testValidCallParsesEveryField() throws {
        let result = PushPayloadParser.parse(payload(validAgentCall))
        guard case .success(.call(let push)) = result else { return XCTFail("expected call, got \(result)") }
        XCTAssertEqual(push.callID, "c_01JD8Y2K3M4N5P6Q7R8S9T0V1W")
        XCTAssertEqual(push.attempt, 2)
        XCTAssertEqual(push.callerName, "Hermes")
        XCTAssertEqual(push.handle, "agentcall")
        XCTAssertEqual(push.handleType, .phone)
        XCTAssertEqual(push.mode, "text")
        XCTAssertEqual(push.priority, "urgent")
        XCTAssertTrue(push.isUrgent)
        XCTAssertEqual(push.ringTimeout, 45)
        XCTAssertEqual(push.alarmAt, Date(timeIntervalSince1970: 1_764_500_000))
        XCTAssertEqual(push.wsURL.absoluteString, "wss://agentcall.example.com/v1/media/c_01JD8Y2K3M4N5P6Q7R8S9T0V1W")
        XCTAssertEqual(push.callToken, "abc.def")
        XCTAssertTrue(push.warnings.isEmpty)
    }

    func testValidCallFromJSONDataLikeAPNs() throws {
        let json = """
        {"aps":{},"agentcall":{"v":1,"type":"call","call_id":"c_X","attempt":1,"caller_name":"Hermes",
        "handle":"agentcall","handle_type":"generic","mode":"announce","priority":"normal","ring_timeout_s":30,
        "ws_url":"wss://h.example/v1/media/c_X","call_token":"t"}}
        """
        guard case .success(.call(let push)) = PushPayloadParser.parse(jsonData: Data(json.utf8)) else { return XCTFail() }
        XCTAssertEqual(push.ringTimeout, 30)
        XCTAssertNil(push.alarmAt)
        XCTAssertFalse(push.isUrgent)
    }

    func testMinimalCallUsesDefaults() {
        let r: [String: Any] = ["v": 1, "type": "call", "call_id": "c_MIN", "attempt": 1,
                                "ws_url": "ws://10.0.0.2:8080/v1/media/c_MIN", "call_token": "tok"]
        guard case .success(.call(let push)) = PushPayloadParser.parse(payload(r)) else { return XCTFail() }
        XCTAssertEqual(push.callerName, L10n.defaultCallerName)
        XCTAssertEqual(push.handle, "agentcall")
        XCTAssertEqual(push.handleType, .generic)
        XCTAssertEqual(push.priority, "normal")
        XCTAssertEqual(push.ringTimeout, CallPush.defaultRingTimeout)
        XCTAssertNil(push.alarmAt)
    }

    func testHandleTypeMapping() {
        XCTAssertEqual(HandleType.generic.cxType, .generic)
        XCTAssertEqual(HandleType.phone.cxType, .phoneNumber)
        XCTAssertEqual(HandleType.email.cxType, .emailAddress)
        for (raw, expected) in [("generic", HandleType.generic), ("phone", .phone), ("email", .email)] {
            guard case .success(.call(let push)) = PushPayloadParser.parse(payload(agentcall(["handle_type": raw]))) else { return XCTFail(raw) }
            XCTAssertEqual(push.handleType, expected)
        }
        // Unknown handle type still rings, as generic.
        guard case .success(.call(let push)) = PushPayloadParser.parse(payload(agentcall(["handle_type": "sip"]))) else { return XCTFail() }
        XCTAssertEqual(push.handleType, .generic)
        XCTAssertFalse(push.warnings.isEmpty)
    }

    func testRingTimeoutIsClamped() {
        guard case .success(.call(let high)) = PushPayloadParser.parse(payload(agentcall(["ring_timeout_s": 500]))) else { return XCTFail() }
        XCTAssertEqual(high.ringTimeout, 60)
        guard case .success(.call(let low)) = PushPayloadParser.parse(payload(agentcall(["ring_timeout_s": 0]))) else { return XCTFail() }
        XCTAssertEqual(low.ringTimeout, 5)
    }

    func testAgentCallAsJSONStringIsAccepted() throws {
        let data = try JSONSerialization.data(withJSONObject: validAgentCall)
        let text = String(decoding: data, as: UTF8.self)
        guard case .success(.call(let push)) = PushPayloadParser.parse(["agentcall": text]) else { return XCTFail() }
        XCTAssertEqual(push.attempt, 2)
    }

    func testOptionalFieldWithWrongTypeStillRings() {
        guard case .success(.call(let push)) = PushPayloadParser.parse(payload(agentcall([
            "caller_name": 42, "ring_timeout_s": "45", "alarm_at": "soon",
        ]))) else { return XCTFail() }
        XCTAssertEqual(push.callerName, L10n.defaultCallerName)
        XCTAssertEqual(push.ringTimeout, CallPush.defaultRingTimeout)
        XCTAssertNil(push.alarmAt)
        XCTAssertEqual(push.warnings.count, 3)
    }

    func testCancelParses() {
        let result = PushPayloadParser.parse(payload(["v": 1, "type": "cancel", "call_id": "c_A"]))
        XCTAssertEqual(result, .success(.cancel(callID: "c_A")))
    }

    // MARK: - Broken payloads → report an unknown call, then end it

    func testGarbageJSON() {
        let plan = PushPlanner.plan(for: PushPayloadParser.parse(jsonData: Data("{not json".utf8)), tracked: [])
        assertPlaceholder(plan, .notJSON)
        let array = PushPlanner.plan(for: PushPayloadParser.parse(jsonData: Data("[1,2]".utf8)), tracked: [])
        assertPlaceholder(array, .notJSON)
    }

    func testMissingAgentCall() {
        assertPlaceholder(PushPlanner.plan(for: ["aps": [String: Any]()], tracked: []), .missingAgentCall)
        assertPlaceholder(PushPlanner.plan(for: [:], tracked: []), .missingAgentCall)
        assertPlaceholder(PushPlanner.plan(for: ["agentcall": NSNull()], tracked: []), .missingAgentCall)
    }

    func testAgentCallNotObject() {
        assertPlaceholder(PushPlanner.plan(for: ["agentcall": 5], tracked: []), .agentcallNotObject)
        assertPlaceholder(PushPlanner.plan(for: ["agentcall": "{broken"], tracked: []), .agentcallNotObject)
        assertPlaceholder(PushPlanner.plan(for: ["agentcall": [1, 2]], tracked: []), .agentcallNotObject)
    }

    func testMissingRequiredFields() {
        for field in ["v", "type", "call_id", "attempt", "ws_url", "call_token"] {
            let plan = PushPlanner.plan(for: payload(agentcall([field: nil])), tracked: [])
            assertPlaceholder(plan, .missingField(field))
        }
        // NSNull counts as missing.
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["call_id": NSNull()])), tracked: []), .missingField("call_id"))
    }

    func testWrongTypesForRequiredFields() {
        let cases: [(String, Any)] = [
            ("v", "1"),
            ("v", true),
            ("type", 1),
            ("call_id", 123),
            ("attempt", "1"),
            ("attempt", true),
            ("attempt", 1.5),
            ("ws_url", ["x"]),
            ("call_token", 99),
        ]
        for (field, value) in cases {
            let plan = PushPlanner.plan(for: payload(agentcall([field: value])), tracked: [])
            assertPlaceholder(plan, .wrongType(field))
        }
    }

    func testWrongTypesFromJSONSerialization() {
        // Booleans decoded by JSONSerialization are NSNumbers too; they must not pass as Int.
        let json = #"{"agentcall":{"v":1,"type":"call","call_id":"c_A","attempt":true,"ws_url":"wss://h/x","call_token":"t"}}"#
        let plan = PushPlanner.plan(for: PushPayloadParser.parse(jsonData: Data(json.utf8)), tracked: [])
        assertPlaceholder(plan, .wrongType("attempt"))
    }

    func testInvalidValues() {
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["ws_url": "https://agentcall.example.com/x"])), tracked: []), .invalidValue("ws_url"))
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["ws_url": "not a url"])), tracked: []), .invalidValue("ws_url"))
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["attempt": 0])), tracked: []), .invalidValue("attempt"))
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["call_id": ""])), tracked: []), .invalidValue("call_id"))
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["call_token": ""])), tracked: []), .invalidValue("call_token"))
    }

    func testUnsupportedVersionAndUnknownType() {
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["v": 2])), tracked: []), .unsupportedVersion("2"))
        assertPlaceholder(PushPlanner.plan(for: payload(agentcall(["type": "page"])), tracked: []), .unknownType("page"))
    }

    // MARK: - Planning

    func testCallWithNothingTrackedIsReported() {
        guard case .reportCall(let push, let endFirst) = PushPlanner.plan(for: payload(validAgentCall), tracked: []) else { return XCTFail() }
        XCTAssertEqual(push.attempt, 2)
        XCTAssertTrue(endFirst.isEmpty)
    }

    func testRetryEndsTheOlderAttemptOfTheSameCall() {
        let old = TrackedCall(uuid: UUID(), callID: "c_01JD8Y2K3M4N5P6Q7R8S9T0V1W", attempt: 1)
        let other = TrackedCall(uuid: UUID(), callID: "c_OTHER", attempt: 1)
        guard case .reportCall(_, let endFirst) = PushPlanner.plan(for: payload(validAgentCall), tracked: [old, other]) else { return XCTFail() }
        XCTAssertEqual(endFirst, [old.uuid])
    }

    func testCancelWithMatchingCallEndsIt() {
        let live = TrackedCall(uuid: UUID(), callID: "c_A", attempt: 1)
        let plan = PushPlanner.plan(for: payload(["v": 1, "type": "cancel", "call_id": "c_A"]), tracked: [live])
        XCTAssertEqual(plan, .endExisting([live.uuid]))
    }

    func testCancelWithoutMatchingCallReportsPlaceholder() {
        let live = TrackedCall(uuid: UUID(), callID: "c_B", attempt: 1)
        let plan = PushPlanner.plan(for: payload(["v": 1, "type": "cancel", "call_id": "c_A"]), tracked: [live])
        XCTAssertEqual(plan, .reportPlaceholderAndEnd(.cancelWithoutCall(callID: "c_A")))
        if case .reportPlaceholderAndEnd(let reason) = plan {
            XCTAssertEqual(reason.endReason, .remoteEnded)
        }
    }

    func testBrokenCancelStillReports() {
        assertPlaceholder(PushPlanner.plan(for: payload(["v": 1, "type": "cancel"]), tracked: []), .missingField("call_id"))
    }

    func testSimulatedPayloadIsAValidCall() {
        guard case .reportCall(let push, _) = PushPlanner.plan(for: IncomingPushHandler.simulatedCallPayload(), tracked: []) else { return XCTFail() }
        XCTAssertEqual(push.callerName, L10n.simulatedCallerName)
    }

    func testDescribeKeysHidesTheToken() {
        let text = IncomingPushHandler.describeKeys(payload(validAgentCall))
        XCTAssertFalse(text.contains("abc.def"))
        XCTAssertTrue(text.contains("call_token=<7 chars>"))
    }
}
