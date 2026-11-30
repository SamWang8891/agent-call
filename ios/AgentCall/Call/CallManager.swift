import AVFoundation
import CallKit
import UIKit

/// Owns the CXProvider, the audio engine and the per-call state machine
/// (plan.md section 10.3; follow its order exactly).
///
/// Threading: everything runs on the main queue. The provider delegate queue
/// is main, PushKit uses main, MediaSession and AudioEngine call back on main.
final class CallManager: NSObject, ObservableObject {
    static let shared = CallManager()
    /// plan.md section 19: CallKit sometimes never calls didActivate.
    static let activationTimeout: TimeInterval = 2
    /// Callbacks: from fulfilling CXStartCallAction to didActivate.
    static let outgoingActivationTimeout: TimeInterval = 5

    /// One-line description of the current call for the status screen.
    @Published private(set) var statusLine: String?
    /// The call the in-app call screen shows (nil = no call).
    @Published private(set) var current: CallSnapshot?

    let provider: CXProvider
    private let controller = CXCallController()
    private let audio = AudioEngine()
    private var calls: [UUID: ActiveCall] = [:]
    private let settings: AppSettings
    private let alarms: AlarmEscalation
    private let missed: MissedCallNotifier

    private init(settings: AppSettings = .shared, alarms: AlarmEscalation = .shared, missed: MissedCallNotifier = .shared) {
        self.settings = settings
        self.alarms = alarms
        self.missed = missed
        provider = CXProvider(configuration: Self.makeConfiguration(settings: settings))
        super.init()
        provider.setDelegate(self, queue: DispatchQueue.main)
        audio.delegate = self
        if AppInfo.isRunningTests {
            // Integration tests run real calls in the simulator: keep the Mac silent.
            audio.outputVolume = 0
        }
        settings.onProviderSettingsChanged = { [weak self] in self?.refreshConfiguration() }
        observeAudioSession()
        Log.info(.call, "CallKit provider ready (ringtone=\(settings.ringtone.storageValue), recents=\(settings.includeCallsInRecents))")
    }

    /// Calls CallKit knows about, for the push planner.
    var trackedCalls: [TrackedCall] {
        calls.values.map { TrackedCall(uuid: $0.uuid, callID: $0.push.callID, attempt: $0.push.attempt) }
    }

    /// Bundled silent sound (tools/gen_earcons.sh), used as the ringtone of
    /// the unit-test host.
    static let silentRingtone = "silence.caf"

    /// Ends every call at once without telling the server (test teardown).
    func endAllCallsForTesting() {
        for call in Array(calls.values) {
            if call.phase != .ended {
                provider.reportCall(with: call.uuid, endedAt: Date(), reason: .remoteEnded)
            }
            finish(call, sending: nil)
        }
        audio.stopLoopingEarcon()
        audio.stop()
    }

    /// Gain of the call audio engine (0 in the unit-test host).
    var audioOutputVolume: Float { audio.outputVolume }

    /// True while any call (incoming or callback) exists.
    var hasCall: Bool { !calls.isEmpty }

    /// Current phase of a tracked call (nil once it ended). For tests and debugging.
    func phase(of uuid: UUID) -> ActiveCall.Phase? {
        calls[uuid]?.phase
    }

    // MARK: - Provider configuration

    static func makeConfiguration(settings: AppSettings) -> CXProviderConfiguration {
        let config = CXProviderConfiguration()
        config.supportsVideo = false
        config.maximumCallGroups = 1
        config.maximumCallsPerCallGroup = 1
        config.supportedHandleTypes = [.generic, .phoneNumber, .emailAddress]
        config.includesCallsInRecents = settings.includeCallsInRecents
        // The test host rings with silence so simulator test runs stay quiet.
        config.ringtoneSound = AppInfo.isRunningTests ? Self.silentRingtone : ringtoneSound(for: settings.ringtone)
        if let icon = UIImage(named: "CallKitIcon")?.pngData() {
            config.iconTemplateImageData = icon
        }
        return config
    }

    /// `ringtoneSound` for a choice; a custom file that disappeared falls
    /// back to the system ringtone.
    static func ringtoneSound(for choice: RingtoneChoice, library: RingtoneLibrary = RingtoneLibrary()) -> String? {
        if case .custom(let name) = choice, !library.exists(name) {
            Log.warn(.call, "custom ringtone \(name) is missing; using the system ringtone")
            return nil
        }
        return choice.soundName
    }

