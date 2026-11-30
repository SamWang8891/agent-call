import AVFoundation
import XCTest
@testable import AgentCall

/// State labels of the in-app call screen.
final class CallStateTests: XCTestCase {
    func testActivityFollowsMediaMessages() {
        var a = CallActivity.connecting
        a = a.next(after: .playStart(seq: 1, sampleRate: 24_000))
        XCTAssertEqual(a, .playing)
        XCTAssertEqual(a.label, "播放中")
        a = a.next(after: .playEnd(seq: 1))
        XCTAssertEqual(a, .playing, "still playing until the queued audio is done")
        a = a.afterPlaybackDone()
        XCTAssertEqual(a, .waiting)
        XCTAssertEqual(a.label, "等待中")
        a = a.next(after: .listen(seq: 2, cue: .beep, maxSeconds: 30))
        XCTAssertEqual(a, .listening)
        XCTAssertEqual(a.label, "請說話")
        a = a.next(after: .stopListening(seq: 2))
        XCTAssertEqual(a, .waiting)
        a = a.next(after: .earcon(name: "processing_loop", loop: true))
        XCTAssertEqual(a, .processing)
        XCTAssertEqual(a.label, "處理中")
        a = a.next(after: .earconStop)
        XCTAssertEqual(a, .waiting)
    }

    func testMessagesThatDoNotChangeTheActivity() {
        for message: IncomingMessage in [.ping, .pong, .unknown(type: "x"), .earcon(name: "done", loop: false),
                                         .earcon(name: "listen_beep", loop: false), .hangup(reason: nil), .ringCancel(reason: nil)] {
            XCTAssertEqual(CallActivity.listening.next(after: message), .listening, "\(message)")
        }
        // earcon_stop only ends "processing".
        XCTAssertEqual(CallActivity.playing.next(after: .earconStop), .playing)
        // Playback done only matters while playing.
        XCTAssertEqual(CallActivity.listening.afterPlaybackDone(), .listening)
    }

    func testLabelIsConnectingUntilAudioIsUp() {
        XCTAssertEqual(CallActivity.label(phase: .answering, activity: .playing), "連線中")
        XCTAssertEqual(CallActivity.label(phase: .connecting, activity: .connecting), "連線中")
        XCTAssertEqual(CallActivity.label(phase: .active, activity: .connecting), "連線中")
        XCTAssertEqual(CallActivity.label(phase: .active, activity: .processing), "處理中")
    }

    func testWhenTheCallScreenShows() {
        func snapshot(_ phase: ActiveCall.Phase, outgoing: Bool) -> CallSnapshot {
            CallSnapshot(uuid: UUID(), callerName: "Hermes", outgoing: outgoing, simulated: false, phase: phase,
                         activity: .connecting, connectedAt: nil, muted: false)
        }
        XCTAssertFalse(snapshot(.ringing, outgoing: false).wantsCallScreen, "ringing belongs to the system UI")
        XCTAssertTrue(snapshot(.answering, outgoing: false).wantsCallScreen)
        XCTAssertTrue(snapshot(.active, outgoing: false).wantsCallScreen)
        XCTAssertTrue(snapshot(.connecting, outgoing: true).wantsCallScreen)
        XCTAssertFalse(snapshot(.ended, outgoing: true).wantsCallScreen)
    }

    func testElapsedText() {
        let start = Date(timeIntervalSince1970: 1_000)
        XCTAssertEqual(CallSnapshot.elapsedText(from: nil, to: start), " ")
        XCTAssertEqual(CallSnapshot.elapsedText(from: start, to: start), "0:00")
        XCTAssertEqual(CallSnapshot.elapsedText(from: start, to: start.addingTimeInterval(65)), "1:05")
        XCTAssertEqual(CallSnapshot.elapsedText(from: start, to: start.addingTimeInterval(3723)), "1:02:03")
        XCTAssertEqual(CallSnapshot.elapsedText(from: start, to: start.addingTimeInterval(-5)), "0:00")
    }

    func testSpeakerDetection() {
        XCTAssertTrue(AudioRouteModel.isSpeaker([.builtInSpeaker]))
        XCTAssertFalse(AudioRouteModel.isSpeaker([.builtInReceiver]))
        XCTAssertFalse(AudioRouteModel.isSpeaker([.bluetoothHFP]))
        XCTAssertFalse(AudioRouteModel.isSpeaker([]))
    }

    func testRouteLabelsAreLocalized() {
        XCTAssertEqual(AudioRouteModel.label(for: .builtInSpeaker, portName: "Speaker"), "擴音")
        XCTAssertEqual(AudioRouteModel.label(for: .builtInReceiver, portName: "Receiver"), "聽筒")
        XCTAssertEqual(AudioRouteModel.label(for: .bluetoothHFP, portName: "Sam’s AirPods"), "藍牙")
        XCTAssertEqual(AudioRouteModel.label(for: .bluetoothA2DP, portName: "x"), "藍牙")
        XCTAssertEqual(AudioRouteModel.label(for: .headphones, portName: "Headphones"), "耳機")
        XCTAssertEqual(AudioRouteModel.label(for: .airPlay, portName: "Living Room"), "AirPlay")
        XCTAssertEqual(AudioRouteModel.label(for: .HDMI, portName: "電視"), "電視", "unknown ports fall back to the port name")
        XCTAssertEqual(AudioRouteModel.label(for: nil, portName: nil), "")
    }

    func testOutgoingEndMessage() {
        XCTAssertEqual(CallManager.endMessage(for: .connecting), .ended(reason: .userHangup, detail: nil))
    }
}
