import AVFoundation
import Foundation

protocol AudioEngineDelegate: AnyObject {
    /// The last buffer of clip `seq` has actually been played (after `endClip`).
    func audioEngine(_ engine: AudioEngine, didFinishClip seq: Int)
    /// One 640-byte 20 ms uplink frame (16 kHz mono s16le). Main thread.
    func audioEngine(_ engine: AudioEngine, didCapture frame: Data)
}

/// One AVAudioEngine for the whole call (plan.md section 10.4):
/// - input tap → UplinkConverter → PCMFramer → 640-byte frames (only while
///   the uplink gate is open),
/// - a player node for 24 kHz downlink speech,
/// - a second player node for earcons (looping or one-shot).
///
/// Main-thread API. The audio session is owned by CallKit: this class never
/// activates it; `start()` is called from `provider(_:didActivate:)`.
///
/// Route changes (speaker, Bluetooth, …) make iOS stop the engine and post
/// `AVAudioEngineConfigurationChange`; that drops every buffer scheduled on
/// the players. `handleConfigurationChange()` then builds a fresh graph for
/// the new hardware format, re-schedules the speech that had not been played
/// yet, and resumes a looping earcon. Downlink buffers are tracked by ID with
/// a generation counter, so completion callbacks fired by a stop are ignored
/// and `playback_done` is reported exactly once, after the audio really played.
final class AudioEngine {
    weak var delegate: AudioEngineDelegate?

    let downlinkFormat: AVAudioFormat
    private let earcons: EarconLibrary

    private var engine: AVAudioEngine?
    private var voicePlayer: AVAudioPlayerNode?
    private var earconPlayer: AVAudioPlayerNode?
    private var tapInstalled = false
    private var configObserver: NSObjectProtocol?
    private(set) var isRunning = false
    /// How many times the graph was rebuilt after a configuration change.
    private(set) var restartCount = 0
    /// Gain of the main mixer (1 = normal). Unit tests set 0 so nothing is
    /// heard on the Mac running the simulator; kept across graph rebuilds.
    var outputVolume: Float = 1 {
        didSet { engine?.mainMixerNode.outputVolume = outputVolume }
    }

    // Uplink gate, shared with the tap thread.
    private let uplinkLock = NSLock()
    private var uplinkEnabled = false
    private var uplinkNeedsReset = false
    // Tap-thread state (also written in installTap before the tap exists).
    private var converter: UplinkConverter?
    private var framer = PCMFramer()

    // Downlink state (main thread).
    private struct Clip {
        var seq: Int
        var ended: Bool
    }
    /// A downlink buffer handed to the player and not yet played back.
    private struct Scheduled {
        let id: Int
        let buffer: AVAudioPCMBuffer
        let seq: Int?
    }
    private var clip: Clip?
    private var scheduled: [Scheduled] = []
    private var nextBufferID = 0
    /// Bumped whenever scheduled buffers are dropped (flush, stop, restart);
    /// completions from an older generation are ignored.
    private var playbackGeneration = 0
    private var aligner = SampleAligner()
    private var warnedNoClip = false

    // Earcon state (main thread).
    private(set) var loopingEarcon: Earcon?
    var earconLooping: Bool { loopingEarcon != nil }