    private func refreshConfiguration() {
        provider.configuration = Self.makeConfiguration(settings: settings)
        Log.info(.call, "provider configuration rebuilt (ringtone=\(provider.configuration.ringtoneSound ?? "system"), recents=\(settings.includeCallsInRecents))")
    }

    static func callUpdate(callerName: String, handle: String, type: CXHandle.HandleType, dtmf: Bool) -> CXCallUpdate {
        let update = CXCallUpdate()
        update.remoteHandle = CXHandle(type: type, value: handle)
        update.localizedCallerName = callerName
        update.hasVideo = false
        update.supportsDTMF = dtmf
        update.supportsHolding = false
        update.supportsGrouping = false
        update.supportsUngrouping = false
        return update
    }

    // MARK: - Reporting (called from the push handler)

    /// Reports a real call. `completion` runs from CallKit's completion block
    /// (after the report finished, successfully or not); the PushKit
    /// completion must be called from there.
    func reportIncomingCall(_ push: CallPush, simulated: Bool, completion: @escaping () -> Void) {
        let uuid = UUID()
        let call = ActiveCall(uuid: uuid, push: push, simulated: simulated)
        // Track before reporting so any early delegate callback finds it.
        calls[uuid] = call
        let update = Self.callUpdate(callerName: push.callerName, handle: push.handle, type: push.handleType.cxType, dtmf: true)
        Log.info(.call, "reportNewIncomingCall \(call.shortID) call_id=\(push.callID) attempt=\(push.attempt) handle=\(push.handleType.rawValue):\(push.handle) mode=\(push.mode) priority=\(push.priority)\(simulated ? " (simulated)" : "")")
        provider.reportNewIncomingCall(with: uuid, update: update) { [weak self] error in
            onMain {
                defer { completion() }
                guard let self else { return }
                if let error {
                    Log.error(.call, "reportNewIncomingCall \(call.shortID) failed: \(Self.describe(error))")
                    call.phase = .ended
                    self.calls[uuid] = nil
                    self.publishState()
                    self.callBlocked(push, reason: Self.incomingCallErrorName(error), simulated: simulated)
                    return
                }
                self.callReported(call)
            }
        }
    }

    /// Reports an "unknown caller" call and ends it at once (broken payload,
    /// or a cancel for a call we do not have). Keeps PushKit happy.
    func reportPlaceholderAndEnd(_ reason: PlaceholderReason, completion: @escaping () -> Void) {
        let uuid = UUID()
        let short = String(uuid.uuidString.prefix(8))
        let update = Self.callUpdate(callerName: L10n.unknownCaller, handle: "agentcall", type: .generic, dtmf: false)
        Log.warn(.call, "reporting placeholder call \(short): \(reason)")
        provider.reportNewIncomingCall(with: uuid, update: update) { [weak self] error in
            onMain {
                if let error {
                    Log.error(.call, "placeholder \(short) report failed: \(Self.describe(error))")
                } else {
                    self?.provider.reportCall(with: uuid, endedAt: Date(), reason: reason.endReason)
                    Log.info(.call, "placeholder \(short) ended (\(reason.endReason.logName))")
                }
                completion()
            }
        }
    }

    /// Ends a tracked call because the server said so (cancel push,
    /// superseded attempt). Sends nothing to the server.
    func endRemotely(_ uuid: UUID, why: String) {
        guard let call = calls[uuid] else { return }
        Log.info(.call, "ending \(call.shortID) (\(why))")
        provider.reportCall(with: uuid, endedAt: Date(), reason: .remoteEnded)
        finish(call, sending: nil)
    }

    private func callReported(_ call: ActiveCall) {
        guard call.phase == .ringing, calls[call.uuid] != nil else {
            Log.info(.call, "call \(call.shortID) changed before the report completed (\(call.phase.rawValue))")
            return
        }
        Log.info(.call, "call \(call.shortID) ringing; local ring timeout \(call.push.ringTimeout) s")
        let uuid = call.uuid
        call.ringTimer = OneShotTimer(after: TimeInterval(call.push.ringTimeout)) { [weak self] in
            self?.ringTimedOut(uuid)
        }
        if call.simulated {
            Log.info(.call, "simulated call: no media connection")
        } else {
            connectMedia(call)
        }
        alarms.handleIncomingCall(call.push, settings: settings)
        publishState()
    }

