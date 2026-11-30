import AVFoundation
import Foundation

/// Which sound CallKit plays for incoming calls
/// (`CXProviderConfiguration.ringtoneSound`).
enum RingtoneChoice: Equatable, Hashable {
    /// The phone's own ringtone (`ringtoneSound = nil`). Default.
    case system
    /// Bundled `ringtone.caf` (sharp alarm pattern).
    case bundled
    /// An imported file in `Library/Sounds`, by file name.
    case custom(String)

    static let bundledFileName = "ringtone.caf"

    /// Value for `ringtoneSound`.
    var soundName: String? {
        switch self {
        case .system: return nil
        case .bundled: return Self.bundledFileName
        case .custom(let name): return name
        }
    }

    var storageValue: String {
        switch self {
        case .system: return "system"
        case .bundled: return "bundled"
        case .custom(let name): return "custom:" + name
        }
    }

    init?(storageValue: String?) {
        guard let value = storageValue else { return nil }
        switch value {
        case "system": self = .system
        case "bundled": self = .bundled
        default:
            guard value.hasPrefix("custom:"), value.count > 7 else { return nil }
            self = .custom(String(value.dropFirst(7)))
        }
    }
}

enum RingtoneImportError: LocalizedError {
    case unreadable(String)
    case empty
    case writeFailed(String)

    var errorDescription: String? {
        switch self {
        case .unreadable(let detail): return L10n.ringtoneUnreadable(detail)
        case .empty: return L10n.ringtoneEmpty
        case .writeFailed(let detail): return L10n.ringtoneWriteFailed(detail)
        }
    }
}

/// Imports a user audio file as a CallKit ringtone: decodes it with
/// AVFoundation, writes 16-bit linear PCM CAF (same rate and channels),
/// trims to 30 s with a short fade-out, and stores it as
/// `Library/Sounds/custom_ringtone_<n>.caf`, where iOS looks for app sounds.
/// A new name per import keeps iOS from serving a cached older sound.
struct RingtoneLibrary {
    static let maxDuration: TimeInterval = 30
    static let fadeOut: TimeInterval = 0.1
    static let filePrefix = "custom_ringtone_"

    let soundsDirectory: URL

    init(soundsDirectory: URL = RingtoneLibrary.defaultSoundsDirectory) {
        self.soundsDirectory = soundsDirectory
    }

    static var defaultSoundsDirectory: URL {
        FileManager.default.urls(for: .libraryDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("Sounds", isDirectory: true)
    }

    struct Imported: Equatable {
        var fileName: String
        var duration: TimeInterval
        var trimmed: Bool
    }

    /// Custom ringtone files currently stored, oldest first.
    func customFiles() -> [String] {
        let names = (try? FileManager.default.contentsOfDirectory(atPath: soundsDirectory.path)) ?? []
        return names
            .filter { $0.hasPrefix(Self.filePrefix) && $0.hasSuffix(".caf") }
            .sorted { (Self.index(of: $0) ?? 0) < (Self.index(of: $1) ?? 0) }
    }

    func url(for fileName: String) -> URL {
        soundsDirectory.appendingPathComponent(fileName)
    }

    func exists(_ fileName: String) -> Bool {
        FileManager.default.fileExists(atPath: url(for: fileName).path)
    }

    static func index(of fileName: String) -> Int? {
        guard fileName.hasPrefix(filePrefix), fileName.hasSuffix(".caf") else { return nil }
        return Int(fileName.dropFirst(filePrefix.count).dropLast(4))
    }

    /// Converts `source` and stores it. Older custom files are removed after
    /// the new one was written. Handles security-scoped URLs (file importer).
    func importRingtone(from source: URL) throws -> Imported {
        let scoped = source.startAccessingSecurityScopedResource()
        defer { if scoped { source.stopAccessingSecurityScopedResource() } }

        let input: AVAudioFile
        do {
            input = try AVAudioFile(forReading: source)
        } catch {
            throw RingtoneImportError.unreadable(error.localizedDescription)
        }
        let format = input.processingFormat
        let rate = format.sampleRate
        guard input.length > 0, rate > 0 else { throw RingtoneImportError.empty }
        let maxFrames = AVAudioFramePosition(Self.maxDuration * rate)
        let total = min(input.length, maxFrames)
        let trimmed = input.length > maxFrames

        try FileManager.default.createDirectory(at: soundsDirectory, withIntermediateDirectories: true)
        let previous = customFiles()
        let next = (previous.compactMap(Self.index(of:)).max() ?? 0) + 1
        let fileName = "\(Self.filePrefix)\(next).caf"
        let destination = url(for: fileName)
        try? FileManager.default.removeItem(at: destination)

        let settings: [String: Any] = [
            AVFormatIDKey: kAudioFormatLinearPCM,
            AVSampleRateKey: rate,
            AVNumberOfChannelsKey: format.channelCount,
            AVLinearPCMBitDepthKey: 16,
            AVLinearPCMIsFloatKey: false,
            AVLinearPCMIsBigEndianKey: false,
            AVLinearPCMIsNonInterleaved: false,
        ]
        do {
            // Scope the writer so the file is closed before we check it.
            let output = try AVAudioFile(forWriting: destination, settings: settings,
                                         commonFormat: format.commonFormat, interleaved: format.isInterleaved)
            let chunk: AVAudioFrameCount = 8192
            guard let buffer = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: chunk) else {
                throw RingtoneImportError.writeFailed("buffer")
            }
            let fadeFrames = AVAudioFramePosition(Self.fadeOut * rate)
            var written: AVAudioFramePosition = 0
            while written < total {
                let want = AVAudioFrameCount(min(AVAudioFramePosition(chunk), total - written))
                try input.read(into: buffer, frameCount: want)
                if buffer.frameLength == 0 { break }
                if trimmed { Self.applyFadeOut(buffer, startFrame: written, totalFrames: total, fadeFrames: fadeFrames) }
                try output.write(from: buffer)
                written += AVAudioFramePosition(buffer.frameLength)
            }
            guard written > 0 else { throw RingtoneImportError.empty }
        } catch let error as RingtoneImportError {
            try? FileManager.default.removeItem(at: destination)
            throw error
        } catch {
            try? FileManager.default.removeItem(at: destination)
            throw RingtoneImportError.writeFailed(error.localizedDescription)
        }

        let check = try AVAudioFile(forReading: destination)
        let duration = Double(check.length) / check.fileFormat.sampleRate
        for old in previous where old != fileName {
            try? FileManager.default.removeItem(at: url(for: old))
        }
        Log.info(.app, "ringtone imported as \(fileName): \(String(format: "%.1f", duration)) s, \(Int(rate)) Hz, \(format.channelCount) ch\(trimmed ? ", trimmed" : "")")
        return Imported(fileName: fileName, duration: duration, trimmed: trimmed)
    }

