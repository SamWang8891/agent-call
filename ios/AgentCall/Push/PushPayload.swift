import CallKit
import Foundation

// Pure parsing of the VoIP push payload (api/push-payload.md) and the pure
// decision of what to do with it. No CallKit or PushKit calls happen here, so
// every case, including broken payloads, is unit-testable.

/// `handle_type` from the payload.
enum HandleType: String, Equatable {
    case generic, phone, email

    var cxType: CXHandle.HandleType {
        switch self {
        case .generic: return .generic
        case .phone: return .phoneNumber
        case .email: return .emailAddress
        }
    }
}

/// A valid `type: "call"` payload.
struct CallPush: Equatable {
    static let defaultRingTimeout = 45
    /// iOS stops ringing near 60 s; anything outside this range is clamped.
    static let ringTimeoutRange = 5...60
    /// push-payload.md caps `preview` at 120 characters; longer text is cut.
    static let previewMaxLength = 120

    var callID: String
    var attempt: Int
    var callerName: String
    var handle: String
    var handleType: HandleType
    var mode: String
    var priority: String
    /// Seconds, already clamped to `ringTimeoutRange`.
    var ringTimeout: Int
    var alarmAt: Date?
    var wsURL: URL
    var callToken: String
    /// Start of the spoken text (≤ 120 characters); nil for audio messages.
    /// Shown in the missed-call notification.
    var preview: String? = nil
    /// Problems with optional fields that were replaced by defaults.
    var warnings: [String] = []

    var isUrgent: Bool { priority == "urgent" }
}

enum PushMessage: Equatable {
    case call(CallPush)
    case cancel(callID: String)
}

enum PushParseError: Error, Equatable, CustomStringConvertible {
    case notJSON
    case missingAgentCall
    case agentcallNotObject
    case unsupportedVersion(String)
    case unknownType(String)
    case missingField(String)
    case wrongType(String)
    case invalidValue(String)

    var description: String {
        switch self {
        case .notJSON: return "payload is not a JSON object"
        case .missingAgentCall: return "no \"agentcall\" key"
        case .agentcallNotObject: return "\"agentcall\" is not an object"
        case .unsupportedVersion(let v): return "unsupported v=\(v)"
        case .unknownType(let t): return "unknown type \"\(t)\""
        case .missingField(let f): return "missing field \(f)"
        case .wrongType(let f): return "wrong type for \(f)"
        case .invalidValue(let f): return "invalid value for \(f)"
        }
    }
}

enum PushPayloadParser {
    /// Parses PushKit's `dictionaryPayload`.
    static func parse(_ payload: [AnyHashable: Any]) -> Result<PushMessage, PushParseError> {
        guard let raw = payload["agentcall"], !(raw is NSNull) else { return .failure(.missingAgentCall) }
        let object: [String: Any]
        if let dict = raw as? [String: Any] {
            object = dict
        } else if let text = raw as? String {
            // Tolerate the Android/FCM style where `agentcall` is a JSON string.
            guard let data = text.data(using: .utf8),
                  let dict = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
            else { return .failure(.agentcallNotObject) }
            object = dict
        } else {
            return .failure(.agentcallNotObject)
        }
        return parseAgentCall(object)
    }

    /// Parses a raw JSON document (used by tests and the debug simulator).
    static func parse(jsonData: Data) -> Result<PushMessage, PushParseError> {
        guard let any = try? JSONSerialization.jsonObject(with: jsonData),
              let dict = any as? [String: Any]
        else { return .failure(.notJSON) }
        return parse(dict)
    }

    static func parseAgentCall(_ r: [String: Any]) -> Result<PushMessage, PushParseError> {
        switch int(r["v"]) {
        case .missing: return .failure(.missingField("v"))
        case .wrongType: return .failure(.wrongType("v"))
        case .value(let v) where v != 1: return .failure(.unsupportedVersion(String(v)))
        case .value: break
        }

        let type: String
        switch string(r["type"]) {
        case .missing: return .failure(.missingField("type"))
        case .wrongType: return .failure(.wrongType("type"))
        case .value(let t): type = t
        }

        let callID: String
        switch string(r["call_id"]) {
        case .missing: return .failure(.missingField("call_id"))
        case .wrongType: return .failure(.wrongType("call_id"))
        case .value(let id) where id.isEmpty: return .failure(.invalidValue("call_id"))
        case .value(let id): callID = id
        }

        switch type {
        case "cancel":
            return .success(.cancel(callID: callID))
        case "call":
            return parseCall(r, callID: callID).map(PushMessage.call)
        default:
            return .failure(.unknownType(type))
        }
    }