    /// CallKit refused the call (Focus, DND, blocked caller, …): tell the
    /// server right away so it can retry, instead of waiting for its ack
    /// timeout. The backup alarm is still scheduled: a blocked call is the
    /// case it exists for.
    private func callBlocked(_ push: CallPush, reason: String, simulated: Bool) {
        alarms.handleIncomingCall(push, settings: settings)
        noteEnding(.blocked(reason), push: push, phase: .ringing, outgoing: false)
        if simulated {
            Log.info(.call, "simulated call blocked (\(reason)); no server to tell")
            return
        }
        MediaSession.notifyBlocked(push: push, detail: reason, appVersion: AppInfo.version)
    }

    private func connectMedia(_ call: ActiveCall) {
        let push = call.push
        guard let url = MediaSession.connectURL(wsURL: push.wsURL, token: push.callToken) else {
            Log.error(.ws, "cannot build media URL from ws_url")
            return
        }
        let media = MediaSession(url: url) { [weak call] in
            guard let call else {
                return .hello(callID: push.callID, attempt: push.attempt, appVersion: AppInfo.version, state: .ringing)
            }
            return Self.hello(for: call)
        }
        media.delegate = self
        call.media = media
        media.connect()
    }

    // MARK: - Phone-started calls (media-protocol.md, "Phone-started sessions (callback, dial)")

    /// Starts an outgoing CallKit call for a callback session.
    func startCallback(fetch: @escaping ActiveCall.CallbackFetch, onFailure: @escaping (String) -> Void) {
        startOutgoing(.callback, fetch: fetch, onFailure: onFailure)
    }

    /// Starts an outgoing CallKit call (callback or dial). The handle and
    /// caller name are what iPhone Recents shows ("Hermes" for a dial). `fetch`
    /// does the POST (/callback or /dial) once CallKit has performed the start
    /// action; `onFailure` gets a short zh-TW message for the home screen.
    func startOutgoing(_ kind: OutgoingKind, fetch: @escaping ActiveCall.CallbackFetch, onFailure: @escaping (String) -> Void) {
        guard calls.isEmpty else {
            Log.warn(.call, "\(kind.logName) refused: a call is already running")
            onFailure(L10n.callbackBusy)
            return
        }
        let uuid = UUID()
        let call = ActiveCall(uuid: uuid, push: .pendingOutgoing(kind), simulated: false, kind: kind)
        call.callbackFetch = fetch
        call.onFailure = onFailure
        calls[uuid] = call
        publishState()
        let action = CXStartCallAction(call: uuid, handle: CXHandle(type: .generic, value: kind.handle))
        action.isVideo = false
        Log.info(.call, "\(kind.logName) \(call.shortID): requesting CXStartCallAction")
        controller.request(CXTransaction(action: action)) { [weak self] error in
            onMain {
                guard let error else { return }
                Log.error(.call, "\(kind.logName) \(call.shortID): start transaction failed: \(error.localizedDescription)")
                guard let self, self.calls[uuid] != nil else { return }
                call.phase = .ended
                self.calls[uuid] = nil
                self.publishState()
                onFailure(kind.failureMessage(error.localizedDescription))
            }
        }
    }

    private func callbackSessionResult(_ uuid: UUID, _ result: Result<CallPush, Error>) {
        guard let call = calls[uuid], call.phase != .ended else {
            Log.warn(.call, "callback session result for a call that already ended")
            return
        }
        switch result {
        case .failure(let error):
            Log.error(.call, "\(call.logName) \(call.shortID): POST failed: \(error.localizedDescription)")
            provider.reportCall(with: uuid, endedAt: Date(), reason: .failed)
            call.onFailure?(Self.outgoingErrorMessage(error, kind: call.outgoingKind ?? .callback))
            finish(call, sending: nil)
        case .success(let push):
            Log.info(.call, "\(call.logName) \(call.shortID): session \(push.callID); connecting")
            call.push = push
            connectMedia(call)
            sendAnsweredIfReady(call)
            publishState()
        }
    }

