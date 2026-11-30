import Foundation
import UIKit

/// Executes the `PushPlan` for a VoIP push. Main queue only.
///
/// Rule (api/push-payload.md): `reportNewIncomingCall` happens before the
/// PushKit `completion` for every push, including broken ones; `completion`
/// is called from CallKit's report completion block.
final class IncomingPushHandler {
    static let shared = IncomingPushHandler()

    private let calls: CallManager

    init(calls: CallManager = .shared) {
        self.calls = calls
    }

    func handle(_ payload: [AnyHashable: Any], simulated: Bool = false, completion: @escaping () -> Void) {
        let plan = PushPlanner.plan(for: payload, tracked: calls.trackedCalls)
        switch plan {
        case let .reportCall(push, endFirst):
            Log.info(.push, "call push: call_id=\(push.callID) attempt=\(push.attempt) ring_timeout=\(push.ringTimeout)s alarm_at=\(push.alarmAt.map { "\(Int($0.timeIntervalSince1970))" } ?? "-")")
            for warning in push.warnings { Log.warn(.push, "payload: \(warning)") }
            for uuid in endFirst {
                calls.endRemotely(uuid, why: "superseded by attempt \(push.attempt)")
            }
            calls.reportIncomingCall(push, simulated: simulated, completion: completion)

        case .endExisting(let uuids):
            Log.info(.push, "cancel push for a live call; ending \(uuids.count) call(s)")
            for uuid in uuids { calls.endRemotely(uuid, why: "cancel push") }
            // A call was live when the push arrived, so no new report is needed.
            completion()

        case .reportPlaceholderAndEnd(let reason):
            switch reason {
            case .invalidPayload(let error):
                Log.error(.push, "bad payload (\(error)); keys=\(Self.describeKeys(payload))")
            case .cancelWithoutCall(let callID):
                Log.info(.push, "cancel push for \(callID), which is not live here")
            }
            calls.reportPlaceholderAndEnd(reason, completion: completion)
        }
    }

    // MARK: - Debug simulation

    /// Runs a fake call payload through the same path as a real push, after
    /// `delay` seconds (keeps a background task so you can lock the phone).
    func simulateIncomingCall(after delay: TimeInterval = 5) {
        Log.info(.push, "simulated call in \(Int(delay)) s")
        var task: UIBackgroundTaskIdentifier = .invalid
        task = UIApplication.shared.beginBackgroundTask(withName: "simulate-call") {
            UIApplication.shared.endBackgroundTask(task)
            task = .invalid
        }
        DispatchQueue.main.asyncAfter(deadline: .now() + delay) { [weak self] in
            self?.handle(Self.simulatedCallPayload(), simulated: true) {
                if task != .invalid { UIApplication.shared.endBackgroundTask(task) }
                task = .invalid
            }
        }
    }

    /// Sends a broken payload through the handler (placeholder path).
    func simulateBrokenPush() {
        Log.info(.push, "simulated broken push")
        handle(["aps": [String: Any](), "agentcall": ["v": 1, "type": "call", "attempt": "one"]], simulated: true) {}
    }

    static func simulatedCallPayload() -> [AnyHashable: Any] {
        let suffix = String(UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(8))
        return [
            "aps": [String: Any](),
            "agentcall": [
                "v": 1,
                "type": "call",
                "call_id": "c_SIMULATED\(suffix)",
                "attempt": 1,
                "caller_name": L10n.simulatedCallerName,
                "handle": "agentcall",
                "handle_type": "generic",
                "mode": "announce",
                "priority": "normal",
                "ring_timeout_s": 30,
                "ws_url": "wss://simulated.invalid/v1/media/c_SIMULATED",
                "call_token": "simulated",
            ] as [String: Any],
        ]
    }

    /// Logs the payload shape without secrets (call_token).
    static func describeKeys(_ payload: [AnyHashable: Any]) -> String {
        var parts = payload.keys.map { "\($0)" }.sorted()
        if let agentcall = payload["agentcall"] as? [String: Any] {
            let fields = agentcall.keys.sorted().map { key -> String in
                key == "call_token" ? "call_token=<\((agentcall[key] as? String)?.count ?? 0) chars>" : "\(key)=\(agentcall[key].map { "\($0)" } ?? "nil")"
            }
            parts.append("agentcall{\(fields.joined(separator: ", "))}")
        }
        return parts.joined(separator: " ")
    }
}
