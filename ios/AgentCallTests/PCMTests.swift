import AVFoundation
import XCTest
@testable import AgentCall

final class PCMTests: XCTestCase {
    // MARK: - Int16 <-> Float

    func testInt16ToFloatExtremes() {
        XCTAssertEqual(PCM.toFloat(0), 0)
        XCTAssertEqual(PCM.toFloat(Int16.min), -1)
        XCTAssertEqual(PCM.toFloat(Int16.max), 32767.0 / 32768.0, accuracy: 1e-9)
        XCTAssertEqual(PCM.toFloat(16384), 0.5)
    }

    func testFloatToInt16ClampsAndRounds() {
        XCTAssertEqual(PCM.toInt16(0), 0)
        XCTAssertEqual(PCM.toInt16(1), 32767)
        XCTAssertEqual(PCM.toInt16(-1), -32767)
        XCTAssertEqual(PCM.toInt16(2.5), 32767)
        XCTAssertEqual(PCM.toInt16(-7), -32767)
        XCTAssertEqual(PCM.toInt16(.nan), 0)
        XCTAssertEqual(PCM.toInt16(.infinity), 0)
        XCTAssertEqual(PCM.toInt16(0.5), 16384) // 16383.5 rounds away from zero
    }

    func testRoundTripStaysWithinOneLSB() {
        for s in stride(from: Int(Int16.min) + 1, through: Int(Int16.max), by: 97) {
            let back = PCM.toInt16(PCM.toFloat(Int16(s)))
            XCTAssertLessThanOrEqual(abs(Int(back) - s), 1, "sample \(s)")
        }
    }

    func testLittleEndianBytes() {
        let data = PCM.leData(fromInt16: [1, -2, 0x1234])
        XCTAssertEqual([UInt8](data), [0x01, 0x00, 0xFE, 0xFF, 0x34, 0x12])
        XCTAssertEqual(PCM.int16Samples(fromLE: data), [1, -2, 0x1234])
        // Trailing odd byte is ignored.
        XCTAssertEqual(PCM.int16Samples(fromLE: data + Data([0x7F])), [1, -2, 0x1234])
        // Works on a Data slice with a non-zero start index.
        let slice = (Data([0xAA]) + data).dropFirst()
        XCTAssertEqual(PCM.int16Samples(fromLE: slice), [1, -2, 0x1234])
    }

    func testFloatDataRoundTrip() {
        let floats: [Float] = [0, 0.25, -0.25, 0.999, -1]
        let back = PCM.floatSamples(fromLE: PCM.leData(fromFloat: floats))
        for (a, b) in zip(floats, back) {
            XCTAssertEqual(a, b, accuracy: 1.0 / 16384)
        }
    }

