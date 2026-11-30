import Foundation

/// User settings and small persisted state, backed by UserDefaults.
/// Used on the main thread only (SwiftUI, PushKit and CallKit callbacks all
/// run on the main queue).
final class AppSettings: ObservableObject {
    static let shared = AppSettings()

    private enum Key {
        /// Old boolean (bundled vs system) from before the ringtone picker.
        /// Ignored on purpose: the system ringtone is the default for everyone.
        static let legacyUseBundledRingtone = "useBundledRingtone"
        static let ringtone = "ringtoneChoice"
        static let customRingtoneTitle = "customRingtoneTitle"
        static let includeCallsInRecents = "includeCallsInRecents"
        static let alarmKitEnabled = "alarmKitEnabled"
        static let m0AlarmTest = "m0AlarmTest"
        static let lastPushAt = "lastPushAt"
        static let voipToken = "voipToken"
        static let lastSyncedToken = "lastSyncedToken"
    }

    private let defaults: UserDefaults

    /// Called after a setting that lives in `CXProviderConfiguration` changed.
    var onProviderSettingsChanged: (() -> Void)?

    /// Ringtone CallKit plays. Default: the phone's own ringtone.
    @Published var ringtone: RingtoneChoice {
        didSet {
            defaults.set(ringtone.storageValue, forKey: Key.ringtone)
            onProviderSettingsChanged?()
        }
    }

    /// Original file name of the imported ringtone, for display.
    @Published var customRingtoneTitle: String? {
        didSet { defaults.set(customRingtoneTitle, forKey: Key.customRingtoneTitle) }
    }

    /// `CXProviderConfiguration.includesCallsInRecents`.
    @Published var includeCallsInRecents: Bool {
        didSet {
            defaults.set(includeCallsInRecents, forKey: Key.includeCallsInRecents)
            onProviderSettingsChanged?()
        }
    }

    /// Honor `alarm_at` from the push (iOS 26+).
    @Published var alarmKitEnabled: Bool {
        didSet { defaults.set(alarmKitEnabled, forKey: Key.alarmKitEnabled) }
    }

    /// M0 experiment: schedule an alarm at now + 60 s for every call push
    /// without `alarm_at`.
    @Published var m0AlarmTest: Bool {
        didSet { defaults.set(m0AlarmTest, forKey: Key.m0AlarmTest) }
    }

    @Published var lastPushAt: Date? {
        didSet { defaults.set(lastPushAt, forKey: Key.lastPushAt) }
    }

    /// Last VoIP token PushKit gave us (hex), kept for display after relaunch.
    @Published var voipToken: String? {
        didSet { defaults.set(voipToken, forKey: Key.voipToken) }
    }

    /// The token the server last accepted (pair or PUT token).
    var lastSyncedToken: String? {
        get { defaults.string(forKey: Key.lastSyncedToken) }
        set { defaults.set(newValue, forKey: Key.lastSyncedToken) }
    }

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        defaults.register(defaults: [
            // On: tapping an entry in iPhone Recents starts a callback.
            Key.includeCallsInRecents: true,
            Key.alarmKitEnabled: true,
            Key.m0AlarmTest: false,
        ])
        defaults.removeObject(forKey: Key.legacyUseBundledRingtone)
        ringtone = RingtoneChoice(storageValue: defaults.string(forKey: Key.ringtone)) ?? .system
        customRingtoneTitle = defaults.string(forKey: Key.customRingtoneTitle)
        includeCallsInRecents = defaults.bool(forKey: Key.includeCallsInRecents)
        alarmKitEnabled = defaults.bool(forKey: Key.alarmKitEnabled)
        m0AlarmTest = defaults.bool(forKey: Key.m0AlarmTest)
        lastPushAt = defaults.object(forKey: Key.lastPushAt) as? Date
        voipToken = defaults.string(forKey: Key.voipToken)
    }
}
