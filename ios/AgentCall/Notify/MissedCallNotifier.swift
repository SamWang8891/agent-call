import Foundation
import UIKit
import UserNotifications

// iOS posts no missed-call notification for third-party VoIP calls, so the
// app does it itself with a local notification while it is still running
// after the VoIP push (the ring timer runs in-process).

/// How a call that CallKit knew about (or refused) came to an end.
enum CallEnding: Equatable {
    /// The local ring timer fired (`ring_timeout_s`).
    case ringTimeout
    /// CallKit refused to show the call (Focus / Do Not Disturb / blocked).
    case blocked(String)
    /// The user declined.
    case declined
    /// Server `ring_cancel` with its reason.
    case ringCancel(reason: String?)
    /// Server `hangup` with its reason.
    case hangup(reason: String?)
    /// Any other end (cancel push, superseded attempt, socket failure, user hang-up …).
    case other
}

enum MissedCallPolicy {
    /// True when the user should get a missed-call notification: only calls
    /// that were still ringing (never answered) and ended by timing out or by
    /// being blocked. Declining is a decision, not a missed call.
    static func isMissed(_ ending: CallEnding, phase: ActiveCall.Phase, outgoing: Bool) -> Bool {
        guard !outgoing, phase == .ringing else { return false }
        switch ending {
        case .ringTimeout, .blocked: return true
        case .ringCancel(let reason): return reason == "timeout"
        case .declined, .hangup, .other: return false
        }
    }
}

/// Content of one missed-call notification (pure, testable).
struct MissedCallContent: Equatable {
    static let categoryID = "MISSED_CALL"
    static let callbackActionID = "CALLBACK"
    static let threadID = "missed-calls"
    static let identifierPrefix = "missed-"

    var identifier: String
    var title: String
    var subtitle: String
    var body: String
    var callID: String

    /// Retries of one call share the identifier, so they replace each other.
    static func identifier(callID: String) -> String { identifierPrefix + callID }

    static func isMissedIdentifier(_ identifier: String) -> Bool { identifier.hasPrefix(identifierPrefix) }

    init(push: CallPush) {
        callID = push.callID
        identifier = Self.identifier(callID: push.callID)
        title = L10n.missedTitle
        subtitle = push.callerName + (push.attempt > 1 ? L10n.missedAttemptSuffix(push.attempt) : "")
        let preview = push.preview?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        body = preview.isEmpty ? L10n.missedBodyFallback : preview
    }

    func request(badge: Int) -> UNNotificationRequest {
        let content = UNMutableNotificationContent()
        content.title = title
        content.subtitle = subtitle
        content.body = body
        content.sound = .default
        content.threadIdentifier = Self.threadID
        content.categoryIdentifier = Self.categoryID
        content.badge = NSNumber(value: badge)
        content.userInfo = ["call_id": callID]
        return UNNotificationRequest(identifier: identifier, content: content, trigger: nil)
    }
}

/// The parts of UNUserNotificationCenter the notifier uses (fake in tests).
/// Completion handlers may run on any queue.
protocol NotificationCentering: AnyObject {
    func deliveredIdentifiers(_ completion: @escaping ([String]) -> Void)
    func add(_ request: UNNotificationRequest, completion: @escaping (Error?) -> Void)
    func removeDelivered(_ identifiers: [String])
    func setBadge(_ count: Int)
}

final class SystemNotificationCenter: NotificationCentering {
    private var center: UNUserNotificationCenter { .current() }

    func deliveredIdentifiers(_ completion: @escaping ([String]) -> Void) {
        center.getDeliveredNotifications { notes in completion(notes.map(\.request.identifier)) }
    }

    func add(_ request: UNNotificationRequest, completion: @escaping (Error?) -> Void) {
        center.add(request, withCompletionHandler: completion)
    }

    func removeDelivered(_ identifiers: [String]) {
        center.removeDeliveredNotifications(withIdentifiers: identifiers)
        center.removePendingNotificationRequests(withIdentifiers: identifiers)
    }

    func setBadge(_ count: Int) {
        center.setBadgeCount(count) { error in
            if let error { Log.warn(.app, "badge update failed: \(error.localizedDescription)") }
        }
    }
}

/// Posts, counts and clears missed-call notifications; handles taps.
/// Main-thread API.
final class MissedCallNotifier: NSObject, ObservableObject {
    static let shared = MissedCallNotifier()

    /// Delivered missed-call notifications (= app badge).
    @Published private(set) var missedCount = 0
    @Published private(set) var authorization: UNAuthorizationStatus = .notDetermined

    /// Tap on a missed-call notification or its 「回撥」 action.
    var onCallbackRequested: (() -> Void)?

