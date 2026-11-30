import AVFoundation
import XCTest
@testable import AgentCall

/// Runs the real AVAudioEngine graph in the simulator. In the app CallKit
/// activates the session; here the test activates it itself.
final class AudioEngineTests: XCTestCase {
    final class Recorder: AudioEngineDelegate {
        var finished: [(seq: Int, at: Date)] = []
        var frames: [Data] = []
        var onFinish: ((Int) -> Void)?
        var onFrame: (() -> Void)?

        func audioEngine(_ engine: AudioEngine, didFinishClip seq: Int) {
            finished.append((seq, Date()))
            onFinish?(seq)
        }

        func audioEngine(_ engine: AudioEngine, didCapture frame: Data) {
            frames.append(frame)
            onFrame?()
        }
    }

    private var engine: AudioEngine!
    private var recorder: Recorder!

    override func setUpWithError() throws {
        let session = AVAudioSession.sharedInstance()
        do {
            try session.setCategory(.playAndRecord, mode: .voiceChat, options: [.allowBluetoothHFP])
            // Off the main thread: activation blocks (in the app CallKit does it).
            try Self.offMain { try session.setActive(true) }
        } catch {
            throw XCTSkip("audio session unavailable: \(error)")
        }
        engine = AudioEngine()
        // Silent: these tests render real audio in the simulator, which the
        // Mac would otherwise play out loud.
        engine.outputVolume = 0
        recorder = Recorder()
        engine.delegate = recorder
        do {
            try engine.start()
        } catch {
            throw XCTSkip("audio engine cannot start here: \(error)")
        }
    }

