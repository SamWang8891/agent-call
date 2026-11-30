import Foundation
import os

/// Log category; also used as the `os.Logger` category.
enum LogCategory: String {
    case app, push, call, ws, audio, alarm, net
}

enum LogLevel: String {
    case debug, info, warn, error

    var letter: String {
        switch self {
        case .debug: return "D"
        case .info: return "I"
        case .warn: return "W"
        case .error: return "E"
        }
    }
}

/// Short global entry points: `Log.info(.push, "…")`.
enum Log {
    static func debug(_ category: LogCategory, _ message: @autoclosure () -> String) {
        AppLog.shared.append(.debug, category, message())
    }
    static func info(_ category: LogCategory, _ message: @autoclosure () -> String) {
        AppLog.shared.append(.info, category, message())
    }
    static func warn(_ category: LogCategory, _ message: @autoclosure () -> String) {
        AppLog.shared.append(.warn, category, message())
    }
    static func error(_ category: LogCategory, _ message: @autoclosure () -> String) {
        AppLog.shared.append(.error, category, message())
    }
}

/// In-app ring buffer of the last 500 log lines, persisted to a file so lines
/// survive the app being killed after a VoIP push, and mirrored to os.Logger.
///
/// Thread-safe: `append` may be called from any thread (audio, URLSession,
/// main). Writes go to disk synchronously under the lock, because the process
/// may be killed right after a push and an async write could be lost.
final class AppLog: ObservableObject {
    static let shared = AppLog()
    static let capacity = 500

    /// Snapshot for SwiftUI; updated on the main thread (coalesced).
    @Published private(set) var lines: [String] = []

    private let lock = NSLock()
    private var buffer: [String] = []
    private var appendsSinceCompaction = 0
    private var publishScheduled = false
    private var handle: FileHandle?
    private var loggers: [LogCategory: Logger] = [:]
    private let subsystem: String
    private let formatter: DateFormatter
    let fileURL: URL

    init(fileURL: URL? = nil) {
        subsystem = Bundle.main.bundleIdentifier ?? "agentcall"
        formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "yyyy-MM-dd HH:mm:ss.SSS"
        self.fileURL = fileURL ?? AppLog.defaultFileURL()
        loadFromDisk()
        lines = buffer
    }

    static func defaultFileURL() -> URL {
        let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSTemporaryDirectory())
        return base.appendingPathComponent("AgentCall", isDirectory: true).appendingPathComponent("agentcall-log.txt")
    }

    func append(_ level: LogLevel, _ category: LogCategory, _ message: String) {
        let clean = message.replacingOccurrences(of: "\n", with: " | ")
        lock.lock()
        let line = "\(formatter.string(from: Date())) \(level.letter) [\(category.rawValue)] \(clean)"
        buffer.append(line)
        if buffer.count > Self.capacity {
            buffer.removeFirst(buffer.count - Self.capacity)
        }
        writeLocked(line)
        let logger = loggerLocked(category)
        let needsPublish = !publishScheduled
        publishScheduled = true
        lock.unlock()

        switch level {
        case .debug: logger.debug("\(clean, privacy: .public)")
        case .info: logger.info("\(clean, privacy: .public)")
        case .warn: logger.warning("\(clean, privacy: .public)")
        case .error: logger.error("\(clean, privacy: .public)")
        }

        if needsPublish {
            DispatchQueue.main.async { [weak self] in self?.publish() }
        }
    }

    /// All lines as one text blob (for copy/export).
    var text: String {
        lock.lock()
        defer { lock.unlock() }
        return buffer.joined(separator: "\n") + "\n"
    }

    /// Writes the current lines to a temporary file for sharing.
    func exportFile() -> URL? {
        let stamp = DateFormatter()
        stamp.locale = Locale(identifier: "en_US_POSIX")
        stamp.dateFormat = "yyyyMMdd-HHmmss"
        let url = FileManager.default.temporaryDirectory
            .appendingPathComponent("agentcall-log-\(stamp.string(from: Date())).txt")
        do {
            try Data(text.utf8).write(to: url, options: .atomic)
            return url
        } catch {
            Log.error(.app, "log export failed: \(error.localizedDescription)")
            return nil
        }
    }

    func clear() {
        lock.lock()
        buffer.removeAll()
        rewriteFileLocked()
        lock.unlock()
        publish()
    }

    // MARK: - Private

    private func publish() {
        lock.lock()
        publishScheduled = false
        let snapshot = buffer
        lock.unlock()
        lines = snapshot
    }

    private func loggerLocked(_ category: LogCategory) -> Logger {
        if let logger = loggers[category] { return logger }
        let logger = Logger(subsystem: subsystem, category: category.rawValue)
        loggers[category] = logger
        return logger
    }

    private func loadFromDisk() {
        guard let data = try? Data(contentsOf: fileURL), let text = String(data: data, encoding: .utf8) else { return }
        let all = text.split(separator: "\n", omittingEmptySubsequences: true).map(String.init)
        buffer = Array(all.suffix(Self.capacity))
        // Start each launch with a compact file.
        lock.lock()
        rewriteFileLocked()
        lock.unlock()
    }

    private func writeLocked(_ line: String) {
        if handle == nil { openHandleLocked() }
        guard let handle else { return }
        do {
            try handle.seekToEnd()
            try handle.write(contentsOf: Data((line + "\n").utf8))
        } catch {
            self.handle = nil
        }
        appendsSinceCompaction += 1
        if appendsSinceCompaction >= Self.capacity {
            rewriteFileLocked()
        }
    }

    private func openHandleLocked() {
        let fm = FileManager.default
        let dir = fileURL.deletingLastPathComponent()
        try? fm.createDirectory(at: dir, withIntermediateDirectories: true)
        if !fm.fileExists(atPath: fileURL.path) {
            // No file protection: a VoIP push can wake the app while the phone is locked.
            fm.createFile(atPath: fileURL.path, contents: nil, attributes: [.protectionKey: FileProtectionType.none])
        }
        handle = try? FileHandle(forWritingTo: fileURL)
    }

    /// Replaces the file with the current ring buffer (keeps the file small).
    private func rewriteFileLocked() {
        try? handle?.close()
        handle = nil
        let fm = FileManager.default
        try? fm.createDirectory(at: fileURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        let body = buffer.isEmpty ? "" : buffer.joined(separator: "\n") + "\n"
        try? Data(body.utf8).write(to: fileURL, options: [.atomic, .noFileProtection])
        appendsSinceCompaction = 0
        openHandleLocked()
    }
}
