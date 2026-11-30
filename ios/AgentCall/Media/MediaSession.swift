import Foundation

protocol MediaSessionDelegate: AnyObject {
    func mediaSession(_ session: MediaSession, didReceive message: IncomingMessage)
    func mediaSession(_ session: MediaSession, didReceiveAudio data: Data)
    /// The socket is gone for good (rejected, or reconnects used up).
    func mediaSession(_ session: MediaSession, didFail reason: String)
    /// The WebSocket upgrade succeeded (after every (re)connect).
    func mediaSessionDidOpen(_ session: MediaSession)
}

extension MediaSessionDelegate {
    func mediaSessionDidOpen(_ session: MediaSession) {}
}

/// One media WebSocket per call (api/media-protocol.md) on
/// URLSessionWebSocketTask. Main-thread API; all callbacks arrive on main.
///
/// - Sends `hello` first on every (re)connect, with the state from `helloProvider`.
/// - Pings every 10 s; 30 s without any frame = dead.
/// - Reconnects up to 3 times in a row (1 s, 2 s, 4 s). The counter resets
///   once a new connection has delivered a frame.
/// - HTTP 401/404/409 on the upgrade is terminal (no retry).
final class MediaSession: NSObject {
    static let heartbeatInterval: TimeInterval = 10
    static let deadAfter: TimeInterval = 30
    static let backoff: [TimeInterval] = [1, 2, 4]
    static let terminalHTTPStatuses: Set<Int> = [401, 404, 409]

    /// Delay before reconnect number `failures` (1-based), nil = give up.
    static func reconnectDelay(afterFailures failures: Int) -> TimeInterval? {
        guard failures >= 1, failures <= backoff.count else { return nil }
        return backoff[failures - 1]
    }

    /// `ws_url` + `?token=` (or `&token=` if it already has a query).
    static func connectURL(wsURL: URL, token: String) -> URL? {
        guard var comps = URLComponents(url: wsURL, resolvingAgainstBaseURL: false) else { return nil }
        var items = comps.queryItems ?? []
        items.removeAll { $0.name == "token" }
        items.append(URLQueryItem(name: "token", value: token))
        comps.queryItems = items
        // URLQueryItem leaves "+" and "/" alone; encode them so a base64 token survives.
        comps.percentEncodedQuery = comps.percentEncodedQuery?
            .replacingOccurrences(of: "+", with: "%2B")
        return comps.url
    }

    weak var delegate: MediaSessionDelegate?

    private let url: URL
    private let logURL: String
    private let helloProvider: () -> OutgoingMessage
    private var session: URLSession?
    private var task: URLSessionWebSocketTask?
    private var connectionID = 0
    private var failures = 0
    private var gotFrame = false
    private var lastFrameAt = Date()
    private var heartbeat: Timer?
    private var reconnectWork: DispatchWorkItem?
    private var outbox: [OutgoingMessage] = []
    private(set) var isClosed = false
    private(set) var audioFramesSent = 0

    init(url: URL, helloProvider: @escaping () -> OutgoingMessage) {
        self.url = url
        self.helloProvider = helloProvider
        var comps = URLComponents(url: url, resolvingAgainstBaseURL: false)
        comps?.query = nil
        logURL = comps?.string ?? "?"
        super.init()
    }

    func connect() {
        guard !isClosed, task == nil else { return }
        if session == nil {
            let config = URLSessionConfiguration.default
            config.timeoutIntervalForRequest = 15
            config.waitsForConnectivity = false
            session = URLSession(configuration: config, delegate: self, delegateQueue: .main)
        }
        openConnection()
    }

    func send(_ message: OutgoingMessage) {
        guard !isClosed else {
            Log.warn(.ws, "drop \(message.type): socket closed")
            return
        }
        guard let task else {
            outbox.append(message)
            Log.info(.ws, "queue \(message.type) until reconnect")
            return
        }
        transmit(message, on: task)
    }

    func sendAudio(_ frame: Data) {
        guard !isClosed, let task else { return }
        audioFramesSent += 1
        task.send(.data(frame)) { error in
            if let error { Log.warn(.ws, "audio send failed: \(error.localizedDescription)") }
        }
    }

    /// For a call CallKit refused to show: connect, send `hello{state:"ringing"}`,
    /// then `ended{reason:"blocked", detail}` and close (media-protocol.md,
    /// "Blocked by Focus"). No reconnects. Returns nil if the URL is unusable.
    @discardableResult
    static func notifyBlocked(push: CallPush, detail: String, appVersion: String) -> MediaSession? {
        guard let url = connectURL(wsURL: push.wsURL, token: push.callToken) else {
            Log.error(.ws, "cannot build media URL from ws_url; blocked call not reported")
            return nil
        }
        Log.info(.ws, "telling the server the call was blocked (\(detail))")
        let session = MediaSession(url: url) {
            .hello(callID: push.callID, attempt: push.attempt, appVersion: appVersion, state: .ringing)
        }
        session.connect()
        // Allow time for the connection itself (cellular, cold DNS).
        session.close(sending: .ended(reason: .blocked, detail: detail), timeout: 10)
        return session
    }

    /// Sends `final` (if connected) and closes. No reconnects afterwards.
    /// `timeout` caps how long the close waits for `final` to go out.
    func close(sending final: OutgoingMessage? = nil, timeout: TimeInterval = 2) {
        guard !isClosed else { return }
        isClosed = true
        reconnectWork?.cancel()
        stopHeartbeat()
        let session = self.session
        guard let task else {
            if let final { Log.warn(.ws, "drop \(final.type): not connected at close") }
            session?.invalidateAndCancel()
            return
        }
        self.task = nil
        var finished = false
        let finish = {
            guard !finished else { return }
            finished = true
            task.cancel(with: .normalClosure, reason: nil)
            session?.finishTasksAndInvalidate()
            Log.info(.ws, "closed")
        }
        if let final {
            Log.info(.ws, "→ \(final.jsonString) (then close)")
            task.send(.string(final.jsonString)) { _ in
                DispatchQueue.main.async { finish() }
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + timeout) { finish() }
        } else {
            finish()
        }
    }

