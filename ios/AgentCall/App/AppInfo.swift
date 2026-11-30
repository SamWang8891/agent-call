import Foundation
import UIKit

/// Build and environment facts.
enum AppInfo {
    /// `CFBundleShortVersionString`, sent as `app_version`.
    static var version: String {
        Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "0"
    }

    static var build: String {
        Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String ?? "0"
    }

    /// `sandbox` (Debug builds) or `production` (Release builds). Injected by
    /// the `AGENTCALL_APNS_ENV` build setting into Info.plist key `AgentCallAPNsEnv`.
    static var apnsEnvironment: String {
        let value = Bundle.main.object(forInfoDictionaryKey: "AgentCallAPNsEnv") as? String
        if let value, value == "sandbox" || value == "production" { return value }
        #if DEBUG
        return "sandbox"
        #else
        return "production"
        #endif
    }

    /// True while the app is the host of the unit-test bundle.
    static var isRunningTests: Bool {
        ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
    }

    /// Suggested pairing name derived from the device name.
    static var suggestedDeviceName: String {
        DeviceNameSlug.slug(UIDevice.current.name)
    }
}

/// Device names accepted by the server: `^[a-z0-9][a-z0-9-]{0,62}$`.
enum DeviceNameSlug {
    static let fallback = "iphone"

    static func slug(_ raw: String) -> String {
        let folded = raw
            .replacingOccurrences(of: "'", with: "")
            .replacingOccurrences(of: "\u{2019}", with: "")
            .folding(options: [.diacriticInsensitive, .widthInsensitive, .caseInsensitive], locale: Locale(identifier: "en_US_POSIX"))
            .lowercased()
        var out = ""
        var lastWasDash = false
        for scalar in folded.unicodeScalars {
            let isAllowed = (scalar >= "a" && scalar <= "z") || (scalar >= "0" && scalar <= "9")
            if isAllowed {
                out.unicodeScalars.append(scalar)
                lastWasDash = false
            } else if !lastWasDash && !out.isEmpty {
                out.append("-")
                lastWasDash = true
            }
        }
        while out.hasSuffix("-") { out.removeLast() }
        if out.count > 63 {
            out = String(out.prefix(63))
            while out.hasSuffix("-") { out.removeLast() }
        }
        return out.isEmpty ? fallback : out
    }

    static func isValid(_ name: String) -> Bool {
        name.range(of: "^[a-z0-9][a-z0-9-]{0,62}$", options: .regularExpression) != nil
    }
}
