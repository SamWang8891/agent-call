import Foundation

// JSON control messages of the media WebSocket (api/media-protocol.md).
// Text frames carry these; binary frames carry raw PCM and never pass here.

enum HelloState: String {
    case ringing, active
}

enum EndedReason: String {
    case userHangup = "user_hangup"
    case ringTimeout = "ring_timeout"
    /// CallKit refused to show the call (Focus / Do Not Disturb / blocked caller).
    case blocked
    case error
}

/// App → server.
enum OutgoingMessage: Equatable {
    case hello(callID: String, attempt: Int, appVersion: String, state: HelloState)
    case answered
    case declined
    case ended(reason: EndedReason, detail: String?)
    case playbackDone(seq: Int)
    case dtmf(digits: String)
    case muted(on: Bool)
    case ping
    case pong
    case log(level: LogLevel, msg: String)

    var type: String {
        switch self {
        case .hello: return "hello"
        case .answered: return "answered"
        case .declined: return "declined"
        case .ended: return "ended"
        case .playbackDone: return "playback_done"
        case .dtmf: return "dtmf"
        case .muted: return "muted"
        case .ping: return "ping"
        case .pong: return "pong"
        case .log: return "log"
        }
    }

    var jsonObject: [String: Any] {
        var o: [String: Any] = ["type": type]
        switch self {
        case let .hello(callID, attempt, appVersion, state):
            o["call_id"] = callID
            o["attempt"] = attempt
            o["app_version"] = appVersion
            o["state"] = state.rawValue
        case .answered, .declined, .ping, .pong:
            break
        case let .ended(reason, detail):
            o["reason"] = reason.rawValue
            if let detail { o["detail"] = detail }
        case let .playbackDone(seq):
            o["seq"] = seq
        case let .dtmf(digits):
            o["digits"] = digits
        case let .muted(on):
            o["on"] = on
        case let .log(level, msg):
            o["level"] = level.rawValue
            o["msg"] = msg
        }
        return o
    }

    /// One JSON text frame (keys sorted, so output is stable).
    var jsonString: String {
        let data = (try? JSONSerialization.data(withJSONObject: jsonObject, options: [.sortedKeys, .withoutEscapingSlashes])) ?? Data("{}".utf8)
        return String(decoding: data, as: UTF8.self)
    }
}

enum ListenCue: String {
    case beep, none
}

/// Server → app.
enum IncomingMessage: Equatable {
    case ringCancel(reason: String?)
    case playStart(seq: Int, sampleRate: Int)
    case playEnd(seq: Int)
    case listen(seq: Int, cue: ListenCue, maxSeconds: Int?)
    case stopListening(seq: Int)
    case earcon(name: String, loop: Bool)
    case earconStop
    case hangup(reason: String?)
    case ping
    case pong
    /// A `type` this app does not know: ignore it (forward compatible).
    case unknown(type: String)
}

enum MediaDecodeError: Error, Equatable {
    case notJSON
    case missingType
    case missingField(String)
    case wrongType(String)
}

extension IncomingMessage {
    static let defaultSampleRate = 24_000

    static func decode(_ text: String) -> Result<IncomingMessage, MediaDecodeError> {
        guard let data = text.data(using: .utf8),
              let any = try? JSONSerialization.jsonObject(with: data),
              let o = any as? [String: Any]
        else { return .failure(.notJSON) }
        guard case .value(let type) = PushPayloadParser.string(o["type"]) else { return .failure(.missingType) }

        func seq() -> Result<Int, MediaDecodeError> {
            switch PushPayloadParser.int(o["seq"]) {
            case .missing: return .failure(.missingField("seq"))
            case .wrongType: return .failure(.wrongType("seq"))
            case .value(let s): return .success(s)
            }
        }
        func optionalString(_ key: String) -> String? {
            if case .value(let s) = PushPayloadParser.string(o[key]) { return s }
            return nil
        }

        switch type {
        case "ring_cancel":
            return .success(.ringCancel(reason: optionalString("reason")))
        case "play_start":
            var rate = defaultSampleRate
            switch PushPayloadParser.int(o["sample_rate"]) {
            case .missing: break
            case .wrongType: return .failure(.wrongType("sample_rate"))
            case .value(let r): rate = r
            }
            return seq().map { .playStart(seq: $0, sampleRate: rate) }
        case "play_end":
            return seq().map { .playEnd(seq: $0) }
        case "listen":
            // Unknown cue values fall back to the beep (the safe, audible choice).
            let cue = optionalString("cue").flatMap(ListenCue.init(rawValue:)) ?? .beep
            var maxSeconds: Int?
            if case .value(let m) = PushPayloadParser.int(o["max_seconds"]) { maxSeconds = m }
            return seq().map { .listen(seq: $0, cue: cue, maxSeconds: maxSeconds) }
        case "stop_listening":
            return seq().map { .stopListening(seq: $0) }
        case "earcon":
            guard let name = optionalString("name") else { return .failure(.missingField("name")) }
            let loop = (o["loop"] as? NSNumber).map { CFGetTypeID($0) == CFBooleanGetTypeID() && $0.boolValue } ?? false
            return .success(.earcon(name: name, loop: loop))
        case "earcon_stop":
            return .success(.earconStop)
        case "hangup":
            return .success(.hangup(reason: optionalString("reason")))
        case "ping":
            return .success(.ping)
        case "pong":
            return .success(.pong)
        default:
            return .success(.unknown(type: type))
        }
    }
}
