import Foundation
import Security

struct KeychainError: Error, CustomStringConvertible {
    let status: OSStatus
    var description: String {
        let message = SecCopyErrorMessageString(status, nil) as String? ?? "unknown"
        return "Keychain error \(status): \(message)"
    }
}

/// Minimal generic-password Keychain wrapper.
/// Items are readable after the first unlock (a VoIP push can wake the app
/// while the phone is locked) and never leave this device.
struct Keychain {
    let service: String

    private func baseQuery(_ account: String) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
    }

    func data(for account: String) throws -> Data? {
        var query = baseQuery(account)
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        var result: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        switch status {
        case errSecSuccess: return result as? Data
        case errSecItemNotFound: return nil
        default: throw KeychainError(status: status)
        }
    }

    func set(_ data: Data, for account: String) throws {
        let attributes: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]
        let status = SecItemUpdate(baseQuery(account) as CFDictionary, attributes as CFDictionary)
        if status == errSecItemNotFound {
            var add = baseQuery(account)
            add.merge(attributes) { _, new in new }
            let addStatus = SecItemAdd(add as CFDictionary, nil)
            guard addStatus == errSecSuccess else { throw KeychainError(status: addStatus) }
        } else if status != errSecSuccess {
            throw KeychainError(status: status)
        }
    }

    func delete(_ account: String) throws {
        let status = SecItemDelete(baseQuery(account) as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else { throw KeychainError(status: status) }
    }

    func string(for account: String) throws -> String? {
        try data(for: account).flatMap { String(data: $0, encoding: .utf8) }
    }

    func set(_ string: String, for account: String) throws {
        try set(Data(string.utf8), for: account)
    }
}

/// What pairing returns, stored in the Keychain.
struct DeviceCredentials: Codable, Equatable {
    var serverURL: String
    var deviceID: String
    var deviceSecret: String
    var name: String

    var server: URL? { URL(string: serverURL) }
}

/// Persists `DeviceCredentials` (server URL, device_id, device_secret, name).
struct CredentialStore {
    static let account = "device"
    let keychain: Keychain

    init(keychain: Keychain = Keychain(service: (Bundle.main.bundleIdentifier ?? "agentcall") + ".device")) {
        self.keychain = keychain
    }

    func load() throws -> DeviceCredentials? {
        guard let data = try keychain.data(for: Self.account) else { return nil }
        return try JSONDecoder().decode(DeviceCredentials.self, from: data)
    }

    func save(_ credentials: DeviceCredentials) throws {
        try keychain.set(try JSONEncoder().encode(credentials), for: Self.account)
    }

    func clear() throws {
        try keychain.delete(Self.account)
    }
}
