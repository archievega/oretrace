import AppKit
import Darwin
import NetworkExtension
import SystemExtensions

private enum Problem: String, Error {
    case unavailable, conflict, invalid, busy, cancelled, approval, foreign, changed, upgrade
}

@main
@MainActor
struct GuardHost {
    static var providerID: String { (Bundle.main.bundleIdentifier ?? "") + ".filter" }

    static func main() async {
        do {
            guard getuid() != 0, Bundle.main.bundleIdentifier != nil,
                  Bundle.main.object(forInfoDictionaryKey:"OretraceGuardDistribution") as? Bool == true,
                  CommandLine.arguments.count == 2 else { throw Problem.invalid }
            let result: GuardSnapshot
            switch CommandLine.arguments[1] {
            case "status": result = try await status()
            case "apply":
                let data = FileHandle.standardInput.readDataToEndOfFile()
                guard data.count <= 1024*1024,
                      let edit = try? JSONDecoder().decode(GuardEdit.self, from: data)
                else { throw Problem.invalid }
                result = try await apply(edit)
            default: throw Problem.invalid
            }
            FileHandle.standardOutput.write(try JSONEncoder().encode(result))
        } catch {
            let code = (error as? Problem) ?? .approval
            FileHandle.standardError.write(Data((code.rawValue + "\n").utf8))
            exit(1)
        }
    }

    private static func status() async throws -> GuardSnapshot {
        let manager = NEFilterManager.shared()
        try await manager.loadFromPreferences()
        guard let config = manager.providerConfiguration else {
            guard !manager.isEnabled else { throw Problem.foreign }
            return GuardSnapshot(Enabled:false, Policy:nil)
        }
        guard config.filterDataProviderBundleIdentifier == providerID,
              config.filterSockets, !config.filterPackets,
              let data = config.vendorConfiguration?["policy"] as? Data,
              let policy = GuardPolicy.decode(data), policy.UID == getuid()
        else { throw Problem.foreign }
        return GuardSnapshot(Enabled:manager.isEnabled, Policy:data)
    }

    // Same nonblocking lease as Go. A save cannot replace a live TUN's policy.
    private static func acquire() throws -> Int32 {
        let directory = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".oretrace-session-locks")
        if mkdir(directory.path,0700) != 0 && errno != EEXIST { throw Problem.unavailable }
        let root = open(directory.path, O_RDONLY | O_CLOEXEC | O_DIRECTORY | O_NOFOLLOW)
        guard root >= 0 else { throw Problem.unavailable }
        defer { close(root) }
        var st = stat()
        guard fstat(root,&st) == 0, st.st_uid == getuid(), st.st_mode & 0o7777 == 0o700 else { throw Problem.unavailable }
        let fd = openat(root,"macos-network-mode.lock",O_CREAT | O_RDWR | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK,0o600)
        guard fd >= 0 else { throw Problem.unavailable }
        guard fstat(fd,&st) == 0, st.st_uid == getuid(), st.st_mode & 0o7777 == 0o600,
              st.st_mode & S_IFMT == S_IFREG, st.st_nlink == 1, flock(fd,LOCK_EX | LOCK_NB) == 0
        else { close(fd); throw Problem.busy }
        return fd
    }

    private static func apply(_ edit: GuardEdit) async throws -> GuardSnapshot {
        // Never hold the network lease while a user is reading an alert
        // or macOS waits for system extension approval.
        close(try acquire())
        let old = try await status()
        guard old.revision == edit.previous else { throw Problem.conflict }
        let requested = GuardPolicy(uid:getuid(),apps:edit.apps)
        let enable = !requested.Apps.isEmpty
        guard !enable || requested.valid else { throw Problem.invalid }
        if enable {
            let check = Process()
            check.executableURL = FileManager.default.homeDirectoryForCurrentUser
                .appendingPathComponent(".local/libexec/oretrace/oretrace")
            check.arguments = ["internal-guard-ready"]
            check.standardInput = FileHandle.nullDevice
            check.standardOutput = FileHandle.nullDevice
            check.standardError = FileHandle.nullDevice
            do { try check.run() } catch { throw Problem.upgrade }
            check.waitUntilExit()
            guard check.terminationStatus == 0 else { throw Problem.upgrade }
        }
        for path in requested.Apps {
            let url = URL(fileURLWithPath:path).resolvingSymlinksInPath()
            guard url.path == path, let executable = Bundle(url:url)?.executableURL,
                  executable.resolvingSymlinksInPath().path.hasPrefix(path + "/"),
                  FileManager.default.isExecutableFile(atPath:executable.path),
                  path != Bundle.main.bundlePath else { throw Problem.invalid }
        }
        NSApplication.shared.setActivationPolicy(.accessory)
        NSApp.activate(ignoringOtherApps:true)
        let alert = NSAlert()
        alert.messageText = enable ? "Change VPN Only for \(requested.Apps.count) apps?" : "Turn off VPN Only?"
        let removed = old.apps.filter { !requested.Apps.contains($0) }
        alert.informativeText = (enable
            ? "Selected apps require Oretrace TUN even after the menu quits. Direct split rules will be suspended. Restart these apps after approval.\n\n" + requested.Apps.joined(separator:"\n")
            : "These apps may connect directly without Oretrace.") +
            (removed.isEmpty ? "" : "\n\nProtection removed:\n" + removed.joined(separator:"\n"))
        alert.addButton(withTitle:"Cancel")
        alert.addButton(withTitle:enable ? "Apply VPN Only" : "Turn Off")
        guard alert.runModal() == .alertSecondButtonReturn else { throw Problem.cancelled }
        if enable && !old.Enabled {
            let activation = TunnelActivation()
            defer { withExtendedLifetime(activation) {} }
            try await activation.activate(providerID:providerID)
        }
        let lease = try acquire()
        defer { close(lease) }
        guard try await status().revision == old.revision else { throw Problem.conflict }
        let manager = NEFilterManager.shared()
        var bytes = old.Policy
        if enable {
            let config = NEFilterProviderConfiguration()
            config.filterSockets = true
            config.filterDataProviderBundleIdentifier = providerID
            let data = try JSONEncoder().encode(requested)
            config.vendorConfiguration = ["policy":data]
            config.organization = "Oretrace"
            manager.providerConfiguration = config
            manager.localizedDescription = "Oretrace VPN Only"
            bytes = data
        }
        manager.isEnabled = enable
        try await manager.saveToPreferences()
        let current = try await status()
        guard current.Enabled == enable, !enable || current.Policy == bytes else { throw Problem.changed }
        return current
    }
}