    // MARK: - Connection

    private func openConnection() {
        guard let session, !isClosed else { return }
        connectionID += 1
        let id = connectionID
        gotFrame = false
        lastFrameAt = Date()
        let task = session.webSocketTask(with: url)
        task.maximumMessageSize = 1 << 20
        self.task = task
        Log.info(.ws, "connecting #\(id) \(logURL)")
        task.resume()
        transmit(helloProvider(), on: task)
        let queued = outbox
        outbox.removeAll()
        for message in queued { transmit(message, on: task) }
        receive(on: task, id: id)
        startHeartbeat(id: id)
    }

    private func transmit(_ message: OutgoingMessage, on task: URLSessionWebSocketTask) {
        let text = message.jsonString
        switch message {
        case .ping, .pong: break
        default: Log.info(.ws, "→ \(text)")
        }
        task.send(.string(text)) { error in
            if let error { Log.warn(.ws, "send \(message.type) failed: \(error.localizedDescription)") }
        }
    }

    private func receive(on task: URLSessionWebSocketTask, id: Int) {
        task.receive { [weak self] result in
            DispatchQueue.main.async {
                guard let self, id == self.connectionID, !self.isClosed else { return }
                switch result {
                case .failure(let error):
                    self.connectionLost(id: id, task: task, reason: error.localizedDescription)
                case .success(let message):
                    self.lastFrameAt = Date()
                    if !self.gotFrame {
                        self.gotFrame = true
                        self.failures = 0
                    }
                    switch message {
                    case .string(let text): self.handleText(text)
                    case .data(let data): self.delegate?.mediaSession(self, didReceiveAudio: data)
                    @unknown default: break
                    }
                    if !self.isClosed { self.receive(on: task, id: id) }
                }
            }
        }
    }

    private func handleText(_ text: String) {
        switch IncomingMessage.decode(text) {
        case .failure(let error):
            Log.warn(.ws, "ignored bad message (\(error)): \(text.prefix(200))")
        case .success(.ping):
            send(.pong)
        case .success(.pong):
            break
        case .success(.unknown(let type)):
            Log.info(.ws, "ignored unknown message type \(type)")
        case .success(let message):
            Log.info(.ws, "← \(text.prefix(200))")
            delegate?.mediaSession(self, didReceive: message)
        }
    }

    private func connectionLost(id: Int, task: URLSessionWebSocketTask, reason: String) {
        guard id == connectionID, !isClosed else { return }
        stopHeartbeat()
        task.cancel(with: .abnormalClosure, reason: nil)
        if self.task === task { self.task = nil }
        let status = (task.response as? HTTPURLResponse)?.statusCode
        if let status, Self.terminalHTTPStatuses.contains(status) {
            fail("rejected with HTTP \(status)")
            return
        }
        failures += 1
        guard let delay = Self.reconnectDelay(afterFailures: failures) else {
            fail("connection lost (\(reason)); gave up after \(Self.backoff.count) reconnects")
            return
        }
        Log.warn(.ws, "connection #\(id) lost (\(status.map { "HTTP \($0), " } ?? "")\(reason)); reconnect \(failures)/\(Self.backoff.count) in \(Int(delay)) s")
        let work = DispatchWorkItem { [weak self] in self?.openConnection() }
        reconnectWork = work
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: work)
    }

    private func fail(_ reason: String) {
        Log.error(.ws, reason)
        isClosed = true
        reconnectWork?.cancel()
        stopHeartbeat()
        task?.cancel(with: .goingAway, reason: nil)
        task = nil
        session?.invalidateAndCancel()
        delegate?.mediaSession(self, didFail: reason)
    }

    // MARK: - Heartbeat

    private func startHeartbeat(id: Int) {
        stopHeartbeat()
        let timer = Timer(timeInterval: Self.heartbeatInterval, repeats: true) { [weak self] _ in
            self?.heartbeatTick(id: id)
        }
        RunLoop.main.add(timer, forMode: .common)
        heartbeat = timer
    }

    private func stopHeartbeat() {
        heartbeat?.invalidate()
        heartbeat = nil
    }

    private func heartbeatTick(id: Int) {
        guard id == connectionID, !isClosed, let task else { return }
        if Date().timeIntervalSince(lastFrameAt) > Self.deadAfter {
            connectionLost(id: id, task: task, reason: "no frame for \(Int(Self.deadAfter)) s")
            return
        }
        transmit(.ping, on: task)
    }
}

extension MediaSession: URLSessionWebSocketDelegate {
    func urlSession(_ session: URLSession, webSocketTask: URLSessionWebSocketTask, didOpenWithProtocol protocol: String?) {
        Log.info(.ws, "open")
        guard webSocketTask === task, !isClosed else { return }
        delegate?.mediaSessionDidOpen(self)
    }

    func urlSession(_ session: URLSession, webSocketTask: URLSessionWebSocketTask, didCloseWith closeCode: URLSessionWebSocketTask.CloseCode, reason: Data?) {
        let text = reason.flatMap { String(data: $0, encoding: .utf8) } ?? ""
        Log.info(.ws, "server closed: code=\(closeCode.rawValue) \(text)")
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        let status = (task.response as? HTTPURLResponse)?.statusCode
        if let error {
            Log.debug(.ws, "task complete: \(status.map { "HTTP \($0) " } ?? "")\(error.localizedDescription)")
        }
    }
}
