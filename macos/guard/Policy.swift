import Foundation
import CryptoKit

struct GuardPolicy: Codable, Equatable {
    let Version: Int
    let UID: UInt32
    let Apps: [String]

    init(uid: UInt32, apps: [String]) {
        Version = 1
        UID = uid
        Apps = apps.sorted()
    }

    var valid: Bool {
        Version == 1 && UID != 0 && !Apps.isEmpty && Apps.count <= 64 &&
        Set(Apps).count == Apps.count && Apps.allSatisfy {
            $0.hasPrefix("/") && $0.hasSuffix(".app") && $0.utf8.count <= 4096 &&
            $0.rangeOfCharacter(from: .controlCharacters) == nil &&
            !$0.contains("//") && !$0.contains("/../") && !$0.contains("/./")
        }
    }

    func contains(uid: UInt32, executable: String) -> Bool {
        uid == UID && Apps.contains { executable == $0 || executable.hasPrefix($0 + "/") }
    }
    enum Decision: Equatable { case allow, inspect, deny }
    struct Identity {
        let uid: UInt32
        let path: String?
    }

    func classify(source: Identity?, process: Identity?) -> Decision {
        // A missing token is distinct from a known user whose path couldn't
        // be resolved. Do not silently downgrade a failed lookup to "allow".
        for case let identity? in [source,process] where identity.uid == UID {
            guard let path = identity.path else { return .deny }
            if contains(uid: identity.uid, executable: path) { return .inspect }
        }
        return .allow
    }

    static func decode(_ data: Data) -> GuardPolicy? {
        guard let value = try? JSONDecoder().decode(Self.self, from: data), value.valid else { return nil }
        return value
    }

    static func marker(_ data: Data) -> Data {
        Data([0xfd, 0x74, 0x6f, 0x72, 0x67, 0x55] + SHA256.hash(data: data).prefix(10))
    }
}

// One policy lives in macOS preferences, independently of any tray, profile or CLI process.
struct GuardSnapshot: Codable {
    let Enabled: Bool
    let Policy: Data?
    var revision: String {
        (Enabled ? "1" : "0") + (Policy ?? Data()).base64EncodedString()
    }
    var apps: [String] {
        guard let raw = Policy else { return [] }
        return GuardPolicy.decode(raw)?.Apps ?? []
    }
}
struct GuardEdit: Codable {
    let previous: String
    let apps: [String]
}

struct GuardLink {
    let name: String
    let addresses: Set<Data>
    static let v4 = Data([198,18,0,1])
    static let v6 = Data([0xfd,0x74,0x6f,0x72,0x65,0,0,0,0,0,0,0,0,0,0,1])

    private func carries(_ marker: Data) -> Bool {
        name.hasPrefix("utun") && addresses.contains(marker) &&
            addresses.contains(Self.v4) && addresses.contains(Self.v6)
    }

    func matches(_ marker: Data, local: Data) -> Bool {
        carries(marker) && (local == Self.v4 || local == Self.v6 || local == marker)
    }

    // macOS may not assign a socket source until connect. Deferral is
    // permitted only at creation, never at the outbound data verdict.
    static func canInspect(_ links: [Self], marker: Data, local: Data?) -> Bool {
        guard let local else { return links.contains { $0.carries(marker) } }
        return links.contains { $0.matches(marker,local:local) }
    }

    static func canSend(_ links: [Self], marker: Data, local: Data?) -> Bool {
        guard let local else { return false }
        return links.contains { $0.matches(marker,local:local) }
    }
}
