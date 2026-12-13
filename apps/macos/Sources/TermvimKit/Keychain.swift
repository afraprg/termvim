import Foundation
import Security

/// Stores tunnel and AI provider credentials in the user's login Keychain.
/// Values are never written to the database, preferences or logs.
public struct KeychainStore: Sendable {
    public let service: String

    public init(service: String = "dev.termvim.credentials") {
        self.service = service
    }

    public enum Key: String, CaseIterable, Sendable {
        case ngrokAuthtoken = "ngrok-authtoken"
        case cloudflareTunnelToken = "cloudflare-tunnel-token"
        case anthropicAPIKey = "anthropic-api-key"
        case openAIAPIKey = "openai-api-key"
        /// The ChatGPT sign-in record (tokens issued to Termvim), as the core
        /// hands it over in `ai.credentials.updated`.
        case chatGPT = "chatgpt"
    }

    private func base(_ account: String) -> [String: Any] {
        [kSecClass as String: kSecClassGenericPassword,
         kSecAttrService as String: service,
         kSecAttrAccount as String: account]
    }

    public func get(_ key: Key) -> String? { get(account: key.rawValue) }

    public func get(account: String) -> String? {
        var q = base(account)
        q[kSecReturnData as String] = true
        q[kSecMatchLimit as String] = kSecMatchLimitOne
        var out: CFTypeRef?
        guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess, let d = out as? Data else { return nil }
        return String(data: d, encoding: .utf8)
    }

    public func has(_ key: Key) -> Bool {
        var q = base(key.rawValue)
        q[kSecReturnAttributes as String] = true
        return SecItemCopyMatching(q as CFDictionary, nil) == errSecSuccess
    }

    public func set(_ key: Key, _ value: String) throws { try set(account: key.rawValue, value) }

    public func set(account: String, _ value: String) throws {
        let data = Data(value.utf8)
        let q = base(account)
        let attrs: [String: Any] = [kSecValueData as String: data,
                                    kSecAttrAccessible as String: kSecAttrAccessibleWhenUnlockedThisDeviceOnly]
        var status = SecItemUpdate(q as CFDictionary, attrs as CFDictionary)
        if status == errSecItemNotFound {
            var add = q
            add.merge(attrs) { $1 }
            add[kSecAttrLabel as String] = "Termvim: \(account)"
            status = SecItemAdd(add as CFDictionary, nil)
        }
        guard status == errSecSuccess else {
            throw CoreError(code: "keychain", message: "Keychain error \(status): \(SecCopyErrorMessageString(status, nil) as String? ?? "")")
        }
    }

    public func delete(_ key: Key) { delete(account: key.rawValue) }

    public func delete(account: String) {
        SecItemDelete(base(account) as CFDictionary)
    }
}
