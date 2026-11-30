import UserNotifications
import XCTest
@testable import AgentCall

/// In-memory notification center: synchronous callbacks.
final class FakeNotificationCenter: NotificationCentering {
    var delivered: [String] = []
    var requests: [UNNotificationRequest] = []
    var badges: [Int] = []

    func deliveredIdentifiers(_ completion: @escaping ([String]) -> Void) {
        completion(delivered)
    }

    func add(_ request: UNNotificationRequest, completion: @escaping (Error?) -> Void) {
        requests.append(request)
        delivered.removeAll { $0 == request.identifier } // same id replaces
        delivered.append(request.identifier)
        completion(nil)
    }

    func removeDelivered(_ identifiers: [String]) {
        delivered.removeAll { identifiers.contains($0) }
    }

    func setBadge(_ count: Int) {
        badges.append(count)
    }
}

final class MissedCallTests: XCTestCase {
    private func push(callID: String = "c_A", attempt: Int = 1, caller: String = "Hermes", preview: String? = nil) -> CallPush {
        CallPush(callID: callID, attempt: attempt, callerName: caller, handle: "agentcall", handleType: .generic,
                 mode: "text", priority: "normal", ringTimeout: 45, alarmAt: nil,
                 wsURL: URL(string: "wss://h.example/v1/media/\(callID)")!, callToken: "t", preview: preview)
    }

    // MARK: - Content

    func testContentWithPreview() {
        let content = MissedCallContent(push: push(preview: "明天早上九點的會議要延後到十點嗎？"))
        XCTAssertEqual(content.identifier, "missed-c_A")
        XCTAssertEqual(content.title, "未接來電")
        XCTAssertEqual(content.subtitle, "Hermes")
        XCTAssertEqual(content.body, "明天早上九點的會議要延後到十點嗎？")
    }

    func testContentWithoutPreviewFallsBack() {
        XCTAssertEqual(MissedCallContent(push: push(preview: nil)).body, "點一下回撥")
        XCTAssertEqual(MissedCallContent(push: push(preview: "  \n")).body, "點一下回撥")
    }

    func testRetryAttemptIsInTheSubtitleAndKeepsTheIdentifier() {
        let first = MissedCallContent(push: push(attempt: 1))
        let third = MissedCallContent(push: push(attempt: 3))
        XCTAssertEqual(third.subtitle, "Hermes（第 3 次）")
        XCTAssertEqual(first.identifier, third.identifier, "retries replace each other")
    }

    func testRequestFields() throws {
        let request = MissedCallContent(push: push(preview: "hi")).request(badge: 2)
        XCTAssertEqual(request.identifier, "missed-c_A")
        XCTAssertNil(request.trigger, "delivered immediately")
        let content = request.content
        XCTAssertEqual(content.categoryIdentifier, "MISSED_CALL")
        XCTAssertEqual(content.threadIdentifier, "missed-calls")
        XCTAssertNotNil(content.sound)
        XCTAssertEqual(content.badge, 2)
        XCTAssertEqual(content.userInfo["call_id"] as? String, "c_A")
    }

    // MARK: - Which endings are missed calls

    func testMissedPolicy() {
        let cases: [(CallEnding, ActiveCall.Phase, Bool, Bool)] = [
            (.ringTimeout, .ringing, false, true),
            (.blocked("filteredByDoNotDisturb"), .ringing, false, true),
            (.ringCancel(reason: "timeout"), .ringing, false, true),
            (.declined, .ringing, false, false),
            (.ringCancel(reason: "stale_attempt"), .ringing, false, false),
            (.ringCancel(reason: "hangup_caller"), .ringing, false, false),
            (.ringCancel(reason: nil), .ringing, false, false),
            (.hangup(reason: "completed"), .ringing, false, false),
            (.other, .ringing, false, false),
            // Answered calls and callbacks are never missed.
            (.ringTimeout, .answering, false, false),
            (.ringCancel(reason: "timeout"), .active, false, false),
            (.ringTimeout, .connecting, true, false),
        ]
        for (ending, phase, outgoing, expected) in cases {
            XCTAssertEqual(MissedCallPolicy.isMissed(ending, phase: phase, outgoing: outgoing), expected, "\(ending) \(phase) outgoing=\(outgoing)")
        }
    }