    /// Callbacks send `answered` once the engine runs and the socket exists,
    /// whichever comes last (it goes out after `hello`).
    private func sendAnsweredIfReady(_ call: ActiveCall) {
        guard call.outgoing, call.phase == .active, let media = call.media, !call.answeredSent else { return }
        call.answeredSent = true
        media.send(.answered)
    }

    // MARK: - User actions from the in-app call screen (through CallKit)

    func requestEnd(_ uuid: UUID) {
        request(CXEndCallAction(call: uuid), what: "end")
    }

    func requestMute(_ uuid: UUID, on: Bool) {
        request(CXSetMutedCallAction(call: uuid, muted: on), what: "mute \(on)")
    }

    func requestDTMF(_ uuid: UUID, digits: String) {
        request(CXPlayDTMFCallAction(call: uuid, digits: digits, type: .singleTone), what: "DTMF \(digits)")
    }

    private func request(_ action: CXCallAction, what: String) {
        controller.request(CXTransaction(action: action)) { error in
            if let error { Log.error(.call, "\(what) request failed: \(error.localizedDescription)") }
        }
    }

    /// `hello` for a (re)connect. Callbacks are "active" from the first hello
    /// (media-protocol.md, "Callback sessions"); pushed calls until answered
    /// are "ringing".
    static func hello(for call: ActiveCall) -> OutgoingMessage {
        let state: HelloState = call.outgoing || call.phase == .active ? .active : .ringing
        return .hello(callID: call.push.callID, attempt: call.push.attempt, appVersion: AppInfo.version, state: state)
    }

    // MARK: - Local endings

    /// Posts a missed-call notification when this ending counts as missed
    /// (`MissedCallPolicy`). Call it before `finish`, while the phase is still
    /// the one the call ended in.
    private func noteEnding(_ ending: CallEnding, push: CallPush, phase: ActiveCall.Phase, outgoing: Bool) {
        guard MissedCallPolicy.isMissed(ending, phase: phase, outgoing: outgoing) else { return }
        missed.postMissedCall(push, ending: ending)
    }

    private func ringTimedOut(_ uuid: UUID) {
        guard let call = calls[uuid], call.phase == .ringing else { return }
        Log.info(.call, "ring timeout (\(call.push.ringTimeout) s): \(call.shortID) unanswered")
        provider.reportCall(with: uuid, endedAt: Date(), reason: .unanswered)
        noteEnding(.ringTimeout, push: call.push, phase: call.phase, outgoing: call.outgoing)
        finish(call, sending: .ended(reason: .ringTimeout, detail: nil))
    }

    private func activationTimedOut(_ uuid: UUID) {
        guard let call = calls[uuid], call.phase == .answering || (call.outgoing && call.phase == .connecting) else { return }
        Log.error(.call, "didActivate did not arrive in time for \(call.shortID); ending call")
        provider.reportCall(with: uuid, endedAt: Date(), reason: .failed)
        call.onFailure?(L10n.callbackAudioFailed)
        finish(call, sending: .ended(reason: .error, detail: "didActivate timeout"), cancelAlarm: true)
    }

    /// Common teardown. `final` goes out before the socket closes.
    private func finish(_ call: ActiveCall, sending final: OutgoingMessage?, cancelAlarm: Bool = false) {
        guard call.phase != .ended else { return }
        call.phase = .ended
        call.cancelTimers()
        call.uplinkOpen = false
        if let media = call.media {
            if media.audioFramesSent > 0 { Log.info(.ws, "uplink frames sent this call: \(media.audioFramesSent)") }
            media.close(sending: final)
        }
        call.media = nil
        if cancelAlarm { alarms.cancel(callID: call.push.callID) }
        calls[call.uuid] = nil
        if !calls.values.contains(where: { $0.phase == .active }) {
            audio.stop()
        }
        publishState()
    }

    // MARK: - Server messages

