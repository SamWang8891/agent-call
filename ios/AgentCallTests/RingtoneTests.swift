import AVFoundation
import XCTest
@testable import AgentCall

final class RingtoneTests: XCTestCase {
    private var scratch: URL!

    override func setUpWithError() throws {
        scratch = FileManager.default.temporaryDirectory.appendingPathComponent("ringtone-tests-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: scratch, withIntermediateDirectories: true)
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: scratch)
        // Remove what the tests imported into the host app's Library/Sounds.
        let library = RingtoneLibrary()
        for name in library.customFiles() { try? FileManager.default.removeItem(at: library.url(for: name)) }
    }

    /// Writes a sine tone with AVAudioFile (WAV, Float32 → 16-bit).
    private func makeTone(seconds: Double, rate: Double = 48_000, channels: AVAudioChannelCount = 2, ext: String = "wav") throws -> URL {
        let url = scratch.appendingPathComponent("tone-\(Int(seconds))s.\(ext)")
        let settings: [String: Any] = [
            AVFormatIDKey: kAudioFormatLinearPCM,
            AVSampleRateKey: rate,
            AVNumberOfChannelsKey: channels,
            AVLinearPCMBitDepthKey: 16,
            AVLinearPCMIsFloatKey: false,
        ]
        let file = try AVAudioFile(forWriting: url, settings: settings)
        let format = file.processingFormat
        let chunk: AVAudioFrameCount = 48_000
        let buffer = try XCTUnwrap(AVAudioPCMBuffer(pcmFormat: format, frameCapacity: chunk))
        var written = 0
        let total = Int(seconds * rate)
        while written < total {
            let n = min(Int(chunk), total - written)
            buffer.frameLength = AVAudioFrameCount(n)
            for c in 0..<Int(channels) {
                let ch = try XCTUnwrap(buffer.floatChannelData?[c])
                for i in 0..<n { ch[i] = Float(0.5 * sin(2 * Double.pi * 880 * Double(written + i) / rate)) }
            }
            try file.write(from: buffer)
            written += n
        }
        return url
    }

    // MARK: - Choice and defaults

    func testChoiceStorageRoundTrip() {
        for choice: RingtoneChoice in [.system, .bundled, .custom("custom_ringtone_3.caf")] {
            XCTAssertEqual(RingtoneChoice(storageValue: choice.storageValue), choice)
        }
        XCTAssertNil(RingtoneChoice(storageValue: nil))
        XCTAssertNil(RingtoneChoice(storageValue: "custom:"))
        XCTAssertNil(RingtoneChoice(storageValue: "loud"))
        XCTAssertNil(RingtoneChoice.system.soundName)
        XCTAssertEqual(RingtoneChoice.bundled.soundName, "ringtone.caf")
    }

    func testSystemRingtoneAndRecentsAreTheDefaults() throws {
        let suite = "ringtone-tests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        // An older install that stored the old "bundled ringtone" flag still
        // gets the system ringtone.
        defaults.set(true, forKey: "useBundledRingtone")
        let settings = AppSettings(defaults: defaults)
        XCTAssertEqual(settings.ringtone, .system)
        XCTAssertTrue(settings.includeCallsInRecents)
        XCTAssertNil(defaults.object(forKey: "useBundledRingtone"))

        settings.ringtone = .bundled
        XCTAssertEqual(AppSettings(defaults: defaults).ringtone, .bundled)
    }

    func testMissingCustomFileFallsBackToSystem() {
        XCTAssertNil(CallManager.ringtoneSound(for: .custom("custom_ringtone_999.caf")))
        XCTAssertEqual(CallManager.ringtoneSound(for: .bundled), "ringtone.caf")
        XCTAssertNil(CallManager.ringtoneSound(for: .system))
    }

    // MARK: - Import

    func testLongFileIsConvertedToThirtySecondCAFInLibrarySounds() throws {
        let library = RingtoneLibrary() // the host app's Library/Sounds
        XCTAssertTrue(library.soundsDirectory.path.hasSuffix("Library/Sounds"))
        let source = try makeTone(seconds: 40)

        let imported = try library.importRingtone(from: source)
        XCTAssertTrue(imported.trimmed)
        XCTAssertTrue(imported.fileName.hasPrefix("custom_ringtone_"))
        XCTAssertTrue(imported.fileName.hasSuffix(".caf"))
        XCTAssertEqual(imported.duration, 30, accuracy: 0.001)

        let url = library.url(for: imported.fileName)
        XCTAssertTrue(FileManager.default.fileExists(atPath: url.path))
        // CAF container ("caff" magic), 16-bit integer linear PCM, ≤ 30 s.
        let magic = try FileHandle(forReadingFrom: url).read(upToCount: 4)
        XCTAssertEqual(magic, Data("caff".utf8))
        let file = try AVAudioFile(forReading: url)
        let asbd = file.fileFormat.streamDescription.pointee
        XCTAssertEqual(asbd.mFormatID, kAudioFormatLinearPCM)
        XCTAssertEqual(asbd.mBitsPerChannel, 16)
        XCTAssertEqual(asbd.mFormatFlags & kAudioFormatFlagIsFloat, 0)
        XCTAssertEqual(file.fileFormat.sampleRate, 48_000)
        XCTAssertLessThanOrEqual(Double(file.length) / file.fileFormat.sampleRate, 30)

        // The last samples are faded out (no click at the cut).
        let tail = try XCTUnwrap(AVAudioPCMBuffer(pcmFormat: file.processingFormat, frameCapacity: 48))
        file.framePosition = file.length - 48
        try file.read(into: tail)
        let ch = try XCTUnwrap(tail.floatChannelData?[0])
        XCTAssertLessThan(abs(ch[47]), 0.01)
    }

    func testShortFileIsKeptAndReplacesThePreviousImport() throws {
        let library = RingtoneLibrary(soundsDirectory: scratch.appendingPathComponent("Sounds"))
        let first = try library.importRingtone(from: try makeTone(seconds: 3, rate: 44_100, channels: 1))
        XCTAssertFalse(first.trimmed)
        XCTAssertEqual(first.duration, 3, accuracy: 0.001)
        let second = try library.importRingtone(from: try makeTone(seconds: 4, rate: 44_100, channels: 1, ext: "caf"))
        XCTAssertNotEqual(first.fileName, second.fileName, "a new name per import (iOS caches sounds by name)")
        XCTAssertEqual(library.customFiles(), [second.fileName])
        XCTAssertEqual(RingtoneLibrary.index(of: second.fileName), (RingtoneLibrary.index(of: first.fileName) ?? 0) + 1)
    }

    func testGarbageFileIsRejected() throws {
        let library = RingtoneLibrary(soundsDirectory: scratch.appendingPathComponent("Sounds"))
        let junk = scratch.appendingPathComponent("junk.mp3")
        try Data("definitely not audio".utf8).write(to: junk)
        XCTAssertThrowsError(try library.importRingtone(from: junk)) { error in
            guard case RingtoneImportError.unreadable = error else { return XCTFail("\(error)") }
        }
        XCTAssertTrue(library.customFiles().isEmpty)
    }
}
