import Foundation

/// An agent the user can call (`GET /v1/devices/{id}/agents`).
struct Agent: Codable, Equatable, Hashable, Identifiable {
    /// Stable id, sent to `/dial`.
    var id: String
    /// Display name; also what Siri and iPhone Recents call it.
    var name: String
}

/// Device-side REST calls (api/openapi.yaml, tag `devices`).
struct APIClient {
    var session: URLSession = .shared

    struct APIError: LocalizedError {
        let status: Int
        let code: String?
        let message: String?

        var errorDescription: String? { L10n.apiError(code: code, serverMessage: message, status: status) }
    }

    // MARK: - Bodies

    struct PairRequest: Encodable {
        var code: String
        var name: String
        var platform = "ios"
        var voipToken: String
        var apnsEnv: String
        var appVersion: String

        enum CodingKeys: String, CodingKey {
            case code, name, platform
            case voipToken = "voip_token"
            case apnsEnv = "apns_env"
            case appVersion = "app_version"
        }
    }

    struct PairResponse: Decodable {
        var deviceID: String
        var deviceSecret: String
        var name: String

        enum CodingKeys: String, CodingKey {
            case deviceID = "device_id"
            case deviceSecret = "device_secret"
            case name
        }
    }

    struct TokenUpdate: Encodable {
        var voipToken: String
        var apnsEnv: String
        var appVersion: String

        enum CodingKeys: String, CodingKey {
            case voipToken = "voip_token"
            case apnsEnv = "apns_env"
            case appVersion = "app_version"
        }
    }

    struct TestCallRequest: Encodable {
        var delayS: Int

        enum CodingKeys: String, CodingKey {
            case delayS = "delay_s"
        }
    }

    struct TestCallResponse: Decodable {
        var callID: String
        var ringAt: String

        enum CodingKeys: String, CodingKey {
            case callID = "call_id"
            case ringAt = "ring_at"
        }
    }

    /// `POST /v1/devices/{id}/callback` → where to connect for the callback session.
    struct CallbackResponse: Decodable, Equatable {
        var callID: String
        var wsURL: String
        var callToken: String
        /// How many missed calls will be played (0 = none).
        var missed: Int

        enum CodingKeys: String, CodingKey {
            case callID = "call_id"
            case wsURL = "ws_url"
            case callToken = "call_token"
            case missed
        }
    }

    struct AgentsResponse: Decodable {
        var agents: [Agent]
    }

    struct DialRequest: Encodable, Equatable {
        /// Agent id (the display name is accepted too).
        var agent: String
    }

    /// `POST /v1/devices/{id}/dial` → where to connect for the agent session.
    struct DialResponse: Decodable, Equatable {
        var callID: String
        var wsURL: String
        var callToken: String
        /// Display name of the agent.
        var agent: String

        enum CodingKeys: String, CodingKey {
            case callID = "call_id"
            case wsURL = "ws_url"
            case callToken = "call_token"
            case agent
        }
    }

    struct DeviceInfo: Decodable, Equatable {
        var id: String
        var name: String
        var platform: String?
        var apnsEnv: String?
        var tokenPrefix: String?
        var appVersion: String?
        var createdAt: String?
        var lastSeenAt: String?
        var busy: Bool?

        enum CodingKeys: String, CodingKey {
            case id, name, platform, busy
            case apnsEnv = "apns_env"
            case tokenPrefix = "token_prefix"
            case appVersion = "app_version"
            case createdAt = "created_at"
            case lastSeenAt = "last_seen_at"
        }
    }

    private struct ErrorEnvelope: Decodable {
        struct Body: Decodable {
            var code: String
            var message: String
        }
        var error: Body
    }

    // MARK: - Calls

    /// POST /v1/devices/pair (no auth).
    func pair(server: URL, request: PairRequest) async throws -> PairResponse {
        try await send("POST", server: server, path: "v1/devices/pair", secret: nil, body: request)
    }