    private func handle(_ message: IncomingMessage, for call: ActiveCall) {
        let activity = call.activity.next(after: message)
        if activity != call.activity {
            call.activity = activity
            publishState()
        }
        switch message {
        case .ringCancel(let reason):
            Log.info(.call, "ring_cancel (\(reason ?? "-")): ending \(call.shortID)")
            provider.reportCall(with: call.uuid, endedAt: Date(), reason: .remoteEnded)
            noteEnding(.ringCancel(reason: reason), push: call.push, phase: call.phase, outgoing: call.outgoing)
            finish(call, sending: nil)

        case .hangup(let reason):
            Log.info(.call, "hangup (\(reason ?? "-")): ending \(call.shortID)")
            if call.outgoingKind == .callback && reason == "completed" {
                // The callback session went through every missed call.
                missed.clearAllMissed()
            }
            audio.stopLoopingEarcon()
            audio.flushPlayback()
            provider.reportCall(with: call.uuid, endedAt: Date(), reason: .remoteEnded)
            finish(call, sending: nil)

        case let .playStart(seq, sampleRate):
            guard call.phase == .active else {
                Log.warn(.audio, "play_start seq=\(seq) while \(call.phase.rawValue); ignored")
                return
            }
            audio.stopLoopingEarcon()
            audio.beginClip(seq: seq, sampleRate: sampleRate)

        case .playEnd(let seq):
            audio.endClip(seq: seq)

        case let .listen(seq, cue, maxSeconds):
            guard call.phase == .active else {
                Log.warn(.audio, "listen seq=\(seq) while \(call.phase.rawValue); ignored")
                return
            }
            startListening(call, seq: seq, cue: cue, maxSeconds: maxSeconds)

        case .stopListening(let seq):
            stopListening(call, seq: seq, why: "stop_listening")

        case let .earcon(name, loop):
            guard let earcon = Earcon(rawValue: name) else {
                Log.warn(.audio, "unknown earcon \(name); ignored")
                return
            }
            audio.playEarcon(earcon, loop: loop)

        case .earconStop:
            audio.stopLoopingEarcon()

        case .ping, .pong, .unknown:
            break
        }
    }

    /// `listen`: flush queued speech, stop loops, play the beep, open the mic
    /// when the beep has finished (half duplex).
    private func startListening(_ call: ActiveCall, seq: Int, cue: ListenCue, maxSeconds: Int?) {
        audio.flushPlayback()
        audio.stopLoopingEarcon()
        closeUplink(call)
        call.listenSeq = seq
        call.framesThisWindow = 0

        let open: () -> Void = { [weak self, weak call] in
            guard let self, let call, call.listenSeq == seq, !call.uplinkOpen, call.phase == .active else { return }
            call.beepFallback?.cancel()
            call.uplinkOpen = true
            self.applyUplinkGate(call)
            Log.info(.audio, "listen seq=\(seq): mic open\(call.muted ? " (but muted)" : "")")
        }
        if cue == .beep {
            audio.playEarcon(.listenBeep, loop: false, completion: open)
            // In case the completion never arrives (engine restart, …).
            call.beepFallback = OneShotTimer(after: audio.earconDuration(.listenBeep) + 0.5, open)
        } else {
            open()
        }
        if let maxSeconds, maxSeconds > 0 {
            let limit = TimeInterval(maxSeconds) + 5
            call.listenGuard = OneShotTimer(after: limit) { [weak self, weak call] in
                guard let self, let call, call.listenSeq == seq else { return }
                Log.warn(.audio, "no stop_listening \(Int(limit)) s after listen seq=\(seq); closing mic locally")
                self.stopListening(call, seq: seq, why: "local max_seconds guard")
            }
        }
    }

    private func stopListening(_ call: ActiveCall, seq: Int, why: String) {
        if let current = call.listenSeq, current != seq {
            Log.warn(.audio, "stop_listening seq=\(seq) but listening seq=\(current); closing anyway")
        }
        call.listenSeq = nil
        closeUplink(call)
        Log.info(.audio, "mic closed (\(why)) seq=\(seq); \(call.framesThisWindow) frames sent")
    }

    private func closeUplink(_ call: ActiveCall) {
        call.uplinkOpen = false
        call.beepFallback?.cancel()
        call.listenGuard?.cancel()
        applyUplinkGate(call)
    }

    private func applyUplinkGate(_ call: ActiveCall) {
        audio.setUplinkEnabled(call.uplinkOpen && !call.muted && call.phase == .active)
    }

    private var activeCall: ActiveCall? {
        calls.values.first { $0.phase == .active }
    }

    private func call(for session: MediaSession) -> ActiveCall? {
        calls.values.first { $0.media === session }
    }

    // MARK: - Status