    private static func parseCall(_ r: [String: Any], callID: String) -> Result<CallPush, PushParseError> {
        var warnings: [String] = []

        let attempt: Int
        switch int(r["attempt"]) {
        case .missing: return .failure(.missingField("attempt"))
        case .wrongType: return .failure(.wrongType("attempt"))
        case .value(let a) where a < 1: return .failure(.invalidValue("attempt"))
        case .value(let a): attempt = a
        }

        let wsURL: URL
        switch string(r["ws_url"]) {
        case .missing: return .failure(.missingField("ws_url"))
        case .wrongType: return .failure(.wrongType("ws_url"))
        case .value(let s):
            guard let url = URL(string: s), let scheme = url.scheme?.lowercased(),
                  scheme == "ws" || scheme == "wss", url.host?.isEmpty == false
            else { return .failure(.invalidValue("ws_url")) }
            wsURL = url
        }

        let token: String
        switch string(r["call_token"]) {
        case .missing: return .failure(.missingField("call_token"))
        case .wrongType: return .failure(.wrongType("call_token"))
        case .value(let t) where t.isEmpty: return .failure(.invalidValue("call_token"))
        case .value(let t): token = t
        }

        // Optional fields: a wrong type falls back to the default with a
        // warning, so a server bug in a cosmetic field still rings the phone.
        func optionalString(_ key: String, default value: String) -> String {
            switch string(r[key]) {
            case .missing: return value
            case .wrongType:
                warnings.append("\(key): wrong type, using \"\(value)\"")
                return value
            case .value(let s): return s.isEmpty ? value : s
            }
        }

        let callerName = optionalString("caller_name", default: L10n.defaultCallerName)
        let handle = optionalString("handle", default: "agentcall")
        let mode = optionalString("mode", default: "announce")
        let priority = optionalString("priority", default: "normal")

        let handleTypeRaw = optionalString("handle_type", default: HandleType.generic.rawValue)
        let handleType: HandleType
        if let ht = HandleType(rawValue: handleTypeRaw) {
            handleType = ht
        } else {
            warnings.append("handle_type: unknown \"\(handleTypeRaw)\", using generic")
            handleType = .generic
        }

        var ringTimeout = CallPush.defaultRingTimeout
        switch int(r["ring_timeout_s"]) {
        case .missing: break
        case .wrongType: warnings.append("ring_timeout_s: wrong type, using \(ringTimeout)")
        case .value(let s):
            let range = CallPush.ringTimeoutRange
            ringTimeout = min(max(s, range.lowerBound), range.upperBound)
            if ringTimeout != s { warnings.append("ring_timeout_s: \(s) clamped to \(ringTimeout)") }
        }

        var alarmAt: Date?
        switch int(r["alarm_at"]) {
        case .missing: break
        case .wrongType: warnings.append("alarm_at: wrong type, ignored")
        case .value(let s): alarmAt = Date(timeIntervalSince1970: TimeInterval(s))
        }

        var preview: String?
        switch string(r["preview"]) {
        case .missing: break
        case .wrongType: warnings.append("preview: wrong type, ignored")
        case .value(let s):
            let trimmed = s.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.count > CallPush.previewMaxLength {
                preview = String(trimmed.prefix(CallPush.previewMaxLength)) + "…"
            } else if !trimmed.isEmpty {
                preview = trimmed
            }
        }

        return .success(CallPush(
            callID: callID, attempt: attempt, callerName: callerName, handle: handle,
            handleType: handleType, mode: mode, priority: priority, ringTimeout: ringTimeout,
            alarmAt: alarmAt, wsURL: wsURL, callToken: token, preview: preview, warnings: warnings
        ))
    }

    // MARK: - Strict field readers

    enum Field<T> {
        case missing, wrongType, value(T)
    }

    /// Integers only: rejects booleans, strings and non-integral numbers.
    static func int(_ any: Any?) -> Field<Int> {
        guard let any, !(any is NSNull) else { return .missing }
        guard let number = any as? NSNumber else { return .wrongType }
        if CFGetTypeID(number) == CFBooleanGetTypeID() { return .wrongType }
        let d = number.doubleValue
        guard d.isFinite, d.rounded() == d, let i = Int(exactly: d) else { return .wrongType }
        return .value(i)
    }

    static func string(_ any: Any?) -> Field<String> {
        guard let any, !(any is NSNull) else { return .missing }
        guard let s = any as? String else { return .wrongType }
        return .value(s)
    }
}

/// A call CallKit currently knows about, as seen by the planner.
struct TrackedCall: Equatable {
    var uuid: UUID
    var callID: String
    var attempt: Int
}

/// Why a placeholder call is reported and ended at once.
enum PlaceholderReason: Equatable {
    case invalidPayload(PushParseError)
    case cancelWithoutCall(callID: String)

    /// push-payload.md: `.failed` for a broken payload, `.remoteEnded` for a stale cancel.
    var endReason: CXCallEndedReason {
        switch self {
        case .invalidPayload: return .failed
        case .cancelWithoutCall: return .remoteEnded
        }
    }
}

/// What the push handler must do. Every branch satisfies the PushKit rule:
/// a new incoming call is reported before the completion handler runs, except
/// when a cancel targets a call that is already live in CallKit (then no new
/// report is required because the app already has an active call).
enum PushPlan: Equatable {
    /// Report a real call. `endFirst` are older attempts of the same call_id
    /// that are still tracked (superseded); end them as `.remoteEnded`.
    case reportCall(CallPush, endFirst: [UUID])
    /// `cancel` for a call that is live: end it with `.remoteEnded`.
    case endExisting([UUID])
    /// Report an "unknown caller" call and end it immediately.
    case reportPlaceholderAndEnd(PlaceholderReason)
}

enum PushPlanner {
    static func plan(for payload: [AnyHashable: Any], tracked: [TrackedCall]) -> PushPlan {
        plan(for: PushPayloadParser.parse(payload), tracked: tracked)
    }

    static func plan(for parsed: Result<PushMessage, PushParseError>, tracked: [TrackedCall]) -> PushPlan {
        switch parsed {
        case .failure(let error):
            return .reportPlaceholderAndEnd(.invalidPayload(error))
        case .success(.cancel(let callID)):
            let matches = tracked.filter { $0.callID == callID }.map(\.uuid)
            return matches.isEmpty ? .reportPlaceholderAndEnd(.cancelWithoutCall(callID: callID)) : .endExisting(matches)
        case .success(.call(let push)):
            let older = tracked.filter { $0.callID == push.callID }.map(\.uuid)
            return .reportCall(push, endFirst: older)
        }
    }
}
