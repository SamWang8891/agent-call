import AVFoundation
import CallKit
import XCTest
@testable import AgentCall

/// Keychain, pairing links, device-name slugs, earcon resources, alarm IDs.
final class SupportTests: XCTestCase {
    // MARK: - Keychain

    func testKeychainRoundTrip() throws {
        let keychain = Keychain(service: "agentcall.tests.\(UUID().uuidString)")
        do {
            XCTAssertNil(try keychain.string(for: "a"))
            try keychain.set("one", for: "a")
        } catch let error as KeychainError where error.status == errSecMissingEntitlement {
            throw XCTSkip("Keychain not available in this test host: \(error)")
        }
        XCTAssertEqual(try keychain.string(for: "a"), "one")
        try keychain.set("two", for: "a")
        XCTAssertEqual(try keychain.string(for: "a"), "two")
        try keychain.delete("a")
        XCTAssertNil(try keychain.string(for: "a"))
        try keychain.delete("a") // deleting a missing item is fine
    }

    func testCredentialStoreRoundTrip() throws {
        let store = CredentialStore(keychain: Keychain(service: "agentcall.tests.\(UUID().uuidString)"))
        let creds = DeviceCredentials(serverURL: "https://agentcall.example.com", deviceID: "d_01JD8Y2K3M4N5P6Q7R8S9T0V1W",
                                      deviceSecret: "s3cret", name: "sam-iphone")
        do {
            try store.save(creds)
        } catch let error as KeychainError where error.status == errSecMissingEntitlement {
            throw XCTSkip("Keychain not available in this test host: \(error)")
        }
        XCTAssertEqual(try store.load(), creds)
        try store.clear()
        XCTAssertNil(try store.load())
    }

    // MARK: - Pair links

    func testPairLinkFromQRCode() throws {
        let url = try XCTUnwrap(URL(string: "agentcall://pair?server=https%3A%2F%2Fagentcall.example.com&code=K7QF-3MZD"))
        XCTAssertEqual(PairLink.parse(url), PairLink(server: "https://agentcall.example.com", code: "K7QF-3MZD", name: nil))
    }

    func testPairLinkWithName() throws {
        let url = try XCTUnwrap(URL(string: "agentcall://pair?server=https://agentcall.example.com:8443/base&code=AB12-CD34&name=sam-iphone"))
        XCTAssertEqual(PairLink.parse(url), PairLink(server: "https://agentcall.example.com:8443/base", code: "AB12-CD34", name: "sam-iphone"))
    }

    func testPairLinkRejectsOtherLinks() throws {
        for text in ["agentcall://other?server=x&code=y", "https://pair?server=x&code=y", "agentcall://pair?server=x", "agentcall://pair?code=y", "agentcall://pair?server=&code=y"] {
            XCTAssertNil(PairLink.parse(try XCTUnwrap(URL(string: text))), text)
        }
    }

    func testServerURLNormalization() {
        XCTAssertEqual(ServerURL.normalize(" https://agentcall.example.com/ ")?.absoluteString, "https://agentcall.example.com")
        XCTAssertEqual(ServerURL.normalize("agentcall.example.com")?.absoluteString, "https://agentcall.example.com")
        XCTAssertEqual(ServerURL.normalize("http://192.168.1.5:8080")?.absoluteString, "http://192.168.1.5:8080")
        XCTAssertEqual(ServerURL.normalize("https://h.example/prefix//")?.absoluteString, "https://h.example/prefix")
        XCTAssertNil(ServerURL.normalize(""))
        XCTAssertNil(ServerURL.normalize("ftp://h.example"))
        XCTAssertNil(ServerURL.normalize("https://h.example/?x=1"))
    }

    // MARK: - Device names

    func testSlug() {
        XCTAssertEqual(DeviceNameSlug.slug("Sam's iPhone"), "sams-iphone")
        XCTAssertEqual(DeviceNameSlug.slug("Sam’s iPhone 17 Pro"), "sams-iphone-17-pro")
        XCTAssertEqual(DeviceNameSlug.slug("  --iPhone--  "), "iphone")
        XCTAssertEqual(DeviceNameSlug.slug("Zoë's Phone"), "zoes-phone")
        XCTAssertEqual(DeviceNameSlug.slug("王小明的 iPhone"), "iphone")
        XCTAssertEqual(DeviceNameSlug.slug("王小明"), DeviceNameSlug.fallback)
        XCTAssertEqual(DeviceNameSlug.slug("ＩＰＨＯＮＥ"), "iphone")
        let long = DeviceNameSlug.slug(String(repeating: "ab-", count: 40))
        XCTAssertLessThanOrEqual(long.count, 63)
        XCTAssertTrue(DeviceNameSlug.isValid(long))
    }

