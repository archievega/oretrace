import Darwin
import Foundation

struct HelperFailure: Error {
    let message: String
    let conflicts: Int

    init(_ message: String, conflicts: Int = 0) {
        self.message = message
        self.conflicts = conflicts
    }
}

struct SOCKSFields: Codable, Equatable {
    var enable: Int?
    var host: String?
    var port: Int?

    static func oretrace(port: Int) -> SOCKSFields {
        SOCKSFields(enable: 1, host: "127.0.0.1", port: port)
    }
}

struct ProxyJournal: Codable {
    struct Entry: Codable {
        let serviceID: String
        let original: SOCKSFields
    }

    let version: Int
    let owner: String?
    let locationID: String
    let port: Int
    let entries: [Entry]
    var restoreNeedsApply: Bool

    var isValid: Bool {
        guard version == 1, !locationID.isEmpty, (1...65535).contains(port),
              !entries.isEmpty, entries.count <= 256,
              owner.map({ validOwner($0) }) ?? true,
              Set(entries.map(\.serviceID)).count == entries.count else { return false }
        return entries.allSatisfy {
            !$0.serviceID.isEmpty && ($0.original.enable ?? 0) == 0
        }
    }
}

func validOwner(_ value: String) -> Bool {
    value.utf8.count == 32 && value.utf8.allSatisfy {
        (48...57).contains($0) || (65...70).contains($0) || (97...102).contains($0)
    }
}

final class JournalStore {
    private static let directoryName = ".oretrace-session-locks"
    private static let journalName = "macos-proxy-recovery.plist"
    private static let lockName = "macos-proxy-journal.lock"
    private static let maxBytes = 1 << 20
    private let directory: Int32

    private init(directory: Int32) {
        self.directory = directory
    }

    deinit { _ = Darwin.close(directory) }

    static func open(create: Bool) throws -> JournalStore? {
        guard let account = getpwuid(geteuid()), let home = account.pointee.pw_dir,
              let homePath = String(validatingUTF8: home), homePath.hasPrefix("/") else {
            throw HelperFailure("Could not find the account home directory")
        }
        let accountDirectory = Darwin.open(homePath, O_RDONLY | O_DIRECTORY | O_CLOEXEC)
        guard accountDirectory >= 0 else { throw HelperFailure("Could not open the account home directory") }
        defer { _ = Darwin.close(accountDirectory) }

        if create, mkdirat(accountDirectory, directoryName, 0o700) != 0, errno != EEXIST {
            throw HelperFailure("Could not create the private proxy recovery directory")
        }
        let directory = Darwin.openat(accountDirectory, directoryName, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC)
        if directory < 0, errno == ENOENT, !create { return nil }
        guard directory >= 0 else { throw HelperFailure("Could not open the private proxy recovery directory") }
        let store = JournalStore(directory: directory)
        var metadata = stat()
        guard fstat(directory, &metadata) == 0, metadata.st_uid == geteuid(),
              metadata.st_mode & 0o7777 == 0o700 else {
            throw HelperFailure("Proxy recovery directory must be owned by this account with permissions 0700")
        }
        if create { try syncDirectory(accountDirectory) }
        return store
    }

    var mayHaveJournal: Bool {
        var metadata = stat()
        return fstatat(directory, Self.journalName, &metadata, AT_SYMLINK_NOFOLLOW) == 0 || errno != ENOENT
    }

    func withLock<T>(_ body: () throws -> T) throws -> T {
        let fd = Darwin.openat(directory, Self.lockName, O_CREAT | O_RDWR | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK, 0o600)
        guard fd >= 0 else { throw HelperFailure("Could not open the proxy recovery lock") }
        defer { _ = Darwin.close(fd) }
        try checkPrivateFile(fd)
        guard flock(fd, LOCK_EX | LOCK_NB) == 0 else {
            throw HelperFailure("Another Oretrace system proxy command holds the recovery lock")
        }
        return try body()
    }

    func read() throws -> ProxyJournal? {
        let fd = Darwin.openat(directory, Self.journalName, O_RDONLY | O_NOFOLLOW | O_CLOEXEC | O_NONBLOCK)
        if fd < 0, errno == ENOENT { return nil }
        guard fd >= 0 else { throw HelperFailure("Could not open the proxy recovery journal") }
        defer { _ = Darwin.close(fd) }
        try checkPrivateFile(fd)
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: false)
        let data: Data
        do { data = try handle.read(upToCount: Self.maxBytes + 1) ?? Data() }
        catch { throw HelperFailure("Could not read the proxy recovery journal") }
        guard data.count <= Self.maxBytes,
              let journal = try? PropertyListDecoder().decode(ProxyJournal.self, from: data), journal.isValid else {
            throw HelperFailure("Proxy recovery journal is invalid and requires manual review")
        }
        return journal
    }

    func write(_ journal: ProxyJournal, create: Bool) throws {
        let encoder = PropertyListEncoder()
        encoder.outputFormat = .binary
        guard journal.isValid, let data = try? encoder.encode(journal), data.count <= Self.maxBytes else {
            throw HelperFailure("Could not encode the proxy recovery journal")
        }
        let temp = ".macos-proxy-\(UUID().uuidString)"
        let fd = Darwin.openat(directory, temp, O_CREAT | O_EXCL | O_WRONLY | O_NOFOLLOW | O_CLOEXEC, 0o600)
        guard fd >= 0 else { throw HelperFailure("Could not create a temporary proxy recovery journal") }
        defer {
            _ = Darwin.close(fd)
            _ = unlinkat(directory, temp, 0)
        }

        try checkPrivateFile(fd)
        do { try FileHandle(fileDescriptor: fd, closeOnDealloc: false).write(contentsOf: data) }
        catch { throw HelperFailure("Could not write the proxy recovery journal") }
        guard fsync(fd) == 0 else { throw HelperFailure("Could not sync the proxy recovery journal") }

        // An exclusive rename leaves any prior recovery record intact, even
        // if it appeared outside our lock. Replacements update only the phase.
        let renamed = create
            ? renameatx_np(directory, temp, directory, Self.journalName, UInt32(RENAME_EXCL))
            : renameat(directory, temp, directory, Self.journalName)
        guard renamed == 0 else {
            if create, errno == EEXIST {
                throw HelperFailure("A previous system proxy journal requires explicit recovery", conflicts: 1)
            }
            throw HelperFailure("Could not publish the proxy recovery journal")
        }
        try Self.syncDirectory(directory)
        // Flush the staged contents and the directory update before the
        // caller can make a durable change to system preferences.
        guard fcntl(fd, F_FULLFSYNC) == 0 else { throw HelperFailure("Could not durably sync the proxy recovery journal") }
    }

    func clear() throws {
        guard unlinkat(directory, Self.journalName, 0) == 0 || errno == ENOENT else {
            throw HelperFailure("Could not remove the restored proxy recovery journal")
        }
        try Self.syncDirectory(directory)
    }

    private static func syncDirectory(_ fd: Int32) throws {
        guard fsync(fd) == 0 else { throw HelperFailure("Could not sync the proxy recovery directory") }
    }

    private func checkPrivateFile(_ fd: Int32) throws {
        var metadata = stat()
        guard fstat(fd, &metadata) == 0, metadata.st_uid == geteuid(),
              metadata.st_mode & mode_t(S_IFMT) == mode_t(S_IFREG),
              metadata.st_mode & 0o7777 == 0o600, metadata.st_nlink == 1 else {
            throw HelperFailure("Proxy recovery files must be owned by this account with permissions 0600")
        }
    }
}
