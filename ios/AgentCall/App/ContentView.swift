import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// Status, actions, settings and debug tools (plan.md section 10.5).
struct ContentView: View {
    @EnvironmentObject private var model: AppModel
    @EnvironmentObject private var settings: AppSettings
    @EnvironmentObject private var calls: CallManager
    @State private var confirmForget = false
    @State private var callScreenMinimized = false
    @State private var showRingtoneImporter = false
    @StateObject private var previewer = RingtonePreviewer()
    @ObservedObject private var missedCalls = MissedCallNotifier.shared

    private let alarms = AlarmEscalation.shared

    var body: some View {
        NavigationStack {
            Form {
                callbackSection
                agentsSection
                statusSection
                actionSection
                pairingSection
                settingsSection
                debugSection
            }
            .navigationTitle(L10n.appTitle)
            .refreshable { await model.refreshAgents() }
            .task { await model.refreshAgents() }
            .sheet(isPresented: $model.showPairing) {
                PairingView()
            }
            .fullScreenCover(isPresented: callScreenBinding) {
                CallScreenView(onMinimize: { callScreenMinimized = true })
                    .environmentObject(calls)
            }
            .onChange(of: calls.current?.uuid) { _, _ in
                // A new call always comes up full screen.
                callScreenMinimized = false
            }
            .fileImporter(isPresented: $showRingtoneImporter, allowedContentTypes: [.audio]) { result in
                model.importRingtone(result)
            }
            .confirmationDialog(L10n.forgetPairingConfirm, isPresented: $confirmForget, titleVisibility: .visible) {
                Button(L10n.forgetPairing, role: .destructive) { model.forgetPairing() }
                Button(L10n.cancel, role: .cancel) {}
            }
            .onAppear {
                model.refreshPermissions()
                model.requestMicPermissionIfNeeded()
                model.requestNotificationPermissionIfNeeded()
                // Scheduling from a background push cannot show the prompt,
                // so ask while the app is in front.
                if settings.alarmKitEnabled && model.alarmAuthorization == .notDetermined && !AppInfo.isRunningTests {
                    model.requestAlarmAuthorization()
                }
            }
        }
    }

    /// Shown while a call is answered/connecting, unless the user minimized it.
    private var callScreenBinding: Binding<Bool> {
        Binding(
            get: { (calls.current?.wantsCallScreen ?? false) && !callScreenMinimized },
            set: { shown in if !shown { callScreenMinimized = true } }
        )
    }

    // MARK: - Sections