    override func tearDown() {
        engine?.stopLoopingEarcon()
        engine?.stop()
        try? Self.offMain { try AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation) }
        engine = nil
        recorder = nil
    }

    /// Runs `work` on a background thread and waits for it. (`DispatchQueue.sync`
    /// from main would run it on the main thread.)
    private static func offMain(_ work: @escaping () throws -> Void) throws {
        let done = DispatchSemaphore(value: 0)
        var failure: Error?
        DispatchQueue.global(qos: .userInteractive).async {
            do { try work() } catch { failure = error }
            done.signal()
        }
        done.wait()
        if let failure { throw failure }
    }

    /// 24 kHz s16le tone, `ms` long.
    private func tone(ms: Int) -> Data {
        let n = 24 * ms
        let samples = (0..<n).map { Float(0.2 * sin(2 * Double.pi * 440 * Double($0) / 24_000)) }
        return PCM.leData(fromFloat: samples)
    }

    func testClipReportsPlaybackDoneAfterItPlayed() {
        let done = expectation(description: "playback done")
        recorder.onFinish = { seq in if seq == 1 { done.fulfill() } }
        let start = Date()
        engine.beginClip(seq: 1, sampleRate: 24_000)
        // 400 ms total, in server-sized chunks plus an odd split.
        let audio = tone(ms: 400)
        var offset = 0
        for size in [4800, 4800, 4801, 3, 4800, 1, 100] where offset < audio.count {
            let end = min(offset + size, audio.count)
            engine.enqueue(audio.subdata(in: offset..<end))
            offset = end
        }
        if offset < audio.count { engine.enqueue(audio.subdata(in: offset..<audio.count)) }
        engine.endClip(seq: 1)
        wait(for: [done], timeout: 3)
        // Not before the audio could actually have played.
        XCTAssertGreaterThan(Date().timeIntervalSince(start), 0.3)
        XCTAssertEqual(recorder.finished.map(\.seq), [1])
    }

    func testEmptyClipFinishesAtOnce() {
        engine.beginClip(seq: 5, sampleRate: 24_000)
        engine.endClip(seq: 5)
        XCTAssertEqual(recorder.finished.map(\.seq), [5])
    }

    func testFlushDropsTheClipWithoutPlaybackDone() {
        engine.beginClip(seq: 2, sampleRate: 24_000)
        engine.enqueue(tone(ms: 500))
        engine.flushPlayback()
        engine.endClip(seq: 2) // a late play_end for the flushed clip is ignored
        let idle = expectation(description: "nothing reported")
        idle.isInverted = true
        recorder.onFinish = { _ in idle.fulfill() }
        wait(for: [idle], timeout: 1)
        XCTAssertTrue(recorder.finished.isEmpty)
    }

    func testOneShotEarconCompletesAndLoopStops() {
        let done = expectation(description: "earcon done")
        engine.playEarcon(.done, loop: false) { done.fulfill() }
        wait(for: [done], timeout: 3)

        engine.playEarcon(.processingLoop, loop: true)
        XCTAssertTrue(engine.earconLooping)
        engine.stopLoopingEarcon()
        XCTAssertFalse(engine.earconLooping)
    }

    // MARK: - Configuration change (speaker / Bluetooth route switch)

    private func runLoop(_ seconds: TimeInterval) {
        RunLoop.main.run(until: Date().addingTimeInterval(seconds))
    }

    /// Speech queued before the restart is played after it; new audio plays
    /// too; playback_done comes once, after the re-queued audio really played.
    func testConfigurationChangeRequeuesSpeechAndReportsDoneOnce() {
        var finished: [Int] = []
        let done = expectation(description: "playback done")
        recorder.onFinish = { seq in
            finished.append(seq)
            if seq == 1 { done.fulfill() }
        }
        engine.beginClip(seq: 1, sampleRate: 24_000)
        for _ in 0..<6 { engine.enqueue(tone(ms: 100)) }
        runLoop(0.15)
        let queuedBefore = engine.queuedBufferCount
        XCTAssertGreaterThan(queuedBefore, 0, "some speech still unplayed")

        let restartedAt = Date()
        engine.handleConfigurationChange()
        XCTAssertEqual(engine.restartCount, 1)
        XCTAssertTrue(engine.isRunning)
        XCTAssertEqual(engine.mixerOutputVolume, 0, "still silent after the rebuild")
        XCTAssertTrue(engine.isVoicePlayerPlaying, "voice player plays after the restart")
        XCTAssertEqual(engine.queuedBufferCount, queuedBefore, "unplayed speech is re-queued")

        engine.enqueue(tone(ms: 100)) // arrives after the restart
        engine.endClip(seq: 1)
        wait(for: [done], timeout: 4)
        XCTAssertEqual(engine.queuedBufferCount, 0)
        // The re-queued and new buffers had to be rendered by the new graph.
        XCTAssertGreaterThan(Date().timeIntervalSince(restartedAt), Double(queuedBefore + 1) * 0.1 * 0.8)

        let extra = expectation(description: "no second playback_done")
        extra.isInverted = true
        recorder.onFinish = { _ in extra.fulfill() }
        wait(for: [extra], timeout: 1)
        XCTAssertEqual(finished, [1])
    }

    /// play_end already arrived when the route changes.
    func testConfigurationChangeAfterPlayEnd() {
        var finished: [Int] = []
        let done = expectation(description: "playback done")
        recorder.onFinish = { seq in
            finished.append(seq)
            done.fulfill()
        }
        engine.beginClip(seq: 4, sampleRate: 24_000)
        for _ in 0..<4 { engine.enqueue(tone(ms: 100)) }
        engine.endClip(seq: 4)
        runLoop(0.1)
        engine.handleConfigurationChange()
        XCTAssertTrue(finished.isEmpty, "not reported for audio that was dropped by the stop")
        wait(for: [done], timeout: 4)
        runLoop(0.5)
        XCTAssertEqual(finished, [4])
    }

    func testLoopingEarconResumesAfterConfigurationChange() {
        engine.playEarcon(.processingLoop, loop: true)
        XCTAssertTrue(engine.isEarconPlayerPlaying)
        engine.handleConfigurationChange()
        XCTAssertEqual(engine.loopingEarcon, .processingLoop)
        XCTAssertTrue(engine.isEarconPlayerPlaying, "loop playing again on the new graph")
        engine.stopLoopingEarcon()
        XCTAssertFalse(engine.isEarconPlayerPlaying)

        // No loop before → none after.
        engine.handleConfigurationChange()
        XCTAssertNil(engine.loopingEarcon)
        XCTAssertFalse(engine.isEarconPlayerPlaying)
    }

    func testHangUpSequenceAfterRestartDoesNotStartAStoppedPlayer() {
        engine.playEarcon(.processingLoop, loop: true)
        engine.handleConfigurationChange()
        let errorsBefore = AppLog.shared.text.components(separatedBy: "player start failed").count
        // What CallManager does on hangup, then the call teardown.
        engine.stopLoopingEarcon()
        engine.flushPlayback()
        engine.stop()
        engine.flushPlayback()
        engine.playEarcon(.done, loop: false)
        XCTAssertFalse(engine.isRunning)
        XCTAssertEqual(AppLog.shared.text.components(separatedBy: "player start failed").count, errorsBefore)
    }

    func testUplinkSendsOnlyWhileEnabled() throws {
        // Closed gate: nothing for a while.
        let none = expectation(description: "no frames while closed")
        none.isInverted = true
        recorder.onFrame = { none.fulfill() }
        wait(for: [none], timeout: 0.5)

        let got = expectation(description: "a frame while open")
        got.assertForOverFulfill = false
        recorder.onFrame = { got.fulfill() }
        engine.setUplinkEnabled(true)
        let result = XCTWaiter().wait(for: [got], timeout: 2)
        engine.setUplinkEnabled(false)
        guard result == .completed else {
            throw XCTSkip("no microphone input in this simulator")
        }
        XCTAssertTrue(recorder.frames.allSatisfy { $0.count == PCM.uplinkFrameBytes })
    }
}
