import AVFoundation
import Foundation
import Intents
import UIKit

/// App-level state for the screens: pairing, push token sync, test call.
@MainActor
final class AppModel: ObservableObject {
    static let shared = AppModel()

    @Published private(set) var credentials: DeviceCredentials?
    @Published private(set) var voipToken: String?
    @Published private(set) var deviceInfo: APIClient.DeviceInfo?
    @Published private(set) var micPermission: AVAudioApplication.recordPermission = .undetermined
    @Published private(set) var alarmAuthorization: AlarmEscalation.Authorization = .unsupported
    /// Result of the last action, shown on the status screen.
    @Published var message: String?
    @Published private(set) var busy = false

    /// Result of the last callback attempt, shown under the callback button.
    @Published var callbackMessage: String?
    /// The imported ringtone file in Library/Sounds, if any.
    @Published private(set) var customRingtoneFile: String?
    /// Result of the last ringtone import.
    @Published var ringtoneMessage: String?
    @Published private(set) var importingRingtone = false
    private var pendingNotificationCallback = false

    // Pairing form.
    @Published var showPairing = false
    @Published var pairServer = ""
    @Published var pairName = ""
    @Published var pairCode = ""
    @Published var pairMessage: String?
    @Published private(set) var pairing = false

    private let store = CredentialStore()
    private let api = APIClient()
    private let settings = AppSettings.shared

    private init() {
        do {
            credentials = try store.load()
        } catch {
            Log.error(.app, "loading credentials failed: \(error)")
        }
        voipToken = settings.voipToken
        micPermission = AVAudioApplication.shared.recordPermission
        alarmAuthorization = AlarmEscalation.shared.authorization
        customRingtoneFile = RingtoneLibrary().customFiles().last
        if case .custom(let name) = settings.ringtone, name != customRingtoneFile {
            Log.warn(.app, "selected ringtone \(name) is gone; back to the system ringtone")
            settings.ringtone = .system
        }
    }

    // MARK: - Callback

    /// Starts a callback session (home button or iPhone Recents).
    func startCallback(source: String) {
        Log.info(.app, "callback requested from \(source)")
        guard let creds = credentials else {
            callbackMessage = L10n.errorNotPaired
            return
        }
        callbackMessage = L10n.callbackStarting
        let api = self.api
        CallManager.shared.startCallback(fetch: { done in
            Task { @MainActor in
                do {
                    let response = try await api.callback(creds)
                    Log.info(.net, "callback session \(response.callID): \(response.missed) missed call(s)")
                    AppModel.shared.callbackMessage = L10n.callbackMissed(response.missed)
                    done(Result { try CallPush.callback(response) })
                } catch {
                    done(.failure(error))
                }
            }
        }, onFailure: { [weak self] message in
            self?.callbackMessage = message
        })
    }

    /// Tap on a missed-call notification or its 「回撥」 action. The outgoing
    /// call starts once the app is in front.
    func callbackFromNotification() {
        if UIApplication.shared.applicationState == .active {
            startCallback(source: "missed-call notification")
        } else {
            Log.info(.app, "callback from a notification waits until the app is active")
            pendingNotificationCallback = true
        }
    }

    func appBecameActive() {
        guard pendingNotificationCallback else { return }
        pendingNotificationCallback = false
        startCallback(source: "missed-call notification")
    }

    func requestNotificationPermissionIfNeeded() {
        guard !AppInfo.isRunningTests else { return }
        MissedCallNotifier.shared.requestAuthorizationIfNeeded()
    }

    /// Tap on an Agent Call entry in iPhone Recents (INStartCallIntent, or
    /// the older INStartAudioCallIntent).
    /// Recents entries of a dial carry the agent's name as handle; Siri
    /// passes the spoken name. Anything else calls back the missed calls.
    func handleStartCallActivity(_ activity: NSUserActivity) {
        let intent = activity.interaction?.intent as? INStartCallIntent
        let handle = intent?.contacts?.first?.personHandle?.value
        Log.info(.app, "\(activity.activityType) from Recents/Siri (handle \(handle ?? "-"))")
        switch IntentRouting.target(for: intent, agents: agents) {
        case .agent(let agent): dial(agent, source: "Recents/Siri")
        case .callback: startCallback(source: "Recents")
        }
    }

    // MARK: - Agents (dial)

    /// Agents the user can call; last list is cached for Siri and Recents.
    @Published private(set) var agents: [Agent] = AgentCache.load()
    /// Result of the last dial attempt, shown under the agent buttons.
    @Published var agentMessage: String?

