import CoreFoundation
import Foundation
import Security
import SystemConfiguration

private let proxyProtocol = kSCNetworkProtocolTypeProxies
private let enableKey = kSCPropNetProxiesSOCKSEnable as String
private let hostKey = kSCPropNetProxiesSOCKSProxy as String
private let portKey = kSCPropNetProxiesSOCKSPort as String
private let supportedFlags = [
    enableKey, "HTTPEnable", "HTTPSEnable", "ProxyAutoConfigEnable", "ProxyAutoDiscoveryEnable",
    "FTPEnable", "GopherEnable", "RTSPEnable",
]

// Used only with the journal lock already held. Preferences are locked across
// discovery, staging, commit and apply, so configd serializes preference writers.
private func withPreferences<T>(_ body: (SCPreferences) throws -> T) throws -> T {
    var authorization: AuthorizationRef?
    let status = AuthorizationCreate(nil, nil, [], &authorization)
    guard status == errAuthorizationSuccess, let authorization else {
        throw HelperFailure("Could not create macOS authorization session (status \(status))")
    }
    defer { _ = AuthorizationFree(authorization, []) }
    guard let prefs = SCPreferencesCreateWithAuthorization(nil, "Oretrace" as CFString, nil, authorization) else {
        throw configurationError("open macOS network preferences")
    }
    guard SCPreferencesLock(prefs, false) else { throw configurationError("lock macOS network preferences") }
    defer { _ = SCPreferencesUnlock(prefs) }
    SCPreferencesSynchronize(prefs)
    return try body(prefs)
}

private func configurationError(_ action: String) -> HelperFailure {
    HelperFailure("Could not \(action) (SystemConfiguration status \(SCError()))")
}

private func services(in location: SCNetworkSet) throws -> [SCNetworkService] {
    guard let items = SCNetworkSetCopyServices(location) as? [SCNetworkService] else {
        throw configurationError("read network services in the macOS location")
    }
    return items
}

private func isNativeLANService(_ service: SCNetworkService) -> Bool {
    guard let interface = SCNetworkServiceGetInterface(service),
          let type = SCNetworkInterfaceGetInterfaceType(interface),
          CFEqual(type, kSCNetworkInterfaceTypeEthernet) || CFEqual(type, kSCNetworkInterfaceTypeIEEE80211),
          SCNetworkInterfaceGetInterface(interface) == nil,
          let bsdName = SCNetworkInterfaceGetBSDName(interface) else { return false }

    // macOS exposes native Wi-Fi and Ethernet devices as en0, en1, etc.
    let name = bsdName as String
    let unit = name.utf8.dropFirst(2)
    return name.hasPrefix("en") && !unit.isEmpty && unit.allSatisfy { (48...57).contains($0) }
}

private func values(of proxy: SCNetworkProtocol) throws -> [String: Any] {
    guard let configuration = SCNetworkProtocolGetConfiguration(proxy) else { return [:] }
    guard let config = configuration as? [String: Any] else {
        throw HelperFailure("A system proxy configuration has an unsupported value type")
    }
    return config
}

private func readNumber(_ config: [String: Any], _ key: String) throws -> Int? {
    guard let entry = config[key] else { return nil }
    guard let number = entry as? NSNumber, CFGetTypeID(number) == CFNumberGetTypeID(),
          let value = Int(exactly: number.doubleValue) else {
        throw HelperFailure("A system proxy configuration has an unsupported numeric value")
    }
    return value
}

private func socksFields(_ config: [String: Any]) throws -> SOCKSFields {
    let host: String?
    if let value = config[hostKey] {
        guard let text = value as? String else {
            throw HelperFailure("A SOCKS5 configuration has an unsupported host value")
        }
        host = text
    } else {
        host = nil
    }
    return try SOCKSFields(enable: readNumber(config, enableKey), host: host, port: readNumber(config, portKey))
}

private func hasEnabledProxy(_ config: [String: Any]) throws -> Bool {
    try supportedFlags.contains { try (readNumber(config, $0) ?? 0) != 0 }
}

private func writeSOCKS(_ fields: SOCKSFields, to proxy: SCNetworkProtocol, config: [String: Any]) throws {
    var updated = config
    updated[enableKey] = fields.enable.map { NSNumber(value: $0) }
    updated[hostKey] = fields.host
    updated[portKey] = fields.port.map { NSNumber(value: $0) }
    guard SCNetworkProtocolSetConfiguration(proxy, updated as CFDictionary) else {
        throw configurationError("stage macOS SOCKS5 preferences")
    }
}

