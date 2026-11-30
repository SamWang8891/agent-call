import CryptoKit
import Foundation
import SwiftUI
#if canImport(AlarmKit)
import AlarmKit
#endif

/// Backup alarm for urgent calls (plan.md section 5.4 step 4), iOS 26+ only.
///
/// - A call push with `alarm_at` schedules an alarm at that time (once per
///   call_id; retries of the same call do not add more), when the AlarmKit
///   setting is on.
/// - M0 experiment: with the debug toggle on, a call push without `alarm_at`
///   schedules an alarm at now + 60 s.
/// - Answer or decline cancels every alarm of that call.
///
/// Alarm IDs are remembered in UserDefaults per call_id so a cancel still
/// works after the app was killed and relaunched by the next push.
/// Every step and failure is logged (category `alarm`).
final class AlarmEscalation {
    static let shared = AlarmEscalation()
    static let m0Delay: TimeInterval = 60

    private let defaults: UserDefaults
    private let storeKey = "alarmIDsByCall"

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
    }

    var isSupported: Bool {
        #if canImport(AlarmKit)
        if #available(iOS 26.0, *) { return true }
        #endif
        return false
    }

    enum Authorization {
        case unsupported, notDetermined, denied, authorized
    }

    var authorization: Authorization { Self.currentAuthorization() }

    static func currentAuthorization() -> Authorization {
        #if canImport(AlarmKit)
        if #available(iOS 26.0, *) {
            switch AlarmManager.shared.authorizationState {
            case .notDetermined: return .notDetermined
            case .denied: return .denied
            case .authorized: return .authorized
            @unknown default: return .denied
            }
        }
        #endif
        return .unsupported
    }

    /// Asks for permission (shows the system prompt the first time). Must be
    /// called from the foreground app, never from the push handler.
    func requestAuthorization(completion: @escaping (Authorization) -> Void = { _ in }) {
        #if canImport(AlarmKit)
        if #available(iOS 26.0, *) {
            Task {
                do {
                    let state = try await AlarmManager.shared.requestAuthorization()
                    Log.info(.alarm, "authorization: \(state)")
                } catch {
                    Log.error(.alarm, "authorization request failed: \(error.localizedDescription)")
                }
                DispatchQueue.main.async { completion(AlarmEscalation.currentAuthorization()) }
            }
            return
        }
        #endif
        completion(.unsupported)
    }

    /// Called for every reported call push.
    func handleIncomingCall(_ push: CallPush, settings: AppSettings) {
        let fireDate: Date
        let label: String
        if let at = push.alarmAt {
            guard settings.alarmKitEnabled else {
                Log.info(.alarm, "alarm_at present but the AlarmKit setting is off; not scheduling")
                return
            }
            if !(alarmIDs(for: push.callID).isEmpty) {
                Log.info(.alarm, "alarm for \(push.callID) already scheduled; attempt \(push.attempt) adds none")
                return
            }
            fireDate = at
            label = "alarm_at"
        } else if settings.m0AlarmTest {
            fireDate = Date().addingTimeInterval(Self.m0Delay)
            label = "M0 test (+\(Int(Self.m0Delay)) s)"
        } else {
            return
        }
        guard isSupported else {
            Log.warn(.alarm, "\(label): AlarmKit needs iOS 26+; not scheduling")
            return
        }
        if fireDate <= Date() {
            Log.warn(.alarm, "\(label) \(fireDate) is in the past; not scheduling")
            return
        }
        schedule(at: fireDate, callID: push.callID, attempt: push.attempt, label: label)
    }

    func cancel(callID: String) {
        let ids = alarmIDs(for: callID)
        guard !ids.isEmpty else { return }
        setAlarmIDs([], for: callID)
        #if canImport(AlarmKit)
        if #available(iOS 26.0, *) {
            for id in ids {
                do {
                    try AlarmManager.shared.cancel(id: id)
                    Log.info(.alarm, "canceled alarm \(id.uuidString.prefix(8)) for \(callID)")
                } catch {
                    Log.warn(.alarm, "cancel alarm \(id.uuidString.prefix(8)) failed (maybe already fired): \(error.localizedDescription)")
                }
            }
        }
        #endif
    }

    func cancelAll() {
        defaults.removeObject(forKey: storeKey)
        #if canImport(AlarmKit)
        if #available(iOS 26.0, *) {
            do {
                let alarms = try AlarmManager.shared.alarms
                for alarm in alarms {
                    try? AlarmManager.shared.cancel(id: alarm.id)
                }
                Log.info(.alarm, "canceled all \(alarms.count) alarm(s)")
            } catch {
                Log.error(.alarm, "listing alarms failed: \(error.localizedDescription)")
            }
        }
        #endif
    }

    // MARK: - Scheduling

    private func schedule(at date: Date, callID: String, attempt: Int, label: String) {
        #if canImport(AlarmKit)
        if #available(iOS 26.0, *) {
            let id = Self.alarmID(callID: callID, attempt: attempt)
            setAlarmIDs(alarmIDs(for: callID) + [id], for: callID)
            let auth = AlarmManager.shared.authorizationState
            Log.info(.alarm, "scheduling \(label) alarm \(id.uuidString.prefix(8)) for \(callID) at \(date) (authorization: \(auth))")
            if auth != .authorized {
                Log.warn(.alarm, "AlarmKit not authorized; scheduling from the background will likely fail. Turn the setting on in the app first.")
            }
            let configuration = Self.makeConfiguration(date: date, callID: callID)
            Task {
                do {
                    let alarm = try await AlarmManager.shared.schedule(id: id, configuration: configuration)
                    Log.info(.alarm, "scheduled alarm \(alarm.id.uuidString.prefix(8)) state=\(alarm.state)")
                } catch {
                    Log.error(.alarm, "schedule failed: \(error)")
                }
            }
            return
        }
        #endif
        Log.warn(.alarm, "AlarmKit unavailable; \(label) alarm not scheduled")
    }

    #if canImport(AlarmKit)
    @available(iOS 26.0, *)
    private static func makeConfiguration(date: Date, callID: String) -> AlarmManager.AlarmConfiguration<AgentCallAlarmMetadata> {
        let title = LocalizedStringResource(stringLiteral: L10n.alarmTitle)
        let alert: AlarmPresentation.Alert
        if #available(iOS 26.1, *) {
            alert = AlarmPresentation.Alert(title: title)
        } else {
            alert = AlarmPresentation.Alert(
                title: title,
                stopButton: AlarmButton(text: LocalizedStringResource(stringLiteral: L10n.alarmStop), textColor: .white, systemImageName: "stop.fill")
            )
        }
        let attributes = AlarmAttributes<AgentCallAlarmMetadata>(
            presentation: AlarmPresentation(alert: alert),
            metadata: AgentCallAlarmMetadata(callID: callID),
            tintColor: .orange
        )
        return AlarmManager.AlarmConfiguration<AgentCallAlarmMetadata>(
            countdownDuration: nil,
            schedule: .fixed(date),
            attributes: attributes,
            stopIntent: nil,
            secondaryIntent: nil,
            sound: .default
        )
    }
    #endif

    /// Stable per (call, attempt), so a relaunch can find and cancel it.
    static func alarmID(callID: String, attempt: Int) -> UUID {
        let digest = SHA256.hash(data: Data("agentcall-alarm|\(callID)|\(attempt)".utf8))
        var bytes = Array(digest.prefix(16))
        bytes[6] = (bytes[6] & 0x0F) | 0x50 // version 5 style
        bytes[8] = (bytes[8] & 0x3F) | 0x80 // RFC 4122 variant
        return UUID(uuid: (bytes[0], bytes[1], bytes[2], bytes[3], bytes[4], bytes[5], bytes[6], bytes[7],
                           bytes[8], bytes[9], bytes[10], bytes[11], bytes[12], bytes[13], bytes[14], bytes[15]))
    }

    private func alarmIDs(for callID: String) -> [UUID] {
        let store = defaults.dictionary(forKey: storeKey) as? [String: [String]] ?? [:]
        return (store[callID] ?? []).compactMap(UUID.init(uuidString:))
    }

    private func setAlarmIDs(_ ids: [UUID], for callID: String) {
        var store = defaults.dictionary(forKey: storeKey) as? [String: [String]] ?? [:]
        store[callID] = ids.isEmpty ? nil : ids.map(\.uuidString)
        defaults.set(store, forKey: storeKey)
    }
}

#if canImport(AlarmKit)
@available(iOS 26.0, *)
struct AgentCallAlarmMetadata: AlarmMetadata {
    var callID: String
}
#endif
