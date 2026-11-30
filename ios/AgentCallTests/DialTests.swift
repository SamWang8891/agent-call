import CallKit
import Intents
import XCTest
@testable import AgentCall

/// Calling an agent: GET /agents, POST /dial, intent routing, media sequence.
final class DialTests: XCTestCase {
    private let creds = DeviceCredentials(serverURL: "https://agentcall.example.com", deviceID: "d_01JD8Y2K3M4N5P6Q7R8S9T0V1W",
                                          deviceSecret: "s3cret", name: "sam-iphone")
    private let hermes = Agent(id: "hermes", name: "Hermes")
    private let athena = Agent(id: "athena-2", name: "Athena")

    override func tearDown() {
        CallManager.shared.endAllCallsForTesting()
    }

    private func stubbedClient(status: Int, json: String) -> APIClient {
        StubURLProtocol.status = status
        StubURLProtocol.body = Data(json.utf8)
        StubURLProtocol.lastRequest = nil
        StubURLProtocol.lastBody = nil
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubURLProtocol.self]
        return APIClient(session: URLSession(configuration: config))
    }

    // MARK: - HTTP

    func testAgentsRequestAndResponse() async throws {
        let api = stubbedClient(status: 200, json: #"{"agents":[{"id":"hermes","name":"Hermes"},{"id":"athena-2","name":"Athena","extra":1}]}"#)
        let agents = try await api.agents(creds)
        XCTAssertEqual(agents, [hermes, athena])
        let request = try XCTUnwrap(StubURLProtocol.lastRequest)
        XCTAssertEqual(request.httpMethod, "GET")
        XCTAssertEqual(request.url?.path, "/v1/devices/d_01JD8Y2K3M4N5P6Q7R8S9T0V1W/agents")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "Bearer s3cret")
    }

    func testDialRequestAndResponse() async throws {
        let api = stubbedClient(status: 201, json: #"{"call_id":"c_DIAL","ws_url":"wss://agentcall.example.com/v1/media/c_DIAL","call_token":"tok","agent":"Hermes"}"#)
        let response = try await api.dial(creds, agent: "hermes")
        XCTAssertEqual(response, APIClient.DialResponse(callID: "c_DIAL", wsURL: "wss://agentcall.example.com/v1/media/c_DIAL", callToken: "tok", agent: "Hermes"))
        let request = try XCTUnwrap(StubURLProtocol.lastRequest)
        XCTAssertEqual(request.httpMethod, "POST")
        XCTAssertEqual(request.url?.path, "/v1/devices/d_01JD8Y2K3M4N5P6Q7R8S9T0V1W/dial")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "Bearer s3cret")
        let body = try XCTUnwrap(StubURLProtocol.lastBody)
        XCTAssertEqual(try JSONSerialization.jsonObject(with: body) as? [String: String], ["agent": "hermes"])
    }

    func testDialErrors() async {
        let cases: [(Int, String, String)] = [
            (404, #"{"error":{"code":"agent_not_found","message":"no such agent"}}"#, "找不到這個 agent"),
            (409, #"{"error":{"code":"device_busy","message":"busy"}}"#, "目前有通話進行中"),
            (401, #"{"error":{"code":"unauthorized","message":"bad"}}"#, "撥號失敗：裝置憑證無效，請重新配對"),
        ]
        for (status, json, expected) in cases {
            let api = stubbedClient(status: status, json: json)
            do {
                _ = try await api.dial(creds, agent: "nobody")
                XCTFail("expected an error for HTTP \(status)")
            } catch {
                XCTAssertEqual(CallManager.outgoingErrorMessage(error, kind: .dial(hermes)), expected, "HTTP \(status)")
            }
        }
        // The callback wording stays as it was.
        XCTAssertEqual(CallManager.outgoingErrorMessage(URLError(.timedOut), kind: .callback).hasPrefix("回撥失敗："), true)
    }

    func testDialDescriptor() throws {
        let push = try CallPush.dial(.init(callID: "c_D", wsURL: "wss://h/v1/media/c_D", callToken: "t", agent: "Hermes Prime"), agent: hermes)
        XCTAssertEqual(push.callID, "c_D")
        XCTAssertEqual(push.attempt, 1)
        XCTAssertEqual(push.callerName, "Hermes Prime", "server display name wins")
        XCTAssertEqual(push.handle, "Hermes Prime")
        XCTAssertEqual(push.mode, "inbound")
        let pending = CallPush.pendingOutgoing(.dial(hermes))
        XCTAssertEqual(pending.callerName, "Hermes")
        XCTAssertEqual(pending.handle, "Hermes", "Recents shows the agent")
        XCTAssertEqual(OutgoingKind.callback.handle, "agentcall")
        XCTAssertThrowsError(try CallPush.dial(.init(callID: "c_D", wsURL: "http://h/x", callToken: "t", agent: "Hermes"), agent: hermes))
    }

    func testThinkingLabelForAgents() {
        XCTAssertEqual(CallActivity.label(phase: .active, activity: .processing, agentName: "Hermes"), "Hermes 思考中…")
        XCTAssertEqual(CallActivity.label(phase: .active, activity: .processing, agentName: nil), "處理中")
        XCTAssertEqual(CallActivity.label(phase: .active, activity: .listening, agentName: "Hermes"), "請說話")
        XCTAssertEqual(CallActivity.label(phase: .connecting, activity: .processing, agentName: "Hermes"), "連線中")
        let call = ActiveCall(uuid: UUID(), push: .pendingOutgoing(.dial(hermes)), simulated: false, kind: .dial(hermes))
        XCTAssertEqual(call.snapshot.agentName, "Hermes")
        XCTAssertEqual(call.snapshot.callerName, "Hermes")
        XCTAssertNil(ActiveCall(uuid: UUID(), push: .pendingCallback, simulated: false, outgoing: true).snapshot.agentName)
    }

    // MARK: - Intent routing (Recents / Siri)

    func testAgentMatching() {
        let agents = [hermes, athena]
        XCTAssertEqual(IntentRouting.matchAgent("hermes", in: agents), hermes, "by id")
        XCTAssertEqual(IntentRouting.matchAgent("Hermes", in: agents), hermes, "by name")
        XCTAssertEqual(IntentRouting.matchAgent("HERMES", in: agents), hermes, "case-insensitive")
        XCTAssertEqual(IntentRouting.matchAgent("  athena \n", in: agents), athena, "whitespace")
        XCTAssertEqual(IntentRouting.matchAgent("ATHENA-2", in: agents), athena)
        XCTAssertNil(IntentRouting.matchAgent("Zeus", in: agents))
        XCTAssertNil(IntentRouting.matchAgent("", in: agents))
        XCTAssertNil(IntentRouting.matchAgent(nil, in: agents))
        XCTAssertNil(IntentRouting.matchAgent("hermes", in: []))
    }

    func testTargets() {
        let agents = [hermes, athena]
        XCTAssertEqual(IntentRouting.target(candidates: ["agentcall"], agents: agents), .callback)
        XCTAssertEqual(IntentRouting.target(candidates: ["Zeus", nil], agents: agents), .callback, "unknown → callback")
        XCTAssertEqual(IntentRouting.target(candidates: [nil, "Hermes"], agents: agents), .agent(hermes))
        XCTAssertEqual(IntentRouting.target(candidates: ["Hermes"], agents: []), .callback, "no list → callback")
    }

    func testIntentFromRecentsAndSiri() {
        let agents = [hermes, athena]
        func intent(_ people: [INPerson]) -> INStartCallIntent {
            INStartCallIntent(callRecordFilter: nil, callRecordToCallBack: nil, audioRoute: .unknown, destinationType: .normal,
                              contacts: people, callCapability: .audioCall)
        }
        // Recents: our CallKit handle comes back as personHandle.
        let recentsDial = INPerson(personHandle: INPersonHandle(value: "Hermes", type: .unknown), nameComponents: nil,
                                   displayName: nil, image: nil, contactIdentifier: nil, customIdentifier: nil)
        XCTAssertEqual(IntentRouting.target(for: intent([recentsDial]), agents: agents), .agent(hermes))
        let recentsCallback = INPerson(personHandle: INPersonHandle(value: "agentcall", type: .unknown), nameComponents: nil,
                                       displayName: "Agent Call 回撥", image: nil, contactIdentifier: nil, customIdentifier: nil)
        XCTAssertEqual(IntentRouting.target(for: intent([recentsCallback]), agents: agents), .callback)
        // Siri after our resolution: customIdentifier = agent id.
        XCTAssertEqual(IntentRouting.target(for: intent([IntentRouting.person(for: athena)]), agents: agents), .agent(athena))
        // Siri spoken name only.
        let spoken = INPerson(personHandle: INPersonHandle(value: nil, type: .unknown), nameComponents: nil, displayName: "hermes", image: nil, contactIdentifier: nil, customIdentifier: nil)
        XCTAssertEqual(IntentRouting.target(for: intent([spoken]), agents: agents), .agent(hermes))
        XCTAssertEqual(IntentRouting.target(for: intent([]), agents: agents), .callback)
        XCTAssertEqual(IntentRouting.target(for: nil, agents: agents), .callback)
    }

    func testSiriHandlerResolvesAgainstTheCache() {
        let saved = AgentCache.load()
        defer { AgentCache.save(saved) }
        AgentCache.save([hermes, athena])
        XCTAssertEqual(AgentCache.load(), [hermes, athena])

        let handler = StartCallIntentHandler()
        let known = INPerson(personHandle: INPersonHandle(value: nil, type: .unknown), nameComponents: nil, displayName: "Hermes", image: nil, contactIdentifier: nil, customIdentifier: nil)
        let unknown = INPerson(personHandle: INPersonHandle(value: nil, type: .unknown), nameComponents: nil, displayName: "Zeus", image: nil, contactIdentifier: nil, customIdentifier: nil)
        let intent = INStartCallIntent(callRecordFilter: nil, callRecordToCallBack: nil, audioRoute: .unknown, destinationType: .normal,
                                       contacts: [known, unknown], callCapability: .audioCall)
        XCTAssertEqual(StartCallIntentHandler.agents(for: [known, unknown], in: AgentCache.load()), [hermes, nil])
        let resolved = expectation(description: "contacts resolved")
        handler.resolveContacts(for: intent) { results in
            XCTAssertEqual(results.count, 2)
            resolved.fulfill()
        }
        let handled = expectation(description: "handled")
        handler.handle(intent: intent) { response in
            XCTAssertEqual(response.code, .continueInApp)
            handled.fulfill()
        }
        wait(for: [resolved, handled], timeout: 2)
    }

    // MARK: - Outgoing dial against the local WebSocket server

    func testDialSendsHelloActiveFirst() throws {
        let idleBy = Date().addingTimeInterval(5)
        while CallManager.shared.hasCall && Date() < idleBy { RunLoop.main.run(until: Date().addingTimeInterval(0.1)) }

        let server = try MediaSessionIntegrationTests.LocalServer()
        defer { server.stop() }
        let ready = expectation(description: "listener ready")
        var port: UInt16 = 0
        server.start { p in
            port = p
            ready.fulfill()
        }
        wait(for: [ready], timeout: 5)

        var objects: [[String: Any]] = []
        let gotHello = expectation(description: "hello")
        server.onText = { text in
            let object = (try? JSONSerialization.jsonObject(with: Data(text.utf8))) as? [String: Any] ?? [:]
            objects.append(object)
            if object["type"] as? String == "hello" { gotHello.fulfill() }
        }

        let response = APIClient.DialResponse(callID: "c_DIAL", wsURL: "ws://127.0.0.1:\(port)/v1/media/c_DIAL", callToken: "tok", agent: "Hermes")
        var failure: String?
        let fetched = expectation(description: "start action performed, session fetched")
        CallManager.shared.startOutgoing(.dial(hermes), fetch: { done in
            fetched.fulfill()
            done(Result { try CallPush.dial(response, agent: self.hermes) })
        }, onFailure: { failure = $0 })

        if XCTWaiter().wait(for: [fetched], timeout: 5) != .completed {
            throw XCTSkip("CallKit did not perform the outgoing start action here: \(failure ?? "no error")")
        }
        XCTAssertEqual(CallManager.shared.current?.callerName, "Hermes", "call screen title")
        XCTAssertEqual(CallManager.shared.current?.agentName, "Hermes")
        wait(for: [gotHello], timeout: 5)
        XCTAssertEqual(objects.first?["type"] as? String, "hello")
        XCTAssertEqual(objects.first?["state"] as? String, "active")
        XCTAssertEqual(objects.first?["attempt"] as? Int, 1)
        XCTAssertEqual(objects.first?["call_id"] as? String, "c_DIAL")

        if let uuid = CallManager.shared.current?.uuid { CallManager.shared.requestEnd(uuid) }
        let endBy = Date().addingTimeInterval(5)
        while CallManager.shared.hasCall && Date() < endBy { RunLoop.main.run(until: Date().addingTimeInterval(0.1)) }
        XCTAssertFalse(CallManager.shared.hasCall)
        XCTAssertEqual(objects.filter { $0["type"] as? String == "hello" }.count, 1)
    }
}