    func testMakeFloatBufferFromDownlinkBytes() throws {
        let format = try XCTUnwrap(AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: 24_000, channels: 1, interleaved: false))
        let samples: [Int16] = [0, 16384, -16384, Int16.max, Int16.min]
        let buffer = try XCTUnwrap(PCM.makeFloatBuffer(fromLE: PCM.leData(fromInt16: samples), format: format))
        XCTAssertEqual(buffer.frameLength, 5)
        let ch = try XCTUnwrap(buffer.floatChannelData?[0])
        XCTAssertEqual(ch[0], 0)
        XCTAssertEqual(ch[1], 0.5)
        XCTAssertEqual(ch[2], -0.5)
        XCTAssertEqual(ch[4], -1)
        XCTAssertNil(PCM.makeFloatBuffer(fromLE: Data(), format: format))
        XCTAssertNil(PCM.makeFloatBuffer(fromLE: Data([0x01]), format: format))
    }

    // MARK: - 20 ms framing

    func testFramerEmitsExact640ByteFramesAcrossOddInputs() {
        var framer = PCMFramer(frameSize: PCM.uplinkFrameBytes)
        let chunkSizes = [1, 639, 3, 1277, 640, 0, 5, 2000, 341, 682, 7]
        var input = Data()
        var frames: [Data] = []
        var counter: UInt8 = 0
        for size in chunkSizes {
            var chunk = Data(count: size)
            for i in 0..<size {
                chunk[i] = counter
                counter &+= 1
            }
            input.append(chunk)
            frames += framer.append(chunk)
        }
        XCTAssertEqual(frames.count, input.count / 640)
        XCTAssertTrue(frames.allSatisfy { $0.count == 640 })
        XCTAssertEqual(framer.bufferedByteCount, input.count % 640)
        // Bytes come out in order, nothing lost or duplicated.
        XCTAssertEqual(frames.reduce(Data(), +), input.prefix(frames.count * 640))
        // Every frame is a fresh zero-based Data.
        XCTAssertTrue(frames.allSatisfy { $0.startIndex == 0 })
    }

    func testFramerReset() {
        var framer = PCMFramer()
        XCTAssertTrue(framer.append(Data(count: 600)).isEmpty)
        framer.reset()
        XCTAssertEqual(framer.bufferedByteCount, 0)
        XCTAssertTrue(framer.append(Data(count: 100)).isEmpty)
        XCTAssertEqual(framer.append(Data(count: 540)).count, 1)
    }

    func testSampleAlignerCarriesOddByte() {
        var aligner = SampleAligner()
        XCTAssertEqual(aligner.align(Data([1, 2, 3])), Data([1, 2]))
        XCTAssertEqual(aligner.align(Data([4])), Data([3, 4]))
        XCTAssertEqual(aligner.align(Data([5])), Data())
        aligner.reset()
        XCTAssertEqual(aligner.align(Data([6, 7])), Data([6, 7]))
    }

    // MARK: - Mic conversion (48 kHz Float → 16 kHz Int16)

    func testUplinkConverterResamplesToSixteenKilohertz() throws {
        let input = try XCTUnwrap(AVAudioFormat(commonFormat: .pcmFormatFloat32, sampleRate: 48_000, channels: 1, interleaved: false))
        let converter = try XCTUnwrap(UplinkConverter(inputFormat: input))
        var framer = PCMFramer()
        var totalBytes = 0
        var frames = 0
        // 1 s of a 440 Hz tone in odd-sized buffers, like a real tap.
        var phase = 0.0
        for size in Array(repeating: [1024, 941, 1103], count: 16).flatMap({ $0 }) {
            let buffer = try XCTUnwrap(AVAudioPCMBuffer(pcmFormat: input, frameCapacity: AVAudioFrameCount(size)))
            buffer.frameLength = AVAudioFrameCount(size)
            let ch = try XCTUnwrap(buffer.floatChannelData?[0])
            for i in 0..<size {
                ch[i] = Float(0.5 * sin(phase))
                phase += 2 * .pi * 440 / 48_000
            }
            let bytes = converter.convert(buffer)
            XCTAssertEqual(bytes.count % 2, 0)
            totalBytes += bytes.count
            let out = framer.append(bytes)
            XCTAssertTrue(out.allSatisfy { $0.count == 640 })
            frames += out.count
        }
        let inputFrames = 16 * (1024 + 941 + 1103)
        let expectedBytes = inputFrames / 3 * 2
        // Resampler latency may hold back a few samples.
        XCTAssertEqual(Double(totalBytes), Double(expectedBytes), accuracy: 400)
        XCTAssertEqual(frames, totalBytes / 640)
    }

    func testUplinkConverterDownmixesStereo() throws {
        let input = try XCTUnwrap(AVAudioFormat(standardFormatWithSampleRate: 48_000, channels: 2))
        let converter = try XCTUnwrap(UplinkConverter(inputFormat: input))
        let buffer = try XCTUnwrap(AVAudioPCMBuffer(pcmFormat: input, frameCapacity: 4800))
        buffer.frameLength = 4800
        let bytes = converter.convert(buffer)
        XCTAssertGreaterThan(bytes.count, 0)
        XCTAssertNil(UplinkConverter(inputFormat: AVAudioFormat()))
    }
}