    /// GET /v1/devices/{id}/agents (launch, foreground, pull-to-refresh).
    /// Keeps the cached list when the server is unreachable.
    func refreshAgents() async {
        guard let creds = credentials else { return }
        do {
            let list = try await api.agents(creds)
            if list != agents { Log.info(.net, "agents: \(list.map(\.id).joined(separator: ", "))") }
            agents = list
            AgentCache.save(list)
            updateSiri(for: list)
        } catch {
            Log.warn(.net, "agents refresh failed: \(error.localizedDescription)")
        }
    }

    /// Calls an agent: same outgoing flow as a callback, POST /dial instead.
    func dial(_ agent: Agent, source: String) {
        Log.info(.app, "dial \(agent.id) requested from \(source)")
        guard let creds = credentials else {
            agentMessage = L10n.errorNotPaired
            return
        }
        agentMessage = L10n.dialStarting(agent.name)
        let api = self.api
        CallManager.shared.startOutgoing(.dial(agent), fetch: { done in
            Task { @MainActor in
                do {
                    let response = try await api.dial(creds, agent: agent.id)
                    Log.info(.net, "dial session \(response.callID) with \(response.agent)")
                    AppModel.shared.agentMessage = nil
                    done(Result { try CallPush.dial(response, agent: agent) })
                } catch {
                    done(.failure(error))
                }
            }
        }, onFailure: { [weak self] message in
            self?.agentMessage = message
        })
    }

    /// Siri learns the agent names; permission is asked once there is an agent.
    private func updateSiri(for agents: [Agent]) {
        guard !AppInfo.isRunningTests else { return }
        INVocabulary.shared().setVocabularyStrings(NSOrderedSet(array: agents.map(\.name)), of: .contactName)
        guard !agents.isEmpty, INPreferences.siriAuthorizationStatus() == .notDetermined else { return }
        INPreferences.requestSiriAuthorization { status in
            Log.info(.app, "Siri authorization: \(status.rawValue)")
        }
    }

    // MARK: - Ringtone

    func importRingtone(_ result: Result<URL, Error>) {
        switch result {
        case .failure(let error):
            ringtoneMessage = error.localizedDescription
        case .success(let url):
            importingRingtone = true
            let title = url.deletingPathExtension().lastPathComponent
            Task {
                let outcome = await Task.detached { Result { try RingtoneLibrary().importRingtone(from: url) } }.value
                importingRingtone = false
                switch outcome {
                case .success(let imported):
                    customRingtoneFile = imported.fileName
                    settings.customRingtoneTitle = title
                    settings.ringtone = .custom(imported.fileName)
                    ringtoneMessage = L10n.ringtoneImported(title, seconds: Int(imported.duration.rounded()), trimmed: imported.trimmed)
                case .failure(let error):
                    Log.error(.app, "ringtone import failed: \(error.localizedDescription)")
                    ringtoneMessage = error.localizedDescription
                }
            }
        }
    }

    // MARK: - Push token

    func voipTokenUpdated(_ hex: String?) {
        voipToken = hex
        settings.voipToken = hex
        guard hex != nil else { return }
        Task { await syncTokenIfNeeded() }
    }

    /// PUT /v1/devices/{id}/token when the token differs from what the server
    /// last accepted. Also retried whenever the app becomes active.
    func syncTokenIfNeeded() async {
        guard let creds = credentials, let token = voipToken, token != settings.lastSyncedToken else { return }
        let taskID = UIApplication.shared.beginBackgroundTask(withName: "token-sync")
        defer { if taskID != .invalid { UIApplication.shared.endBackgroundTask(taskID) } }
        do {
            try await api.updateToken(creds, update: .init(voipToken: token, apnsEnv: AppInfo.apnsEnvironment, appVersion: AppInfo.version))
            settings.lastSyncedToken = token
            Log.info(.net, "server has token \(token.prefix(8))…")
        } catch {
            Log.error(.net, "token update failed: \(error.localizedDescription)")
        }
    }

    // MARK: - Pairing

    /// `agentcall://pair?server=…&code=…[&name=…]`
    func handleOpenURL(_ url: URL) {
        guard let link = PairLink.parse(url) else {
            Log.warn(.app, "ignored URL with scheme \(url.scheme ?? "-") host \(url.host ?? "-")")
            return
        }
        Log.info(.app, "pair link for \(link.server) (name \(link.name ?? "not given"))")
        pairServer = link.server
        pairCode = link.code
        pairName = link.name ?? credentials?.name ?? AppInfo.suggestedDeviceName
        pairMessage = L10n.pairLinkOpened
        showPairing = true
    }

    func openPairingForm() {
        if pairServer.isEmpty { pairServer = credentials?.serverURL ?? "" }
        if pairName.isEmpty { pairName = credentials?.name ?? AppInfo.suggestedDeviceName }
        pairMessage = nil
        showPairing = true
    }