    func testSlugsAreAlwaysValid() {
        for raw in ["Sam's iPhone", "", "!!!", "iPhone (2)", "a", String(repeating: "x", count: 200)] {
            XCTAssertTrue(DeviceNameSlug.isValid(DeviceNameSlug.slug(raw)), raw)
        }
    }

    func testNameValidation() {
        XCTAssertTrue(DeviceNameSlug.isValid("sam-iphone"))
        XCTAssertTrue(DeviceNameSlug.isValid("0"))
        XCTAssertFalse(DeviceNameSlug.isValid("-sam"))
        XCTAssertFalse(DeviceNameSlug.isValid("Sam"))
        XCTAssertFalse(DeviceNameSlug.isValid("sam_iphone"))
        XCTAssertFalse(DeviceNameSlug.isValid(""))
        XCTAssertFalse(DeviceNameSlug.isValid(String(repeating: "a", count: 64)))
    }

    // MARK: - Bundled sounds

    func testEarconsLoadWithOneFormat() throws {
        let library = EarconLibrary.load()
        XCTAssertEqual(Set(library.buffers.keys), Set(Earcon.allCases))
        let format = try XCTUnwrap(library.format)
        XCTAssertEqual(format.sampleRate, 24_000)
        XCTAssertEqual(format.channelCount, 1)
        XCTAssertEqual(library.duration(of: .listenBeep), 0.15, accuracy: 0.001)
        // Four notes (0.54 s) + the pause from tools/gen_earcons.sh
        // (PROCESSING_GAP_S = 1.2 s), sample-exact.
        let loop = try XCTUnwrap(library.buffers[.processingLoop])
        XCTAssertEqual(loop.frameLength, 41_760)
        // Seamless loop: starts and ends at zero, the pause is silent.
        let samples = try XCTUnwrap(loop.floatChannelData?[0])
        let n = Int(loop.frameLength)
        XCTAssertEqual(samples[0], 0, accuracy: 0.001)
        XCTAssertEqual(samples[n - 1], 0, accuracy: 0.001)
        let pauseStart = Int(0.56 * 24_000)
        let loudestInPause = (pauseStart..<n).map { abs(samples[$0]) }.max() ?? 1
        XCTAssertLessThan(loudestInPause, 0.001)
        XCTAssertGreaterThan(library.duration(of: .processingLoop), 1.7)
    }

    func testRingtoneIsBundledAndShortEnoughForCallKit() throws {
        let url = try XCTUnwrap(Bundle.main.url(forResource: "ringtone", withExtension: "caf"))
        let file = try AVAudioFile(forReading: url)
        let seconds = Double(file.length) / file.fileFormat.sampleRate
        XCTAssertGreaterThan(seconds, 15)
        XCTAssertLessThanOrEqual(seconds, 30)
    }

    func testCallKitIconExists() {
        XCTAssertNotNil(UIImage(named: "CallKitIcon")?.pngData())
    }

    // MARK: - Alarm IDs

    func testAlarmIDIsStablePerCallAndAttempt() {
        let a = AlarmEscalation.alarmID(callID: "c_A", attempt: 1)
        XCTAssertEqual(a, AlarmEscalation.alarmID(callID: "c_A", attempt: 1))
        XCTAssertNotEqual(a, AlarmEscalation.alarmID(callID: "c_A", attempt: 2))
        XCTAssertNotEqual(a, AlarmEscalation.alarmID(callID: "c_B", attempt: 1))
    }

    // MARK: - CallKit error names and end messages

    func testIncomingCallErrorNames() {
        func name(_ code: Int) -> String {
            CallManager.incomingCallErrorName(NSError(domain: CXErrorDomainIncomingCall, code: code))
        }
        XCTAssertEqual(name(3), "filteredByDoNotDisturb")
        XCTAssertEqual(name(4), "filteredByBlockList")
        XCTAssertEqual(name(1), "unentitled")
        XCTAssertEqual(name(0), "unknown")
        XCTAssertEqual(CallManager.incomingCallErrorName(NSError(domain: "Other", code: 9)), "Other#9")
    }

    func testEndMessageByPhase() {
        XCTAssertEqual(CallManager.endMessage(for: .ringing), .declined)
        XCTAssertEqual(CallManager.endMessage(for: .answering), .ended(reason: .error, detail: "system"))
        XCTAssertEqual(CallManager.endMessage(for: .active), .ended(reason: .userHangup, detail: nil))
    }

    func testAPNsEnvironmentForDebugBuild() {
        XCTAssertEqual(AppInfo.apnsEnvironment, "sandbox")
    }
}