    private func publishState() {
        // Prefer the call that has (or is getting) audio over a ringing one.
        let focused = calls.values.filter { $0.phase != .ringing }.max(by: { $0.createdAt < $1.createdAt })
        guard let call = focused ?? calls.values.max(by: { $0.createdAt < $1.createdAt }) else {
            statusLine = nil
            if current != nil { current = nil }
            return
        }
        let snapshot = call.snapshot
        if current != snapshot { current = snapshot }
        let phase: String
        switch call.phase {
        case .ringing: phase = L10n.phaseRinging
        case .answering, .connecting: phase = L10n.phaseAnswering
        case .active: phase = L10n.phaseActive
        case .ended: phase = L10n.phaseEnded
        }
        statusLine = call.outgoing
            ? "\(call.push.callerName) · \(phase)"
            : "\(call.push.callerName)（\(L10n.attempt(call.push.attempt))）· \(phase)"
    }

    // MARK: - Helpers

    private func configureAudioSession() {
        // Only configure. CallKit activates the session and then calls
        // provider(_:didActivate:); activating it ourselves breaks that.
        let session = AVAudioSession.sharedInstance()
        do {
            try session.setCategory(.playAndRecord, mode: .voiceChat, options: [.allowBluetoothHFP])
            Log.info(.audio, "session configured: playAndRecord / voiceChat / allowBluetoothHFP")
        } catch {
            Log.error(.audio, "setCategory failed: \(error.localizedDescription)")
        }
    }

    private func observeAudioSession() {
        let center = NotificationCenter.default
        center.addObserver(forName: AVAudioSession.routeChangeNotification, object: nil, queue: .main) { note in
            let raw = note.userInfo?[AVAudioSessionRouteChangeReasonKey] as? UInt ?? 0
            let outputs = AVAudioSession.sharedInstance().currentRoute.outputs.map(\.portType.rawValue).joined(separator: ",")
            Log.info(.audio, "route change reason=\(raw) out=[\(outputs)]")
        }
        center.addObserver(forName: AVAudioSession.interruptionNotification, object: nil, queue: .main) { note in
            let type = note.userInfo?[AVAudioSessionInterruptionTypeKey] as? UInt ?? 0
            Log.warn(.audio, "audio session interruption type=\(type == 1 ? "began" : "ended")")
        }
        center.addObserver(forName: AVAudioSession.mediaServicesWereResetNotification, object: nil, queue: .main) { _ in
            Log.error(.audio, "media services were reset")
        }
    }

    /// `ended.detail` for a call iOS ended by itself (media-protocol.md).
    static let systemEndDetail = "system"

    /// What to tell the server when CallKit performs an end action.
    /// The user can only decline while ringing or hang up once active; an end
    /// that arrives between answer and didActivate comes from iOS itself.
    static func endMessage(for phase: ActiveCall.Phase) -> OutgoingMessage {
        switch phase {
        case .ringing: return .declined
        case .answering: return .ended(reason: .error, detail: systemEndDetail)
        case .connecting, .active, .ended: return .ended(reason: .userHangup, detail: nil)
        }
    }

    /// `CXErrorCodeIncomingCallError` case name (sent as `ended.detail` for a
    /// blocked call); other errors become "<domain>#<code>".
    static func incomingCallErrorName(_ error: Error) -> String {
        let ns = error as NSError
        guard ns.domain == CXErrorDomainIncomingCall else { return "\(ns.domain)#\(ns.code)" }
        switch ns.code {
        case 1: return "unentitled"
        case 2: return "callUUIDAlreadyExists"
        case 3: return "filteredByDoNotDisturb"
        case 4: return "filteredByBlockList"
        case 5: return "filteredDuringRestrictedSharingMode"
        case 6: return "callIsProtected"
        case 7: return "filteredBySensitiveParticipants"
        default: return "unknown"
        }
    }

    static func describe(_ error: Error) -> String {
        let ns = error as NSError
        return "\(incomingCallErrorName(error)) (\(ns.domain) \(ns.code)) \(ns.localizedDescription)"
    }
}

// MARK: - CXProviderDelegate

extension CallManager: CXProviderDelegate {
    func providerDidBegin(_ provider: CXProvider) {
        Log.info(.call, "provider did begin")
    }

    func providerDidReset(_ provider: CXProvider) {
        Log.warn(.call, "provider did reset; ending \(calls.count) call(s)")
        for call in Array(calls.values) {
            finish(call, sending: .ended(reason: .error, detail: Self.systemEndDetail))
        }
        audio.stop()
    }