    /// One big button per agent; hidden when the server lists none.
    @ViewBuilder private var agentsSection: some View {
        if !model.agents.isEmpty {
            Section {
                ForEach(model.agents) { agent in
                    Button {
                        model.dial(agent, source: "home screen")
                    } label: {
                        Label(L10n.dialButton(agent.name), systemImage: "phone.fill")
                            .font(.title3.weight(.semibold))
                            .foregroundStyle(.white)
                            .frame(maxWidth: .infinity, minHeight: 52)
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(.blue)
                    .disabled(calls.current != nil)
                    .listRowInsets(EdgeInsets(top: 4, leading: 0, bottom: 4, trailing: 0))
                    .listRowBackground(Color.clear)
                }
            } header: {
                Text(L10n.agentsSection)
            } footer: {
                Text(model.agentMessage ?? L10n.agentsFooter)
            }
        }
    }

    private var callbackSection: some View {
        Section {
            if let call = calls.current, call.wantsCallScreen, callScreenMinimized {
                Button {
                    callScreenMinimized = false
                } label: {
                    Label("\(L10n.callReturn) · \(call.stateLabel)", systemImage: "phone.fill")
                        .font(.headline)
                        .foregroundStyle(.white)
                        .frame(maxWidth: .infinity, minHeight: 44)
                }
                .buttonStyle(.borderedProminent)
                .tint(.green)
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
            } else {
                Button {
                    model.startCallback(source: "home screen")
                } label: {
                    Label(L10n.callbackButton, systemImage: "phone.arrow.up.right.fill")
                        .font(.title3.weight(.semibold))
                        .foregroundStyle(.white)
                        .frame(maxWidth: .infinity, minHeight: 56)
                }
                .buttonStyle(.borderedProminent)
                .tint(.green)
                .disabled(calls.current != nil)
                .overlay(alignment: .topTrailing) {
                    if missedCalls.missedCount > 0 {
                        Text(L10n.missedCount(missedCalls.missedCount))
                            .font(.caption.weight(.bold))
                            .foregroundStyle(.white)
                            .padding(.horizontal, 10)
                            .padding(.vertical, 4)
                            .background(Capsule().fill(Color.red))
                            .offset(x: -8, y: -10)
                    }
                }
                .listRowInsets(EdgeInsets())
                .listRowBackground(Color.clear)
            }
        } footer: {
            Text(model.callbackMessage ?? L10n.callbackFooter)
        }
    }

    private var statusSection: some View {
        Section(L10n.sectionStatus) {
            LabeledContent(L10n.server, value: model.credentials?.serverURL ?? L10n.notPaired)
            LabeledContent(L10n.deviceName, value: model.credentials?.name ?? "—")
            if let id = model.credentials?.deviceID {
                LabeledContent(L10n.deviceID, value: id)
                    .font(.footnote)
            }
            LabeledContent(L10n.apnsEnv, value: AppInfo.apnsEnvironment)
            LabeledContent(L10n.pushToken) {
                Text(model.voipToken.map { "\($0.prefix(8))…" } ?? L10n.tokenMissing)
                    .monospaced()
            }
            Button(L10n.copyFullToken) {
                UIPasteboard.general.string = model.voipToken
                model.message = L10n.tokenCopied
                Log.info(.app, "full VoIP token copied to the clipboard")
            }
            .disabled(model.voipToken == nil)
            LabeledContent(L10n.lastPush, value: settings.lastPushAt.map(Self.format) ?? L10n.never)
            LabeledContent(L10n.microphone, value: micText)
            LabeledContent(L10n.notifications, value: notificationText)
            if let line = calls.statusLine {
                LabeledContent(L10n.currentCall, value: line)
            }
        }
    }

    private var actionSection: some View {
        Section {
            Button(L10n.callMeIn5s) {
                Task { await model.requestTestCall() }
            }
            .disabled(model.credentials == nil || model.busy)
            Button(L10n.refreshDevice) {
                Task { await model.refreshDevice() }
            }
            .disabled(model.credentials == nil || model.busy)
            if let info = model.deviceInfo {
                LabeledContent(L10n.serverTokenPrefix) {
                    Text(info.tokenPrefix ?? "—")
                        .monospaced()
                }
                LabeledContent(L10n.serverAPNsEnv, value: info.apnsEnv ?? "—")
                LabeledContent(L10n.serverLastSeen, value: info.lastSeenAt ?? "—")
                    .font(.footnote)
            }
        } header: {
            Text(L10n.sectionActions)
        } footer: {
            if let message = model.message {
                Text(message)
            }
        }
    }

    private var pairingSection: some View {
        Section(L10n.sectionPairing) {
            Button(model.credentials == nil ? L10n.pairDevice : L10n.repairDevice) {
                model.openPairingForm()
            }
            if model.credentials != nil {
                Button(L10n.forgetPairing, role: .destructive) { confirmForget = true }
            }
        }
    }

    private var settingsSection: some View {
        Section {
            Picker(L10n.ringtone, selection: $settings.ringtone) {
                Text(L10n.ringtoneSystem).tag(RingtoneChoice.system)
                Text(L10n.ringtoneBundled).tag(RingtoneChoice.bundled)
                if let file = model.customRingtoneFile {
                    Text(L10n.ringtoneCustom(settings.customRingtoneTitle ?? L10n.ringtoneCustomFallbackTitle))
                        .tag(RingtoneChoice.custom(file))
                }
            }
            .onChange(of: settings.ringtone) { _, _ in previewer.stop() }
            Button(L10n.ringtoneImport) { showRingtoneImporter = true }
                .disabled(model.importingRingtone)
            Button(previewer.isPlaying ? L10n.ringtonePreviewStop : L10n.ringtonePreview) {
                previewer.toggle(settings.ringtone)
            }
            .disabled(settings.ringtone == .system || calls.current != nil)
            if let message = model.ringtoneMessage {
                Text(message)
                    .font(.footnote)
                    .foregroundStyle(.secondary)
            }
            Toggle(L10n.showInRecents, isOn: $settings.includeCallsInRecents)
            if alarms.isSupported {
                Toggle(L10n.alarmKitBackup, isOn: $settings.alarmKitEnabled)
                    .onChange(of: settings.alarmKitEnabled) { _, on in
                        if on { model.requestAlarmAuthorization() }
                    }
                LabeledContent(L10n.alarmKitAuth, value: alarmAuthText)
            } else {
                Text(L10n.alarmKitUnsupported)
                    .foregroundStyle(.secondary)
            }
        } header: {
            Text(L10n.sectionSettings)
        } footer: {
            VStack(alignment: .leading, spacing: 6) {
                Text(L10n.ringtoneFooter)
                Text(L10n.showInRecentsFooter)
                if alarms.isSupported { Text(L10n.alarmKitFooter) }
            }
        }
    }

    private var debugSection: some View {
        Section {
            if alarms.isSupported {
                Toggle(L10n.m0AlarmTest, isOn: $settings.m0AlarmTest)
                    .onChange(of: settings.m0AlarmTest) { _, on in
                        if on { model.requestAlarmAuthorization() }
                    }
                Button(L10n.cancelAllAlarms) {
                    alarms.cancelAll()
                    model.message = L10n.alarmsCanceled
                }
            }
            Button(L10n.simulateCall) {
                IncomingPushHandler.shared.simulateIncomingCall(after: 5)
                model.message = L10n.simulateScheduled
            }
            Button(L10n.simulateBrokenPush) {
                IncomingPushHandler.shared.simulateBrokenPush()
            }
            NavigationLink(L10n.logViewer) { LogView() }
        } header: {
            Text(L10n.sectionDebug)
        } footer: {
            if alarms.isSupported { Text(L10n.m0AlarmFooter) }
        }
    }

    // MARK: - Text helpers

    private var micText: String {
        switch model.micPermission {
        case .granted: return L10n.micGranted
        case .denied: return L10n.micDenied
        default: return L10n.micUndetermined
        }
    }

    private var notificationText: String {
        switch missedCalls.authorization {
        case .authorized, .provisional, .ephemeral: return L10n.notificationsAuthorized
        case .denied: return L10n.notificationsDenied
        default: return L10n.notificationsNotDetermined
        }
    }

    private var alarmAuthText: String {
        switch model.alarmAuthorization {
        case .authorized: return L10n.alarmKitAuthorized
        case .denied: return L10n.alarmKitDenied
        case .notDetermined: return L10n.alarmKitNotDetermined
        case .unsupported: return L10n.alarmKitUnsupported
        }
    }

    static func format(_ date: Date) -> String {
        let f = DateFormatter()
        f.locale = Locale(identifier: "zh_Hant_TW")
        f.dateFormat = "yyyy-MM-dd HH:mm:ss"
        return f.string(from: date)
    }
}