    // MARK: - Posting, counting, clearing

    func testPostingCountsAndReplacesRetries() {
        let center = FakeNotificationCenter()
        let notifier = MissedCallNotifier(center: center)

        notifier.postMissedCall(push(callID: "c_A"), ending: .ringTimeout)
        XCTAssertEqual(center.delivered, ["missed-c_A"])
        XCTAssertEqual(center.requests.last?.content.badge, 1)
        XCTAssertEqual(notifier.missedCount, 1)

        notifier.postMissedCall(push(callID: "c_A", attempt: 2), ending: .ringTimeout)
        XCTAssertEqual(center.delivered, ["missed-c_A"], "second attempt replaces the first")
        XCTAssertEqual(center.requests.last?.content.subtitle, "Hermes（第 2 次）")
        XCTAssertEqual(center.requests.last?.content.badge, 1)

        notifier.postMissedCall(push(callID: "c_B"), ending: .blocked("filteredByDoNotDisturb"))
        XCTAssertEqual(Set(center.delivered), ["missed-c_A", "missed-c_B"])
        XCTAssertEqual(center.requests.last?.content.badge, 2)
        XCTAssertEqual(notifier.missedCount, 2)
    }

    func testAnsweringALaterAttemptClearsThatCallOnly() {
        let center = FakeNotificationCenter()
        center.delivered = ["missed-c_A", "missed-c_B", "other"]
        let notifier = MissedCallNotifier(center: center)
        notifier.clearMissed(callID: "c_A")
        XCTAssertEqual(center.delivered, ["missed-c_B", "other"])
        XCTAssertEqual(center.badges.last, 1)
        XCTAssertEqual(notifier.missedCount, 1)
    }

    func testCompletedCallbackClearsEveryMissedCall() {
        let center = FakeNotificationCenter()
        center.delivered = ["missed-c_A", "missed-c_B", "other"]
        let notifier = MissedCallNotifier(center: center)
        notifier.clearAllMissed()
        XCTAssertEqual(center.delivered, ["other"], "only missed-call notifications are removed")
        XCTAssertEqual(center.badges.last, 0)
        XCTAssertEqual(notifier.missedCount, 0)
    }

    func testRefreshCountFollowsNotificationCenter() {
        let center = FakeNotificationCenter()
        center.delivered = ["missed-c_A", "missed-c_B"]
        let notifier = MissedCallNotifier(center: center)
        notifier.refreshCount()
        XCTAssertEqual(notifier.missedCount, 2)
        center.delivered = ["missed-c_B"] // user swiped one away
        notifier.refreshCount()
        XCTAssertEqual(notifier.missedCount, 1)
        XCTAssertEqual(center.badges.last, 1)
        XCTAssertEqual(center.delivered, ["missed-c_B"], "refresh removes nothing")
    }

    // MARK: - Payload `preview`

    private func parse(_ extra: [String: Any]) -> CallPush? {
        var r: [String: Any] = ["v": 1, "type": "call", "call_id": "c_P", "attempt": 1, "ws_url": "wss://h/x", "call_token": "t"]
        r.merge(extra) { _, new in new }
        if case .success(.call(let push)) = PushPayloadParser.parse(["agentcall": r]) { return push }
        return nil
    }

    func testPreviewParsing() {
        XCTAssertEqual(parse(["preview": "要延後嗎？"])?.preview, "要延後嗎？")
        XCTAssertNil(parse([:])?.preview)
        XCTAssertNil(parse(["preview": ""])?.preview)
        let wrong = parse(["preview": 12])
        XCTAssertNotNil(wrong, "a wrong optional field still rings")
        XCTAssertNil(wrong?.preview)
        XCTAssertTrue(wrong?.warnings.contains { $0.hasPrefix("preview") } ?? false)
        let long = parse(["preview": String(repeating: "字", count: 200)])?.preview
        XCTAssertEqual(long?.count, 121)
        XCTAssertTrue(long?.hasSuffix("…") ?? false)
    }
}
