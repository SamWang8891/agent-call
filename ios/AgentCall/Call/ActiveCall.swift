import Foundation

/// Runs `block` on the main queue: inline when already there.
func onMain(_ block: @escaping () -> Void) {
    if Thread.isMainThread {
        block()
    } else {
        DispatchQueue.main.async(execute: block)
    }
}

/// Cancelable one-shot timer on the main queue.
final class OneShotTimer {
    private var work: DispatchWorkItem?

    init(after seconds: TimeInterval, _ block: @escaping () -> Void) {
        let work = DispatchWorkItem(block: block)
        self.work = work
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds, execute: work)
    }

    func cancel() {
        work?.cancel()
        work = nil
    }

    deinit { cancel() }
}

/// Per-attempt call state owned by `CallManager` (one CallKit UUID each).
///
/// Incoming (pushed) calls:
///
///     ringing ──answer──▶ answering ──didActivate──▶ active ──▶ ended
///        │                    └─(2 s, no didActivate)──────────▶ ended(error)
///        ├─decline / ring timeout / ring_cancel / hangup ───────▶ ended
///
/// Outgoing callbacks (`outgoing == true`):
///
///     connecting ──didActivate──▶ active ──▶ ended
///        └─ POST /callback or socket fails ─▶ ended(.failed)
final class ActiveCall {
    enum Phase: String {
        case ringing, answering, connecting, active, ended
    }

    /// Asks the server for a callback session (done by the app model) and
    /// hands back the push-like descriptor.
    typealias CallbackFetch = (@escaping (Result<CallPush, Error>) -> Void) -> Void

    let uuid: UUID
    /// For callbacks this starts as `CallPush.pendingCallback` and is
    /// replaced once the server returned the session.
    var push: CallPush
    /// Debug "simulate incoming call": no server, no WebSocket.
    let simulated: Bool
    /// Set for a phone-started call (callback or dial) instead of a push.
    let outgoingKind: OutgoingKind?
    var outgoing: Bool { outgoingKind != nil }
    let createdAt = Date()

    var phase: Phase
    var media: MediaSession?
    var muted = false
    var activity: CallActivity = .connecting
    var connectedAt: Date?

    // Callback bookkeeping.
    var callbackFetch: CallbackFetch?
    var onFailure: ((String) -> Void)?
    var answeredSent = false
    var connectedReported = false

    // Listening window (half duplex).
    var listenSeq: Int?
    var uplinkOpen = false
    var framesThisWindow = 0

    // Timers.
    var ringTimer: OneShotTimer?
    var activationTimer: OneShotTimer?
    var beepFallback: OneShotTimer?
    var listenGuard: OneShotTimer?

    init(uuid: UUID, push: CallPush, simulated: Bool, outgoing: Bool = false, kind: OutgoingKind? = nil) {
        self.uuid = uuid
        self.push = push
        self.simulated = simulated
        outgoingKind = kind ?? (outgoing ? .callback : nil)
        phase = outgoingKind == nil ? .ringing : .connecting
    }

    var shortID: String { String(uuid.uuidString.prefix(8)) }

    /// "callback", "dial hermes" or "call" for log lines.
    var logName: String { outgoingKind?.logName ?? "call" }

    var snapshot: CallSnapshot {
        CallSnapshot(uuid: uuid, callerName: push.callerName, outgoing: outgoing, simulated: simulated,
                     phase: phase, activity: activity, connectedAt: connectedAt, muted: muted,
                     agentName: outgoingKind?.agentName == nil ? nil : push.callerName)
    }

    func cancelTimers() {
        ringTimer?.cancel()
        activationTimer?.cancel()
        beepFallback?.cancel()
        listenGuard?.cancel()
    }
}
