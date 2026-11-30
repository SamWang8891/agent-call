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

    /// Label shown on the call screen: 連線中 until the audio is up.
    static func label(phase: ActiveCall.Phase, activity: CallActivity) -> String {
        phase == .active ? activity.label : L10n.activityConnecting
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

    var stateLabel: String { CallActivity.label(phase: phase, activity: activity) }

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

// MARK: - Callback sessions (media-protocol.md, "Callback sessions")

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

    /// Descriptor of a callback before the server has answered the POST.
    /// Never used to connect: `connectMedia` waits for `callback(_:)`.
    static var pendingCallback: CallPush {
        CallPush(
            callID: "", attempt: 1, callerName: L10n.callbackCallerName, handle: callbackHandle,
            handleType: .generic, mode: "callback", priority: "normal", ringTimeout: defaultRingTimeout,
            alarmAt: nil, wsURL: URL(string: "wss://pending.invalid/")!, callToken: ""
        )
    }

    /// The push-like descriptor of a callback session, so the media pipeline
    /// is shared with pushed calls.
    static func callback(_ response: APIClient.CallbackResponse) throws -> CallPush {
        guard !response.callID.isEmpty else { throw CallbackError.invalidResponse("call_id") }
        guard let url = URL(string: response.wsURL), let scheme = url.scheme?.lowercased(),
              scheme == "ws" || scheme == "wss", url.host?.isEmpty == false
        else { throw CallbackError.invalidResponse("ws_url") }
        guard !response.callToken.isEmpty else { throw CallbackError.invalidResponse("call_token") }
        var push = pendingCallback
        push.callID = response.callID
        push.wsURL = url
        push.callToken = response.callToken
        return push
    }
}

extension CallManager {
    /// Short zh-TW text for the home screen when a callback cannot start.
    static func callbackErrorMessage(_ error: Error) -> String {
        if let api = error as? APIClient.APIError {
            if api.status == 409 || api.code == "device_busy" { return L10n.callbackBusy }
            return L10n.callbackFailed(api.localizedDescription)
        }
        return L10n.callbackFailed(error.localizedDescription)
    }
}