    /// PUT /v1/devices/{id}/token (device secret).
    func updateToken(_ creds: DeviceCredentials, update: TokenUpdate) async throws {
        let _: Empty = try await send("PUT", server: try server(creds), path: "v1/devices/\(creds.deviceID)/token", secret: creds.deviceSecret, body: update)
    }

    /// POST /v1/devices/{id}/test-call (device secret).
    func testCall(_ creds: DeviceCredentials, delaySeconds: Int = 5) async throws -> TestCallResponse {
        try await send("POST", server: try server(creds), path: "v1/devices/\(creds.deviceID)/test-call", secret: creds.deviceSecret, body: TestCallRequest(delayS: delaySeconds))
    }

    /// GET /v1/devices/{id} (device secret).
    func device(_ creds: DeviceCredentials) async throws -> DeviceInfo {
        try await send("GET", server: try server(creds), path: "v1/devices/\(creds.deviceID)", secret: creds.deviceSecret, body: Optional<Empty>.none)
    }

    /// POST /v1/devices/{id}/callback (device secret, no body).
    /// media-protocol.md, "Callback sessions".
    func callback(_ creds: DeviceCredentials) async throws -> CallbackResponse {
        try await send("POST", server: try server(creds), path: "v1/devices/\(creds.deviceID)/callback", secret: creds.deviceSecret, body: Optional<Empty>.none)
    }

    /// GET /v1/devices/{id}/agents (device secret).
    func agents(_ creds: DeviceCredentials) async throws -> [Agent] {
        let response: AgentsResponse = try await send("GET", server: try server(creds), path: "v1/devices/\(creds.deviceID)/agents", secret: creds.deviceSecret, body: Optional<Empty>.none)
        return response.agents
    }

    /// POST /v1/devices/{id}/dial {agent} (device secret).
    /// media-protocol.md, "Phone-started sessions (callback, dial)".
    func dial(_ creds: DeviceCredentials, agent: String) async throws -> DialResponse {
        try await send("POST", server: try server(creds), path: "v1/devices/\(creds.deviceID)/dial", secret: creds.deviceSecret, body: DialRequest(agent: agent))
    }

    // MARK: - Plumbing

    private struct Empty: Codable {}

    private func server(_ creds: DeviceCredentials) throws -> URL {
        guard let url = creds.server else { throw APIError(status: 0, code: nil, message: L10n.invalidServerURL) }
        return url
    }

    private func send<Body: Encodable, Response: Decodable>(
        _ method: String, server: URL, path: String, secret: String?, body: Body?
    ) async throws -> Response {
        let url = server.appendingPathComponent(path)
        var request = URLRequest(url: url, timeoutInterval: 15)
        request.httpMethod = method
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let secret { request.setValue("Bearer \(secret)", forHTTPHeaderField: "Authorization") }
        if let body {
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = try JSONEncoder().encode(body)
        }
        Log.info(.net, "\(method) \(url.path)")

        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: request)
        } catch {
            Log.error(.net, "\(method) \(url.path) failed: \(error.localizedDescription)")
            throw APIError(status: 0, code: nil, message: "\(L10n.errorNetwork)：\(error.localizedDescription)")
        }
        let status = (response as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(status) else {
            let envelope = try? JSONDecoder().decode(ErrorEnvelope.self, from: data)
            Log.error(.net, "\(method) \(url.path) → HTTP \(status) \(envelope?.error.code ?? "") \(envelope?.error.message ?? "")")
            throw APIError(status: status, code: envelope?.error.code, message: envelope?.error.message)
        }
        Log.info(.net, "\(method) \(url.path) → HTTP \(status)")
        if Response.self == Empty.self {
            return Empty() as! Response
        }
        do {
            return try JSONDecoder().decode(Response.self, from: data)
        } catch {
            Log.error(.net, "decode \(Response.self) failed: \(error)")
            throw APIError(status: status, code: nil, message: L10n.errorBadResponse)
        }
    }
}