    /// Linear fade over the last `fadeFrames` of the trimmed output (no click).
    private static func applyFadeOut(_ buffer: AVAudioPCMBuffer, startFrame: AVAudioFramePosition,
                                     totalFrames: AVAudioFramePosition, fadeFrames: AVAudioFramePosition) {
        guard fadeFrames > 0, startFrame + AVAudioFramePosition(buffer.frameLength) > totalFrames - fadeFrames else { return }
        let channels = Int(buffer.format.channelCount)
        let frames = Int(buffer.frameLength)
        let interleaved = buffer.format.isInterleaved
        func gain(_ i: Int) -> Float {
            let remaining = totalFrames - (startFrame + AVAudioFramePosition(i))
            return Float(max(0, min(1, Double(remaining) / Double(fadeFrames))))
        }
        if let data = buffer.floatChannelData {
            for i in 0..<frames {
                let g = gain(i)
                if interleaved {
                    for c in 0..<channels { data[0][i * channels + c] *= g }
                } else {
                    for c in 0..<channels { data[c][i] *= g }
                }
            }
        } else if let data = buffer.int16ChannelData {
            for i in 0..<frames {
                let g = gain(i)
                if interleaved {
                    for c in 0..<channels { data[0][i * channels + c] = Int16(Float(data[0][i * channels + c]) * g) }
                } else {
                    for c in 0..<channels { data[c][i] = Int16(Float(data[c][i]) * g) }
                }
            }
        }
    }
}

/// Plays the selected ringtone inside the app (「試聽」). Not available for
/// the system ringtone, which apps cannot read.
final class RingtonePreviewer: NSObject, ObservableObject, AVAudioPlayerDelegate {
    static let maxPreview: TimeInterval = 10

    @Published private(set) var isPlaying = false
    private var player: AVAudioPlayer?
    private var stopTimer: OneShotTimer?

    static func url(for choice: RingtoneChoice, library: RingtoneLibrary = RingtoneLibrary()) -> URL? {
        switch choice {
        case .system: return nil
        case .bundled: return Bundle.main.url(forResource: "ringtone", withExtension: "caf")
        case .custom(let name): return library.exists(name) ? library.url(for: name) : nil
        }
    }

    func toggle(_ choice: RingtoneChoice) {
        if isPlaying {
            stop()
        } else {
            play(choice)
        }
    }

    /// Session (de)activation blocks, so it runs on this queue, never on main.
    private static let sessionQueue = DispatchQueue(label: "agentcall.ringtone-preview", qos: .userInitiated)

    func play(_ choice: RingtoneChoice) {
        stop()
        guard let url = Self.url(for: choice) else { return }
        isPlaying = true
        Self.sessionQueue.async { [weak self] in
            let session = AVAudioSession.sharedInstance()
            do {
                try session.setCategory(.playback, mode: .default)
                try session.setActive(true)
            } catch {
                Log.error(.audio, "ringtone preview session failed: \(error.localizedDescription)")
            }
            DispatchQueue.main.async { self?.startPlayer(url) }
        }
    }

    private func startPlayer(_ url: URL) {
        guard isPlaying, player == nil else { return }
        do {
            let player = try AVAudioPlayer(contentsOf: url)
            player.delegate = self
            player.play()
            self.player = player
            stopTimer = OneShotTimer(after: Self.maxPreview) { [weak self] in self?.stop() }
            Log.info(.audio, "previewing ringtone \(url.lastPathComponent)")
        } catch {
            Log.error(.audio, "ringtone preview failed: \(error.localizedDescription)")
            stop()
        }
    }

    func stop() {
        stopTimer?.cancel()
        stopTimer = nil
        guard player != nil || isPlaying else { return }
        player?.stop()
        player = nil
        isPlaying = false
        Self.sessionQueue.async {
            try? AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation)
        }
    }

    func audioPlayerDidFinishPlaying(_ player: AVAudioPlayer, successfully flag: Bool) {
        DispatchQueue.main.async { [weak self] in self?.stop() }
    }
}
