import AVFoundation
import Foundation

/// PCM formats and conversions used on the media WebSocket.
/// Uplink: s16le, 16 kHz, mono, exactly 640-byte (20 ms) frames.
/// Downlink: s16le, 24 kHz, mono, frames of up to 4800 bytes.
enum PCM {
    static let uplinkSampleRate: Double = 16_000
    static let uplinkFrameBytes = 640
    static let downlinkSampleRate: Double = 24_000

    static func toFloat(_ s: Int16) -> Float {
        Float(s) / 32768
    }

    /// Clamps to [-1, 1] and rounds to the nearest Int16.
    static func toInt16(_ f: Float) -> Int16 {
        guard f.isFinite else { return 0 }
        let clamped = max(-1, min(1, f))
        return Int16((clamped * 32767).rounded())
    }

    /// Little-endian Int16 bytes → samples. A trailing odd byte is ignored.
    static func int16Samples(fromLE data: Data) -> [Int16] {
        let count = data.count / 2
        var out = [Int16](repeating: 0, count: count)
        data.withUnsafeBytes { raw in
            for i in 0..<count {
                let lo = UInt16(raw[i * 2])
                let hi = UInt16(raw[i * 2 + 1])
                out[i] = Int16(bitPattern: lo | (hi << 8))
            }
        }
        return out
    }

    static func leData(fromInt16 samples: [Int16]) -> Data {
        var data = Data(capacity: samples.count * 2)
        for s in samples {
            let u = UInt16(bitPattern: s)
            data.append(UInt8(truncatingIfNeeded: u))
            data.append(UInt8(truncatingIfNeeded: u >> 8))
        }
        return data
    }

    static func floatSamples(fromLE data: Data) -> [Float] {
        int16Samples(fromLE: data).map(toFloat)
    }

    static func leData(fromFloat samples: [Float]) -> Data {
        leData(fromInt16: samples.map(toInt16))
    }

    /// Builds a mono Float32 buffer in `format` from s16le bytes.
    static func makeFloatBuffer(fromLE data: Data, format: AVAudioFormat) -> AVAudioPCMBuffer? {
        let frames = data.count / 2
        guard frames > 0, format.commonFormat == .pcmFormatFloat32,
              let buffer = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: AVAudioFrameCount(frames)),
              let channel = buffer.floatChannelData?[0]
        else { return nil }
        data.withUnsafeBytes { raw in
            for i in 0..<frames {
                let lo = UInt16(raw[i * 2])
                let hi = UInt16(raw[i * 2 + 1])
                channel[i] = toFloat(Int16(bitPattern: lo | (hi << 8)))
            }
        }
        buffer.frameLength = AVAudioFrameCount(frames)
        return buffer
    }
}

/// Cuts a byte stream into fixed-size frames (640 bytes = 20 ms uplink).
/// Leftover bytes wait for the next `append`.
struct PCMFramer {
    let frameSize: Int
    private var pending = Data()

    init(frameSize: Int = PCM.uplinkFrameBytes) {
        precondition(frameSize > 0)
        self.frameSize = frameSize
    }

    var bufferedByteCount: Int { pending.count }

    mutating func append(_ data: Data) -> [Data] {
        pending.append(data)
        guard pending.count >= frameSize else { return [] }
        let frameCount = pending.count / frameSize
        var frames: [Data] = []
        frames.reserveCapacity(frameCount)
        let base = pending.startIndex
        for i in 0..<frameCount {
            let start = base + i * frameSize
            frames.append(Data(pending[start..<(start + frameSize)]))
        }
        pending = Data(pending[(base + frameCount * frameSize)...])
        return frames
    }

    mutating func reset() {
        pending = Data()
    }
}

/// Keeps downlink chunks aligned to whole Int16 samples: an odd trailing byte
/// is held back and prepended to the next chunk.
struct SampleAligner {
    private var carry: UInt8?

    mutating func align(_ data: Data) -> Data {
        var bytes = Data()
        if let carry {
            bytes.append(carry)
            self.carry = nil
        }
        bytes.append(data)
        if bytes.count % 2 == 1 {
            carry = bytes.last
            bytes.removeLast()
        }
        return bytes
    }

    mutating func reset() {
        carry = nil
    }
}

/// Converts microphone buffers (any rate/channels, usually Float32) to
/// 16 kHz mono s16le bytes. Keeps resampler state between calls, so call it
/// for consecutive buffers of one stream; `reset()` between streams.
final class UplinkConverter {
    let inputFormat: AVAudioFormat
    let outputFormat: AVAudioFormat
    private let converter: AVAudioConverter

    init?(inputFormat: AVAudioFormat) {
        guard inputFormat.sampleRate > 0, inputFormat.channelCount > 0,
              let out = AVAudioFormat(commonFormat: .pcmFormatInt16, sampleRate: PCM.uplinkSampleRate, channels: 1, interleaved: true),
              let converter = AVAudioConverter(from: inputFormat, to: out)
        else { return nil }
        converter.downmix = true
        self.inputFormat = inputFormat
        self.outputFormat = out
        self.converter = converter
    }

    func convert(_ buffer: AVAudioPCMBuffer) -> Data {
        guard buffer.frameLength > 0 else { return Data() }
        let ratio = outputFormat.sampleRate / inputFormat.sampleRate
        let capacity = AVAudioFrameCount(Double(buffer.frameLength) * ratio) + 64
        guard let out = AVAudioPCMBuffer(pcmFormat: outputFormat, frameCapacity: capacity) else { return Data() }
        var supplied = false
        var error: NSError?
        let status = converter.convert(to: out, error: &error) { _, inputStatus in
            if supplied {
                inputStatus.pointee = .noDataNow
                return nil
            }
            supplied = true
            inputStatus.pointee = .haveData
            return buffer
        }
        guard status != .error, out.frameLength > 0, let channel = out.int16ChannelData?[0] else { return Data() }
        // iOS is little-endian, so the in-memory Int16 layout is already s16le.
        return Data(bytes: channel, count: Int(out.frameLength) * MemoryLayout<Int16>.size)
    }

    func reset() {
        converter.reset()
    }
}