    private let center: NotificationCentering

    init(center: NotificationCentering = SystemNotificationCenter()) {
        self.center = center
        super.init()
    }

    /// At launch, before any push or notification response is delivered.
    func registerWithSystem() {
        let system = UNUserNotificationCenter.current()
        system.delegate = self
        let callback = UNNotificationAction(identifier: MissedCallContent.callbackActionID, title: L10n.missedActionCallback, options: [.foreground])
        let category = UNNotificationCategory(identifier: MissedCallContent.categoryID, actions: [callback], intentIdentifiers: [], options: [])
        system.setNotificationCategories([category])
        refreshAuthorization()
        refreshCount()
    }

    /// Shows the permission prompt only if the user was never asked.
    func requestAuthorizationIfNeeded() {
        UNUserNotificationCenter.current().getNotificationSettings { [weak self] settings in
            guard settings.authorizationStatus == .notDetermined else { return }
            DispatchQueue.main.async { self?.requestAuthorization() }
        }
    }

    func requestAuthorization() {
        UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound, .badge]) { [weak self] granted, error in
            if let error { Log.error(.app, "notification permission request failed: \(error.localizedDescription)") }
            Log.info(.app, "notification permission \(granted ? "granted" : "denied")")
            self?.refreshAuthorization()
        }
    }

    func refreshAuthorization() {
        UNUserNotificationCenter.current().getNotificationSettings { [weak self] settings in
            let status = settings.authorizationStatus
            DispatchQueue.main.async { self?.authorization = status }
        }
    }

    /// Posts (or replaces) the notification for this call right away.
    func postMissedCall(_ push: CallPush, ending: CallEnding) {
        let content = MissedCallContent(push: push)
        var taskID: UIBackgroundTaskIdentifier = .invalid
        if !AppInfo.isRunningTests {
            // The app may be suspended soon after the CallKit call ended.
            taskID = UIApplication.shared.beginBackgroundTask(withName: "missed-call") {
                UIApplication.shared.endBackgroundTask(taskID)
                taskID = .invalid
            }
        }
        center.deliveredIdentifiers { [weak self] delivered in
            onMain {
                guard let self else { return }
                var missed = Set(delivered.filter(MissedCallContent.isMissedIdentifier))
                missed.insert(content.identifier)
                let badge = missed.count
                self.center.add(content.request(badge: badge)) { error in
                    onMain {
                        if let error {
                            Log.error(.app, "missed-call notification failed: \(error.localizedDescription)")
                        } else {
                            Log.info(.app, "missed-call notification \(content.identifier) posted (\(ending), badge \(badge))")
                        }
                        if taskID != .invalid { UIApplication.shared.endBackgroundTask(taskID) }
                        taskID = .invalid
                    }
                }
                self.missedCount = badge
            }
        }
    }

    /// A later attempt of this call was answered.
    func clearMissed(callID: String) {
        clear { $0 == MissedCallContent.identifier(callID: callID) }
    }

    /// A callback session went through every missed call.
    func clearAllMissed() {
        clear { _ in true }
    }

    /// Re-counts delivered missed-call notifications (the user may have
    /// dismissed some in Notification Center) and updates the badge.
    func refreshCount() {
        clear { _ in false }
    }

    private func clear(where shouldRemove: @escaping (String) -> Bool) {
        center.deliveredIdentifiers { [weak self] delivered in
            onMain {
                guard let self else { return }
                let missed = delivered.filter(MissedCallContent.isMissedIdentifier)
                let removed = missed.filter(shouldRemove)
                if !removed.isEmpty {
                    self.center.removeDelivered(removed)
                    Log.info(.app, "cleared \(removed.count) missed-call notification(s)")
                }
                let remaining = missed.count - removed.count
                self.center.setBadge(remaining)
                self.missedCount = remaining
            }
        }
    }
}

extension MissedCallNotifier: UNUserNotificationCenterDelegate {
    /// Show the banner even while the app is in front.
    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .list, .sound, .badge])
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                withCompletionHandler completionHandler: @escaping () -> Void) {
        let request = response.notification.request
        let isMissedCall = request.content.categoryIdentifier == MissedCallContent.categoryID
        let action = response.actionIdentifier
        onMain {
            if isMissedCall && (action == UNNotificationDefaultActionIdentifier || action == MissedCallContent.callbackActionID) {
                Log.info(.app, "missed-call notification \(request.identifier) tapped (\(action == MissedCallContent.callbackActionID ? "回撥 action" : "banner"))")
                self.onCallbackRequested?()
            }
            completionHandler()
        }
    }
}
