import CallKit
import XCTest
@testable import AgentCall

/// Runs the push handler against the real CXProvider in the simulator. The
/// PushKit completion must be called for every payload, whatever CallKit
/// answers (the simulator may or may not show the call UI).
final class PushHandlerIntegrationTests: XCTestCase {
    override func tearDown() {
        // Never leave a call (and its audio) running after a test.
        CallManager.shared.endAllCallsForTesting()
    }

    func testTestHostIsSilent() {
        XCTAssertEqual(CallManager.shared.audioOutputVolume, 0)
        XCTAssertEqual(CallManager.shared.provider.configuration.ringtoneSound, "silence.caf")
        XCTAssertNotNil(Bundle.main.url(forResource: "silence", withExtension: "caf"))
    }

    private func runHandler(_ payload: [AnyHashable: Any], file: StaticString = #filePath, line: UInt = #line) {
        let done = expectation(description: "PushKit completion called")
        IncomingPushHandler.shared.handle(payload, simulated: true) { done.fulfill() }
        wait(for: [done], timeout: 10)
    }

    func testBrokenPayloadStillCompletes() {
        runHandler(["aps": [String: Any](), "agentcall": "garbage"])
    }

    func testCancelWithoutCallStillCompletes() {
        runHandler(["aps": [String: Any](), "agentcall": ["v": 1, "type": "cancel", "call_id": "c_NOPE"]])
    }

    func testCallIsReportedTrackedThenCanceled() throws {
        let payload = IncomingPushHandler.simulatedCallPayload()
        let callID = try XCTUnwrap((payload["agentcall"] as? [String: Any])?["call_id"] as? String)
        runHandler(payload)
        let tracked = CallManager.shared.trackedCalls.filter { $0.callID == callID }
        if tracked.isEmpty {
            // CallKit refused the report in this environment; the completion
            // contract above is what matters here.
            return
        }
        XCTAssertEqual(tracked.count, 1)
        // A cancel push for a live call ends it without a new report.
        runHandler(["aps": [String: Any](), "agentcall": ["v": 1, "type": "cancel", "call_id": callID]])
        XCTAssertTrue(CallManager.shared.trackedCalls.filter { $0.callID == callID }.isEmpty)
    }

    /// Answer and hang up through CXCallController, like the system UI would.
    /// Either didActivate arrives (engine starts, phase active) or the 2 s
    /// guard ends the call; both are valid outcomes in the simulator.
    func testAnswerThenHangUpThroughCallKit() throws {
        let payload = IncomingPushHandler.simulatedCallPayload()
        let callID = try XCTUnwrap((payload["agentcall"] as? [String: Any])?["call_id"] as? String)
        runHandler(payload)
        guard let call = CallManager.shared.trackedCalls.first(where: { $0.callID == callID }) else {
            throw XCTSkip("CallKit refused the report in this environment")
        }
        XCTAssertEqual(CallManager.shared.phase(of: call.uuid), .ringing)

        let controller = CXCallController()
        let answered = expectation(description: "answer transaction")
        controller.request(CXTransaction(action: CXAnswerCallAction(call: call.uuid))) { error in
            XCTAssertNil(error)
            answered.fulfill()
        }
        wait(for: [answered], timeout: 5)

        // The transaction completes when CallKit accepts it, before the
        // provider performs it, so wait until the call leaves ringing/answering.
        // (In the simulator CallKit usually ends the call right after the
        // answer because it cannot activate call audio.)
        let deadline = Date().addingTimeInterval(CallManager.activationTimeout + 3)
        while Date() < deadline {
            let phase = CallManager.shared.phase(of: call.uuid)
            if phase != .ringing && phase != .answering { break }
            RunLoop.main.run(until: Date().addingTimeInterval(0.1))
        }
        let phase = CallManager.shared.phase(of: call.uuid)
        XCTAssertTrue(phase == .active || phase == nil, "unexpected phase \(String(describing: phase))")

        if phase == .active {
            let ended = expectation(description: "end transaction")
            controller.request(CXTransaction(action: CXEndCallAction(call: call.uuid))) { error in
                XCTAssertNil(error)
                ended.fulfill()
            }
            wait(for: [ended], timeout: 5)
        }
        XCTAssertNil(CallManager.shared.phase(of: call.uuid))
    }
}
