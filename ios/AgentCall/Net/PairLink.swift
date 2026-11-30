import Foundation

/// `agentcall://pair?server=<url>&code=<code>[&name=<device name>]`, the QR code
/// content printed by `agentcall device pair`.
struct PairLink: Equatable {
    var server: String
    var code: String
    var name: String?

    static func parse(_ url: URL) -> PairLink? {
        guard url.scheme?.lowercased() == "agentcall",
              let comps = URLComponents(url: url, resolvingAgainstBaseURL: false)
        else { return nil }
        // agentcall://pair?… puts "pair" in the host; accept agentcall:pair?… and agentcall:///pair too.
        let target = (comps.host ?? "") + comps.path
        guard target.trimmingCharacters(in: CharacterSet(charactersIn: "/")).lowercased() == "pair" else { return nil }
        let items = comps.queryItems ?? []
        func value(_ name: String) -> String? {
            items.first { $0.name == name }?.value?.trimmingCharacters(in: .whitespacesAndNewlines)
        }
        guard let server = value("server"), !server.isEmpty,
              let code = value("code"), !code.isEmpty
        else { return nil }
        let name = value("name").flatMap { $0.isEmpty ? nil : $0 }
        return PairLink(server: server, code: code, name: name)
    }
}

enum ServerURL {
    /// Trims input, adds `https://` when no scheme is given, drops a trailing
    /// slash. Only http and https with a host are accepted.
    static func normalize(_ input: String) -> URL? {
        var text = input.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { return nil }
        if !text.contains("://") { text = "https://" + text }
        while text.hasSuffix("/") { text.removeLast() }
        guard let url = URL(string: text), let scheme = url.scheme?.lowercased(),
              scheme == "https" || scheme == "http", let host = url.host, !host.isEmpty,
              url.query == nil, url.fragment == nil
        else { return nil }
        return url
    }
}