    func provider(_ provider: CXProvider, perform action: CXStartCallAction) {
        guard let call = calls[action.callUUID], call.outgoing, call.phase == .connecting else {
            Log.warn(.call, "start action for a call the app did not start; failing it")
            action.fail()
            return
        }
        Log.info(.call, "\(call.logName) \(call.shortID): start action")
        configureAudioSession()
        provider.reportOutgoingCall(with: call.uuid, startedConnectingAt: Date())
        action.fulfill()
        // Name shown in the call UI and in Recents.
        let kind = call.outgoingKind ?? .callback
        provider.reportCall(with: call.uuid, updated: Self.callUpdate(callerName: kind.callerName, handle: kind.handle, type: .generic, dtmf: true))
        let uuid = call.uuid
        call.activationTimer = OneShotTimer(after: Self.outgoingActivationTimeout) { [weak self] in
            self?.activationTimedOut(uuid)
        }
        guard let fetch = call.callbackFetch else { return }
        call.callbackFetch = nil
        fetch { [weak self] result in
            onMain { self?.callbackSessionResult(uuid, result) }
        }
    }

    func provider(_ provider: CXProvider, perform action: CXAnswerCallAction) {
        guard let call = calls[action.callUUID], call.phase == .ringing else {
            Log.warn(.call, "answer for unknown or non-ringing call \(action.callUUID.uuidString.prefix(8))")
            action.fail()
            return
        }
        Log.info(.call, "answer \(call.shortID)")
        // An earlier attempt of this call may have left a missed-call notification.
        missed.clearMissed(callID: call.push.callID)
        call.ringTimer?.cancel()
        configureAudioSession()
        call.phase = .answering
        let uuid = call.uuid
        call.activationTimer = OneShotTimer(after: Self.activationTimeout) { [weak self] in
            self?.activationTimedOut(uuid)
        }
        action.fulfill()
        publishState()
    }

    func provider(_ provider: CXProvider, perform action: CXEndCallAction) {
        guard let call = calls[action.callUUID] else {
            Log.info(.call, "end for untracked call \(action.callUUID.uuidString.prefix(8))")
            action.fulfill()
            return
        }
        let final = Self.endMessage(for: call.phase)
        switch call.phase {
        case .ringing: Log.info(.call, "decline \(call.shortID)")
        case .answering: Log.warn(.call, "\(call.shortID) ended by iOS while answering (before didActivate)")
        default: Log.info(.call, "hang up \(call.shortID)")
        }
        finish(call, sending: final, cancelAlarm: true)
        action.fulfill()
    }

    func provider(_ provider: CXProvider, perform action: CXSetHeldCallAction) {
        Log.warn(.call, "hold is not supported")
        action.fail()
    }

    func provider(_ provider: CXProvider, perform action: CXSetMutedCallAction) {
        guard let call = calls[action.callUUID] else {
            action.fail()
            return
        }
        call.muted = action.isMuted
        applyUplinkGate(call)
        call.media?.send(.muted(on: action.isMuted))
        Log.info(.call, "mute \(action.isMuted ? "on" : "off")")
        action.fulfill()
        publishState()
    }

    func provider(_ provider: CXProvider, perform action: CXPlayDTMFCallAction) {
        guard let call = calls[action.callUUID] else {
            action.fail()
            return
        }
        Log.info(.call, "DTMF \(action.digits)")
        call.media?.send(.dtmf(digits: action.digits))
        action.fulfill()
    }

    func provider(_ provider: CXProvider, timedOutPerforming action: CXAction) {
        Log.error(.call, "CallKit action timed out: \(type(of: action))")
    }