    init(earcons: EarconLibrary = .shared) {
        self.earcons = earcons
        downlinkFormat = AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: PCM.downlinkSampleRate, channels: 1, interleaved: false)!
    }

    // MARK: - Test and debug probes

    var isVoicePlayerPlaying: Bool { voicePlayer?.isPlaying ?? false }
    var isEarconPlayerPlaying: Bool { earconPlayer?.isPlaying ?? false }
    /// Downlink buffers scheduled but not yet played.
    var queuedBufferCount: Int { scheduled.count }
    var mixerOutputVolume: Float? { engine?.mainMixerNode.outputVolume }

    // MARK: - Lifecycle

    func start() throws {
        guard !isRunning else { return }
        do {
            try buildAndStartGraph()
        } catch {
            teardown()
            throw error
        }
        isRunning = true
        logRoute(prefix: "engine started")
    }

    func stop() {
        guard engine != nil else { return }
        setUplinkEnabled(false)
        teardown()
        Log.info(.audio, "engine stopped")
    }

    /// Fresh engine + players for the current hardware, input tap, start.
    private func buildAndStartGraph() throws {
        let engine = AVAudioEngine()
        let voice = AVAudioPlayerNode()
        let earcon = AVAudioPlayerNode()
        engine.attach(voice)
        engine.attach(earcon)
        try Self.connect(engine, voice, to: engine.mainMixerNode, format: downlinkFormat)
        try Self.connect(engine, earcon, to: engine.mainMixerNode, format: earcons.format ?? downlinkFormat)
        engine.mainMixerNode.outputVolume = outputVolume
        self.engine = engine
        voicePlayer = voice
        earconPlayer = earcon

        installTap()
        engine.prepare()
        try engine.start()
        Self.play(voice, in: engine)

        configObserver = NotificationCenter.default.addObserver(
            forName: .AVAudioEngineConfigurationChange, object: engine, queue: .main
        ) { [weak self] _ in
            self?.handleConfigurationChange()
        }
    }

    /// Stops and drops the graph (engine, players, tap, observer) but keeps
    /// the call state (clip, queued speech, looping earcon).
    private func discardGraph() {
        if let configObserver { NotificationCenter.default.removeObserver(configObserver) }
        configObserver = nil
        if tapInstalled { engine?.inputNode.removeTap(onBus: 0) }
        tapInstalled = false
        voicePlayer?.stop()
        earconPlayer?.stop()
        engine?.stop()
        engine = nil
        voicePlayer = nil
        earconPlayer = nil
    }

    private func teardown() {
        playbackGeneration += 1
        clip = nil
        scheduled.removeAll()
        aligner.reset()
        loopingEarcon = nil
        discardGraph()
        isRunning = false
    }

    /// `AVAudioEngineConfigurationChange` (internal so tests can drive it):
    /// rebuild the graph, re-schedule unplayed speech, resume the loop.
    func handleConfigurationChange() {
        guard isRunning else { return }
        Log.warn(.audio, "engine configuration changed (route or format); rebuilding the graph")
        // Completions fired by the stop below belong to the old generation.
        playbackGeneration += 1
        let pending = scheduled
        let loop = loopingEarcon
        scheduled.removeAll()
        discardGraph()
        do {
            try buildAndStartGraph()
        } catch {
            Log.error(.audio, "engine restart failed: \(error.localizedDescription)")
            discardGraph()
            isRunning = false
            loopingEarcon = nil
            // Nothing will play; don't leave the server waiting for playback_done.
            if let c = clip, c.ended {
                clip = nil
                delegate?.audioEngine(self, didFinishClip: c.seq)
            }
            clip = nil
            return
        }
        restartCount += 1
        for item in pending { schedule(item.buffer, seq: item.seq) }
        if let loop { startLoop(loop) }
        logRoute(prefix: "engine restarted (re-queued \(pending.count) buffer(s)\(loop.map { ", loop \($0.rawValue)" } ?? ""))")
    }

    // MARK: - Uplink

    /// Opens or closes the mic gate. Opening drops any partial frame.
    func setUplinkEnabled(_ on: Bool) {
        uplinkLock.lock()
        if on && !uplinkEnabled { uplinkNeedsReset = true }
        uplinkEnabled = on
        uplinkLock.unlock()
    }

    private func installTap() {
        guard let engine else { return }
        let input = engine.inputNode
        let format = input.outputFormat(forBus: 0)
        guard format.sampleRate > 0, format.channelCount > 0 else {
            Log.error(.audio, "no microphone input (format \(format)); uplink disabled")
            return
        }
        guard let converter = UplinkConverter(inputFormat: format) else {
            Log.error(.audio, "cannot convert mic format \(format) to 16 kHz Int16")
            return
        }
        uplinkLock.lock()
        self.converter = converter
        uplinkNeedsReset = true
        uplinkLock.unlock()
        input.installTap(onBus: 0, bufferSize: 1024, format: format) { [weak self] buffer, _ in
            self?.processInput(buffer)
        }
        tapInstalled = true
        Log.info(.audio, "mic tap installed: \(Int(format.sampleRate)) Hz, \(format.channelCount) ch")
    }

    /// Tap thread.
    private func processInput(_ buffer: AVAudioPCMBuffer) {
        uplinkLock.lock()
        let enabled = uplinkEnabled
        let reset = uplinkNeedsReset
        uplinkNeedsReset = false
        let converter = self.converter
        uplinkLock.unlock()

        if reset {
            framer.reset()
            converter?.reset()
        }
        guard enabled, let converter else { return }
        let bytes = converter.convert(buffer)
        let frames = framer.append(bytes)
        guard !frames.isEmpty else { return }
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            for frame in frames { self.delegate?.audioEngine(self, didCapture: frame) }
        }
    }

    // MARK: - Downlink speech

    func beginClip(seq: Int, sampleRate: Int) {
        if sampleRate != Int(PCM.downlinkSampleRate) {
            Log.warn(.audio, "play_start seq=\(seq) sample_rate=\(sampleRate) unsupported; playing as 24000")
        }
        clip = Clip(seq: seq, ended: false)
        aligner.reset()
        warnedNoClip = false
    }

    func enqueue(_ data: Data) {
        guard isRunning else { return }
        if clip == nil && !warnedNoClip {
            warnedNoClip = true
            Log.warn(.audio, "audio frame outside play_start/play_end; playing it anyway")
        }
        let aligned = aligner.align(data)
        guard let buffer = PCM.makeFloatBuffer(fromLE: aligned, format: downlinkFormat) else { return }
        schedule(buffer, seq: clip?.seq)
    }

    func endClip(seq: Int) {
        guard var c = clip, c.seq == seq else {
            Log.warn(.audio, "play_end seq=\(seq) does not match the current clip; ignored")
            return
        }
        c.ended = true
        clip = c
        finishClipIfDone()
    }

    private func schedule(_ buffer: AVAudioPCMBuffer, seq: Int?) {
        nextBufferID += 1
        let id = nextBufferID
        scheduled.append(Scheduled(id: id, buffer: buffer, seq: seq))
        guard let voicePlayer else { return } // kept queued; scheduled again after a restart
        let generation = playbackGeneration
        voicePlayer.scheduleBuffer(buffer, completionCallbackType: .dataPlayedBack) { [weak self] _ in
            DispatchQueue.main.async {
                self?.bufferPlayed(id: id, generation: generation)
            }
        }
    }

    private func bufferPlayed(id: Int, generation: Int) {
        guard generation == playbackGeneration, let index = scheduled.firstIndex(where: { $0.id == id }) else { return }
        scheduled.remove(at: index)
        finishClipIfDone()
    }

    /// Reports the current clip once it ended and none of its audio is queued.
    private func finishClipIfDone() {
        guard let c = clip, c.ended, !scheduled.contains(where: { $0.seq == c.seq }) else { return }
        clip = nil
        delegate?.audioEngine(self, didFinishClip: c.seq)
    }

    /// Drops everything queued (used by `listen` and `hangup`). No
    /// `playback_done` is sent for a clip cut short.
    func flushPlayback() {
        playbackGeneration += 1
        clip = nil
        scheduled.removeAll()
        aligner.reset()
        guard let voicePlayer, let engine else { return }
        voicePlayer.stop()
        Self.play(voicePlayer, in: engine)
    }

    // MARK: - Earcons

    /// Plays an earcon. One-shot earcons call `completion` when done or when
    /// cut off (the caller re-checks its state); loops never call it.
    func playEarcon(_ earcon: Earcon, loop: Bool, completion: (() -> Void)? = nil) {
        guard isRunning, let player = earconPlayer, let engine, let buffer = earcons.buffers[earcon] else {
            Log.warn(.audio, "earcon \(earcon.rawValue) not played (engine not running or sound missing)")
            completion?()
            return
        }
        if loop {
            startLoop(earcon)
        } else {
            loopingEarcon = nil
            player.stop()
            player.scheduleBuffer(buffer, at: nil, options: [], completionCallbackType: .dataPlayedBack) { _ in
                DispatchQueue.main.async { completion?() }
            }
            Self.play(player, in: engine)
        }
        Log.debug(.audio, "earcon \(earcon.rawValue) loop=\(loop)")
    }

    private func startLoop(_ earcon: Earcon) {
        guard let player = earconPlayer, let engine, let buffer = earcons.buffers[earcon] else { return }
        player.stop()
        player.scheduleBuffer(buffer, at: nil, options: [.loops], completionHandler: nil)
        loopingEarcon = earcon
        Self.play(player, in: engine)
    }

    func stopLoopingEarcon() {
        guard loopingEarcon != nil else { return }
        loopingEarcon = nil
        earconPlayer?.stop()
        Log.debug(.audio, "looping earcon stopped")
    }

    func earconDuration(_ earcon: Earcon) -> TimeInterval {
        earcons.duration(of: earcon)
    }

    // MARK: - Helpers

    private func logRoute(prefix: String) {
        let route = AVAudioSession.sharedInstance().currentRoute
        let outs = route.outputs.map { "\($0.portType.rawValue)" }.joined(separator: ",")
        let ins = route.inputs.map { "\($0.portType.rawValue)" }.joined(separator: ",")
        Log.info(.audio, "\(prefix); route in=[\(ins)] out=[\(outs)]")
    }

    /// iOS 27 deprecates the non-throwing connect/play; use the new API there.
    /// The new API only exists in the iOS 27 SDK (Xcode 27, Swift 6.4), so
    /// older Xcodes (e.g. CI) compile the classic call only.
    private static func connect(_ engine: AVAudioEngine, _ node: AVAudioNode, to other: AVAudioNode, format: AVAudioFormat?) throws {
        #if compiler(>=6.4)
        if #available(iOS 27.0, *) {
            try engine.connectNode(node, to: other, format: format)
            return
        }
        #endif
        engine.connect(node, to: other, format: format)
    }

    /// Starts a player only while its engine runs: playing on a stopped
    /// engine fails with -10863 (e.g. during hang-up or a route change).
    private static func play(_ player: AVAudioPlayerNode, in engine: AVAudioEngine) {
        guard engine.isRunning else {
            Log.debug(.audio, "player not started: engine is not running")
            return
        }
        #if compiler(>=6.4)
        if #available(iOS 27.0, *) {
            do {
                try player.playAudio()
            } catch {
                Log.error(.audio, "player start failed: \(error.localizedDescription)")
            }
            return
        }
        #endif
        player.play()
    }
}
