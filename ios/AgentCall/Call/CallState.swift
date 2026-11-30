import Foundation

/// What the call is doing right now, for the in-app call screen.
/// Derived from media messages (pure, see `next(after:)`).
enum CallActivity: Equatable {
    /// Before the first server message (answer / callback still setting up).
    case connecting
    /// `play_start` … until the clip has played.
    case playing
    /// `listen`: the user should speak.
    case listening
    /// `earcon processing_loop`: STT / the caller is thinking.
    case processing
    /// Between steps (clip done, mic closed, loop stopped).
    case waiting

    var label: String {
        switch self {
        case .connecting: return L10n.activityConnecting
        case .playing: return L10n.activityPlaying
        case .listening: return L10n.activityListening
        case .processing: return L10n.activityProcessing
        case .waiting: return L10n.activityWaiting
        }
    }

    func next(after message: IncomingMessage) -> CallActivity {
        switch message {
        case .playStart: return .playing
        case .listen: return .listening
        case .stopListening: return .waiting
        case let .earcon(name, _) where name == Earcon.processingLoop.rawValue: return .processing
        case .earconStop: return self == .processing ? .waiting : self
        case .playEnd, .earcon, .hangup, .ringCancel, .ping, .pong, .unknown: return self
        }
    }

    /// The last queued clip finished playing.
    func afterPlaybackDone() -> CallActivity {
        self == .playing ? .waiting : self
    }

    /// Label shown on the call screen: 連線中 until the audio is up. With an
    /// agent on the line, processing reads 「{name} 思考中…」.
    static func label(phase: ActiveCall.Phase, activity: CallActivity, agentName: String? = nil) -> String {
        guard phase == .active else { return L10n.activityConnecting }
        if activity == .processing, let agentName, !agentName.isEmpty { return L10n.agentThinking(agentName) }
        return activity.label
    }
}

/// Read-only view of the current call for SwiftUI.
struct CallSnapshot: Equatable {
    var uuid: UUID
    var callerName: String
    var outgoing: Bool
    var simulated: Bool
    var phase: ActiveCall.Phase
    var activity: CallActivity
    /// When the audio came up (start of the elapsed-time counter).
    var connectedAt: Date?
    var muted: Bool
    /// Set for a call to an agent (dial).
    var agentName: String? = nil

    var stateLabel: String { CallActivity.label(phase: phase, activity: activity, agentName: agentName) }

    /// "0:07", "12:34", "1:02:03"; empty before the audio is up.
    static func elapsedText(from start: Date?, to now: Date) -> String {
        guard let start else { return " " }
        let total = max(0, Int(now.timeIntervalSince(start)))
        let h = total / 3600, m = (total % 3600) / 60, s = total % 60
        return h > 0 ? String(format: "%d:%02d:%02d", h, m, s) : String(format: "%d:%02d", m, s)
    }

    /// Incoming calls ring in the system UI; our screen takes over once
    /// answered. Callbacks show it from the start.
    var wantsCallScreen: Bool {
        switch phase {
        case .answering, .active: return true
        case .connecting: return outgoing
        case .ringing, .ended: return false
        }
    }
}

// MARK: - Phone-started sessions (media-protocol.md, "Phone-started sessions (callback, dial)")

/// What a phone-started (outgoing) call is.
enum OutgoingKind: Equatable {
    /// Call back the missed calls (POST /callback).
    case callback
    /// Call an agent such as Hermes (POST /dial).
    case dial(Agent)

    /// CallKit handle: what iPhone Recents stores and hands back on a tap.
    var handle: String {
        switch self {
        case .callback: return CallPush.callbackHandle
        case .dial(let agent): return agent.name
        }
    }

    var callerName: String {
        switch self {
        case .callback: return L10n.callbackCallerName
        case .dial(let agent): return agent.name
        }
    }

    var agentName: String? {
        if case .dial(let agent) = self { return agent.name }
        return nil
    }

    var mode: String {
        switch self {
        case .callback: return "callback"
        case .dial: return "inbound"
        }
    }

    var logName: String {
        switch self {
        case .callback: return "callback"
        case .dial(let agent): return "dial \(agent.id)"
        }
    }

    /// Short zh-TW text for the home screen when the session cannot start.
    func failureMessage(_ detail: String) -> String {
        switch self {
        case .callback: return L10n.callbackFailed(detail)
        case .dial: return L10n.dialFailed(detail)
        }
    }

    var socketFailureMessage: String {
        switch self {
        case .callback: return L10n.callbackSocketFailed
        case .dial: return L10n.dialSocketFailed
        }
    }
}

enum CallbackError: LocalizedError, Equatable {
    case invalidResponse(String)

    var errorDescription: String? {
        switch self {
        case .invalidResponse(let field): return "\(L10n.errorBadResponse)（\(field)）"
        }
    }
}

extension CallPush {
    /// CallKit handle of callback calls; also what Recents stores for them.
    static let callbackHandle = "agentcall"

    /// Descriptor of a phone-started call before the server answered the
    /// POST. Never used to connect: `connectMedia` waits for the real one.
    static func pendingOutgoing(_ kind: OutgoingKind) -> CallPush {
        CallPush(
            callID: "", attempt: 1, callerName: kind.callerName, handle: kind.handle,
            handleType: .generic, mode: kind.mode, priority: "normal", ringTimeout: defaultRingTimeout,
            alarmAt: nil, wsURL: URL(string: "wss://pending.invalid/")!, callToken: ""
        )
    }

    static var pendingCallback: CallPush { pendingOutgoing(.callback) }

    /// The push-like descriptor of a phone-started session, so the media
    /// pipeline is shared with pushed calls.
    static func outgoing(_ kind: OutgoingKind, callID: String, wsURL: String, callToken: String) throws -> CallPush {
        guard !callID.isEmpty else { throw CallbackError.invalidResponse("call_id") }
        guard let url = URL(string: wsURL), let scheme = url.scheme?.lowercased(),
              scheme == "ws" || scheme == "wss", url.host?.isEmpty == false
        else { throw CallbackError.invalidResponse("ws_url") }
        guard !callToken.isEmpty else { throw CallbackError.invalidResponse("call_token") }
        var push = pendingOutgoing(kind)
        push.callID = callID
        push.wsURL = url
        push.callToken = callToken
        return push
    }

    static func callback(_ response: APIClient.CallbackResponse) throws -> CallPush {
        try outgoing(.callback, callID: response.callID, wsURL: response.wsURL, callToken: response.callToken)
    }

    /// The server's display name wins over the cached one.
    static func dial(_ response: APIClient.DialResponse, agent: Agent) throws -> CallPush {
        let name = response.agent.isEmpty ? agent.name : response.agent
        return try outgoing(.dial(Agent(id: agent.id, name: name)), callID: response.callID,
                            wsURL: response.wsURL, callToken: response.callToken)
    }
}

extension CallManager {
    /// Short zh-TW text for the home screen when a phone-started call cannot start.
    static func outgoingErrorMessage(_ error: Error, kind: OutgoingKind) -> String {
        if let api = error as? APIClient.APIError {
            if api.status == 409 || api.code == "device_busy" { return L10n.callbackBusy }
            if api.code == "agent_not_found" { return L10n.agentNotFound }
            return kind.failureMessage(api.localizedDescription)
        }
        return kind.failureMessage(error.localizedDescription)
    }

    static func callbackErrorMessage(_ error: Error) -> String {
        outgoingErrorMessage(error, kind: .callback)
    }
}