    func provider(_ provider: CXProvider, didActivate audioSession: AVAudioSession) {
        Log.info(.audio, "didActivate: category=\(audioSession.category.rawValue) mode=\(audioSession.mode.rawValue) rate=\(Int(audioSession.sampleRate))")
        guard let call = calls.values.first(where: { $0.phase == .answering || ($0.outgoing && $0.phase == .connecting) }) else {
            if activeCall != nil {
                Log.info(.audio, "session re-activated during the call; restarting the engine")
                do { try audio.start() } catch { Log.error(.audio, "engine restart failed: \(error.localizedDescription)") }
            } else {
                Log.warn(.audio, "didActivate without an answering call")
            }
            return
        }
        call.activationTimer?.cancel()
        do {
            try audio.start()
        } catch {
            Log.error(.audio, "engine start failed: \(error.localizedDescription)")
            provider.reportCall(with: call.uuid, endedAt: Date(), reason: .failed)
            call.onFailure?(L10n.callbackAudioFailed)
            finish(call, sending: .ended(reason: .error, detail: "audio engine start failed"), cancelAlarm: true)
            return
        }
        call.phase = .active
        call.connectedAt = Date()
        if call.outgoing {
            // The callback socket may still be on its way; answered follows hello.
            Log.info(.call, "\(call.logName) \(call.shortID) audio up")
            sendAnsweredIfReady(call)
        } else if call.simulated {
            Log.info(.call, "simulated call \(call.shortID) active; playing the done earcon")
            audio.playEarcon(.done, loop: false)
        } else if call.media == nil {
            // The socket failed while ringing. Connect now; the hello says
            // state "active", which the server takes as the answer.
            Log.info(.ws, "no media connection for \(call.shortID) yet; connecting now that it is answered")
            connectMedia(call)
        } else {
            call.media?.send(.answered)
        }
        alarms.cancel(callID: call.push.callID)
        publishState()
    }

    func provider(_ provider: CXProvider, didDeactivate audioSession: AVAudioSession) {
        Log.info(.audio, "didDeactivate")
        audio.stop()
    }
}

// MARK: - Media and audio callbacks

extension CallManager: MediaSessionDelegate {
    func mediaSession(_ session: MediaSession, didReceive message: IncomingMessage) {
        guard let call = call(for: session) else { return }
        handle(message, for: call)
    }

    func mediaSession(_ session: MediaSession, didReceiveAudio data: Data) {
        guard let call = call(for: session), call.phase == .active else { return }
        audio.enqueue(data)
    }

    func mediaSessionDidOpen(_ session: MediaSession) {
        guard let call = call(for: session), call.outgoing, !call.connectedReported else { return }
        call.connectedReported = true
        provider.reportOutgoingCall(with: call.uuid, connectedAt: Date())
        Log.info(.call, "\(call.logName) \(call.shortID): connected")
    }

    func mediaSession(_ session: MediaSession, didFail reason: String) {
        guard let call = call(for: session) else { return }
        call.media = nil
        if call.outgoing {
            Log.error(.call, "\(call.logName) \(call.shortID) media failed (\(reason)); ending call")
            provider.reportCall(with: call.uuid, endedAt: Date(), reason: .failed)
            call.onFailure?((call.outgoingKind ?? .callback).socketFailureMessage)
            finish(call, sending: nil)
            return
        }
        if call.phase == .ringing {
            // Keep ringing until ring_timeout_s: waking the user matters more
            // than the socket. Answering connects again (see didActivate).
            Log.warn(.call, "media connection failed for \(call.shortID) while ringing (\(reason)); keeps ringing, reconnects on answer")
            return
        }
        Log.error(.call, "media connection failed for \(call.shortID) (\(reason)); ending call")
        provider.reportCall(with: call.uuid, endedAt: Date(), reason: .failed)
        finish(call, sending: nil)
    }
}

extension CallManager: AudioEngineDelegate {
    func audioEngine(_ engine: AudioEngine, didFinishClip seq: Int) {
        guard let call = activeCall else { return }
        Log.info(.audio, "clip seq=\(seq) played")
        call.media?.send(.playbackDone(seq: seq))
        let activity = call.activity.afterPlaybackDone()
        if activity != call.activity {
            call.activity = activity
            publishState()
        }
    }

    func audioEngine(_ engine: AudioEngine, didCapture frame: Data) {
        // Second gate on main: never send outside listen/stop_listening or while muted.
        guard let call = activeCall, call.uplinkOpen, !call.muted else { return }
        call.framesThisWindow += 1
        call.media?.sendAudio(frame)
    }
}

extension CXCallEndedReason {
    var logName: String {
        switch self {
        case .failed: return "failed"
        case .remoteEnded: return "remoteEnded"
        case .unanswered: return "unanswered"
        case .answeredElsewhere: return "answeredElsewhere"
        case .declinedElsewhere: return "declinedElsewhere"
        @unknown default: return "reason \(rawValue)"
        }
    }
}