func applyProxy(store: JournalStore, port: Int, owner: String?) throws -> HelperResult {
    if store.mayHaveJournal {
        throw HelperFailure("A previous system proxy journal requires explicit recovery", conflicts: 1)
    }

    let result = try withPreferences { prefs in
        // Managed or scoped settings may already have published a global
        // proxy outside the preferences of the selected network services.
        if let current = SCDynamicStoreCopyProxies(nil) as? [String: Any], try hasEnabledProxy(current) {
            throw HelperFailure("macOS already reports an active proxy, PAC or discovery", conflicts: 1)
        }
        guard let location = SCNetworkSetCopyCurrent(prefs), let id = SCNetworkSetGetSetID(location) else {
            throw configurationError("identify the active network location")
        }
        var entries: [ProxyJournal.Entry] = []
        var targets: [(SCNetworkProtocol, [String: Any])] = []
        var conflicts = 0
        for service in try services(in: location) where SCNetworkServiceGetEnabled(service) && isNativeLANService(service) {
            guard let serviceID = SCNetworkServiceGetServiceID(service),
                  let proxy = SCNetworkServiceCopyProtocol(service, proxyProtocol),
                  SCNetworkProtocolGetEnabled(proxy) else {
                conflicts += 1
                continue
            }
            let config = try values(of: proxy)
            if try hasEnabledProxy(config) {
                conflicts += 1
                continue
            }
            entries.append(try ProxyJournal.Entry(serviceID: serviceID as String, original: socksFields(config)))
            targets.append((proxy, config))
        }
        guard conflicts == 0 else {
            throw HelperFailure("An enabled Wi-Fi or Ethernet service has an active proxy, PAC or discovery, or it lacks an enabled proxy protocol", conflicts: conflicts)
        }
        guard !entries.isEmpty else {
            throw HelperFailure("The current network location has no enabled Wi-Fi or Ethernet services")
        }

        let journal = ProxyJournal(version: 1, owner: owner, locationID: id as String, port: port, entries: entries, restoreNeedsApply: false)
        try store.write(journal, create: true)
        for (proxy, config) in targets {
            try writeSOCKS(.oretrace(port: port), to: proxy, config: config)
        }
        guard SCPreferencesCommitChanges(prefs) else { throw configurationError("commit macOS SOCKS5 preferences") }
        guard SCPreferencesApplyChanges(prefs) else { throw configurationError("apply committed macOS SOCKS5 preferences") }
        return HelperResult(status: "applied", pending: true, changed: targets.count,
                            message: "macOS system SOCKS5 enabled", port: port)
    }
    // Applying preferences is asynchronous. Release the preferences lock
    // before waiting for the effective system proxy on the active network.
    let deadline = ProcessInfo.processInfo.systemUptime + 5
    repeat {
        if let current = SCDynamicStoreCopyProxies(nil) as? [String: Any],
           try socksFields(current) == .oretrace(port: port) {
            return result
        }
        Thread.sleep(forTimeInterval: 0.1)
    } while ProcessInfo.processInfo.systemUptime < deadline
    // Keep the journal pending so the session owner rolls back the edit.
    throw HelperFailure("macOS did not activate Oretrace SOCKS5 on the current network")
}

func restoreProxy(store: JournalStore, owner: String?) throws -> HelperResult {
    guard var journal = try store.read() else {
        return HelperResult(status: "idle", pending: false, message: "No system proxy recovery journal")
    }
    if let owner, owner != journal.owner {
        throw HelperFailure("The system proxy journal belongs to a different session", conflicts: 1)
    }

    return try withPreferences { prefs in
        guard let location = SCNetworkSetCopy(prefs, journal.locationID as CFString) else {
            throw HelperFailure("The original network location is missing", conflicts: journal.entries.count)
        }
        var indexed: [String: SCNetworkService] = [:]
        for service in try services(in: location) {
            if let serviceID = SCNetworkServiceGetServiceID(service) {
                indexed[serviceID as String] = service
            }
        }

        let owned = SOCKSFields.oretrace(port: journal.port)
        var changed = 0
        var conflicts = 0
        for entry in journal.entries {
            guard let service = indexed[entry.serviceID],
                  let proxy = SCNetworkServiceCopyProtocol(service, proxyProtocol),
                  SCNetworkProtocolGetEnabled(proxy),
                  let config = try? values(of: proxy), let current = try? socksFields(config) else {
                conflicts += 1
                continue
            }
            if current == entry.original { continue }
            guard current == owned else {
                conflicts += 1
                continue
            }
            try writeSOCKS(entry.original, to: proxy, config: config)
            changed += 1
        }

        if changed != 0 {
            if !journal.restoreNeedsApply {
                journal.restoreNeedsApply = true
                try store.write(journal, create: false)
            }
            guard SCPreferencesCommitChanges(prefs) else { throw configurationError("commit restored macOS proxy preferences") }
        }
        // A prior restore might have committed and then stopped before apply.
        // Retry apply even when the persistent record already matches the baseline.
        if journal.restoreNeedsApply {
            guard SCPreferencesApplyChanges(prefs) else { throw configurationError("apply restored macOS proxy preferences") }
        }
        if conflicts != 0 {
            if journal.restoreNeedsApply {
                journal.restoreNeedsApply = false
                try store.write(journal, create: false)
            }
            return HelperResult(status: "conflict", pending: true, changed: changed, conflicts: conflicts,
                                message: "Some original network services or SOCKS5 settings changed. Their settings and the recovery journal were kept")
        }
        try store.clear()
        let message = journal.restoreNeedsApply ? "Original SOCKS5 preferences saved and apply requested"
            : "Saved SOCKS5 preferences already match the original values"
        return HelperResult(status: "restored", pending: false, changed: changed, message: message)
    }
}