    /// Returns true on success.
    func pair() async -> Bool {
        guard let server = ServerURL.normalize(pairServer) else {
            pairMessage = L10n.invalidServerURL
            return false
        }
        let name = pairName.trimmingCharacters(in: .whitespacesAndNewlines)
        guard DeviceNameSlug.isValid(name) else {
            pairMessage = L10n.invalidPairName
            return false
        }
        let code = pairCode.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !code.isEmpty else {
            pairMessage = L10n.missingPairCode
            return false
        }
        pairing = true
        defer { pairing = false }

        var token = voipToken
        if token == nil {
            pairMessage = L10n.waitingForToken
            Log.info(.app, "pairing waits for the VoIP token")
            token = await waitForToken(timeout: 30)
        }
        guard let token else {
            pairMessage = L10n.tokenTimeout
            Log.error(.app, "pairing gave up: no VoIP token")
            return false
        }

        pairMessage = L10n.pairing
        do {
            let response = try await api.pair(server: server, request: .init(
                code: code, name: name, voipToken: token,
                apnsEnv: AppInfo.apnsEnvironment, appVersion: AppInfo.version
            ))
            let creds = DeviceCredentials(serverURL: server.absoluteString, deviceID: response.deviceID,
                                          deviceSecret: response.deviceSecret, name: response.name)
            try store.save(creds)
            credentials = creds
            Task { await refreshAgents() }
            deviceInfo = nil
            settings.lastSyncedToken = token
            pairCode = ""
            pairMessage = L10n.pairSuccess
            message = L10n.pairSuccess
            Log.info(.app, "paired as \(response.name) (\(response.deviceID)) with \(server.host ?? "?")")
            // PushKit may have rotated the token while we were pairing.
            await syncTokenIfNeeded()
            return true
        } catch {
            pairMessage = error.localizedDescription
            Log.error(.app, "pairing failed: \(error.localizedDescription)")
            return false
        }
    }

    private func waitForToken(timeout: TimeInterval) async -> String? {
        let deadline = Date().addingTimeInterval(timeout)
        while voipToken == nil && Date() < deadline {
            try? await Task.sleep(nanoseconds: 500_000_000)
        }
        return voipToken
    }

    func forgetPairing() {
        do {
            try store.clear()
        } catch {
            Log.error(.app, "clearing credentials failed: \(error)")
        }
        credentials = nil
        agents = []
        AgentCache.save([])
        deviceInfo = nil
        settings.lastSyncedToken = nil
        message = L10n.forgetPairingDone
        Log.info(.app, "pairing cleared")
    }

    // MARK: - Server actions

    func requestTestCall() async {
        guard let creds = credentials else {
            message = L10n.errorNotPaired
            return
        }
        busy = true
        defer { busy = false }
        do {
            let response = try await api.testCall(creds, delaySeconds: 5)
            Log.info(.app, "test call \(response.callID) rings at \(response.ringAt)")
            if let time = Self.clockTime(fromRFC3339: response.ringAt) {
                message = L10n.testCallScheduled(at: time)
            } else {
                message = L10n.testCallScheduledNoTime
            }
        } catch {
            message = error.localizedDescription
        }
    }

    func refreshDevice() async {
        guard let creds = credentials else {
            message = L10n.errorNotPaired
            return
        }
        busy = true
        defer { busy = false }
        do {
            deviceInfo = try await api.device(creds)
            message = L10n.deviceRefreshed
        } catch {
            message = error.localizedDescription
        }
    }

    // MARK: - Permissions

    func refreshPermissions() {
        micPermission = AVAudioApplication.shared.recordPermission
        alarmAuthorization = AlarmEscalation.shared.authorization
    }

    func requestMicPermissionIfNeeded() {
        guard !AppInfo.isRunningTests, AVAudioApplication.shared.recordPermission == .undetermined else { return }
        AVAudioApplication.requestRecordPermission { granted in
            Log.info(.app, "microphone permission \(granted ? "granted" : "denied")")
            Task { @MainActor in AppModel.shared.refreshPermissions() }
        }
    }

    func requestAlarmAuthorization() {
        AlarmEscalation.shared.requestAuthorization { _ in
            AppModel.shared.refreshPermissions()
        }
    }

    // MARK: - Helpers

    static func clockTime(fromRFC3339 text: String) -> String? {
        let parser = ISO8601DateFormatter()
        parser.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        var date = parser.date(from: text)
        if date == nil {
            parser.formatOptions = [.withInternetDateTime]
            date = parser.date(from: text)
        }
        guard let date else { return nil }
        let out = DateFormatter()
        out.locale = Locale(identifier: "zh_Hant_TW")
        out.dateFormat = "HH:mm:ss"
        return out.string(from: date)
    }
}
