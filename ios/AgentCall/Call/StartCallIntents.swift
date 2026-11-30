import Foundation
import Intents

/// Where a start-call request (iPhone Recents tap, Siri) goes.
enum StartCallTarget: Equatable {
    /// Call back the missed calls (handle "agentcall", or nothing matched).
    case callback
    /// Call this agent.
    case agent(Agent)
}

/// Pure matching of INStartCallIntent contacts against the agent list.
enum IntentRouting {
    /// Agent whose id or display name equals `text` (case-insensitive,
    /// surrounding whitespace ignored).
    static func matchAgent(_ text: String?, in agents: [Agent]) -> Agent? {
        guard let needle = text?.trimmingCharacters(in: .whitespacesAndNewlines), !needle.isEmpty else { return nil }
        return agents.first {
            $0.id.caseInsensitiveCompare(needle) == .orderedSame || $0.name.caseInsensitiveCompare(needle) == .orderedSame
        }
    }

    /// First candidate string that names an agent wins; otherwise callback.
    static func target(candidates: [String?], agents: [Agent]) -> StartCallTarget {
        for candidate in candidates {
            if let agent = matchAgent(candidate, in: agents) { return .agent(agent) }
        }
        return .callback
    }

    /// Strings that may name the agent: our custom id (set when Siri resolved
    /// the contact), the CallKit handle (Recents), the display name (Siri).
    static func candidates(of person: INPerson) -> [String?] {
        var names: [String?] = [person.customIdentifier, person.personHandle?.value, person.displayName]
        if let components = person.nameComponents {
            names.append(PersonNameComponentsFormatter().string(from: components))
        }
        return names
    }

    static func target(for intent: INStartCallIntent?, agents: [Agent]) -> StartCallTarget {
        for person in intent?.contacts ?? [] {
            if case .agent(let agent) = target(candidates: candidates(of: person), agents: agents) {
                return .agent(agent)
            }
        }
        return .callback
    }

    /// The resolved contact Siri hands back to the app.
    static func person(for agent: Agent) -> INPerson {
        INPerson(personHandle: INPersonHandle(value: agent.name, type: .unknown), nameComponents: nil,
                 displayName: agent.name, image: nil, contactIdentifier: nil, customIdentifier: agent.id)
    }
}

/// Last agent list from the server; readable from any thread (Siri handler).
enum AgentCache {
    private static let key = "agents"

    static func load(_ defaults: UserDefaults = .standard) -> [Agent] {
        guard let data = defaults.data(forKey: key) else { return [] }
        return (try? JSONDecoder().decode([Agent].self, from: data)) ?? []
    }

    static func save(_ agents: [Agent], _ defaults: UserDefaults = .standard) {
        defaults.set(try? JSONEncoder().encode(agents), forKey: key)
    }
}

/// In-app SiriKit handling (no Intents extension): 「嘿 Siri，用 Agent Call
/// 打給 Hermes」. Contacts resolve against the cached agent list; `handle`
/// continues in the app, which receives the intent as an NSUserActivity and
/// dials (AppModel.handleStartCallActivity).
final class StartCallIntentHandler: NSObject, INStartCallIntentHandling {
    func resolveContacts(for intent: INStartCallIntent, with completion: @escaping ([INStartCallContactResolutionResult]) -> Void) {
        let contacts = intent.contacts ?? []
        // No name: the app calls back the missed calls.
        guard !contacts.isEmpty else {
            completion([])
            return
        }
        completion(Self.agents(for: contacts, in: AgentCache.load()).map { agent in
            agent.map { .success(with: IntentRouting.person(for: $0)) } ?? .unsupported()
        })
    }

    /// The agent each contact names, nil where none matches (→ unsupported).
    static func agents(for contacts: [INPerson], in agents: [Agent]) -> [Agent?] {
        contacts.map { person in
            if case .agent(let agent) = IntentRouting.target(candidates: IntentRouting.candidates(of: person), agents: agents) {
                return agent
            }
            return nil
        }
    }

    func resolveCallCapability(for intent: INStartCallIntent, with completion: @escaping (INStartCallCallCapabilityResolutionResult) -> Void) {
        completion(.success(with: .audioCall))
    }

    func handle(intent: INStartCallIntent, completion: @escaping (INStartCallIntentResponse) -> Void) {
        Log.info(.app, "Siri INStartCallIntent → continue in app")
        completion(INStartCallIntentResponse(code: .continueInApp, userActivity: nil))
    }
}
