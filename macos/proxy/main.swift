import Darwin
import Foundation

struct HelperResult: Encodable {
    let status: String
    let pending: Bool
    var changed = 0
    var conflicts = 0
    let message: String
    var port: Int? = nil

    var exitCode: Int32 {
        switch status {
        case "conflict": return 2
        case "error": return 1
        default: return 0
        }
    }
}

private enum Command {
    case apply(Int, String?)
    case restore(String?)
    case status

    init(_ arguments: ArraySlice<String>) throws {
        let args = Array(arguments)
        switch args.first ?? "" {
        case "apply" where args.count == 2 || args.count == 3:
            if let port = Int(args[1]), (1...65535).contains(port) {
                self = .apply(port, try Self.owner(args.count == 3 ? args[2] : nil))
                return
            }
        case "restore", "recover":
            if args.count <= 2 {
                self = .restore(try Self.owner(args.count == 2 ? args[1] : nil))
                return
            }
        case "status" where args.count == 1:
            self = .status
            return
        default: break
        }
        throw HelperFailure("Usage: oretrace-macos-proxy apply PORT [OWNER] | restore [OWNER] | recover [OWNER] | status")
    }

    private static func owner(_ value: String?) throws -> String? {
        guard let value else { return nil }
        guard validOwner(value) else { throw HelperFailure("Session owner must contain 32 hexadecimal characters") }
        return value.lowercased()
    }
}

private func execute(_ arguments: ArraySlice<String>) -> HelperResult {
    var store: JournalStore?
    do {
        let command = try Command(arguments)
        if case .apply = command {
            store = try JournalStore.open(create: true)
        } else {
            store = try JournalStore.open(create: false)
        }
        guard let store else {
            return HelperResult(status: "idle", pending: false, message: "No system proxy recovery journal")
        }

        switch command {
        case let .apply(port, owner):
            return try store.withLock { try applyProxy(store: store, port: port, owner: owner) }
        case let .restore(owner):
            return try store.withLock { try restoreProxy(store: store, owner: owner) }
        case .status:
            if let journal = try store.read() {
                return HelperResult(status: "pending", pending: true, message: "System proxy recovery journal present", port: journal.port)
            }
            return HelperResult(status: "idle", pending: false, message: "No system proxy recovery journal")
        }
    } catch let failure as HelperFailure {
        return HelperResult(status: failure.conflicts > 0 ? "conflict" : "error", pending: store?.mayHaveJournal ?? false,
                            conflicts: failure.conflicts, message: failure.message)
    } catch {
        return HelperResult(status: "error", pending: store?.mayHaveJournal ?? false, message: "Could not manage macOS SOCKS5 preferences")
    }
}

let result = execute(CommandLine.arguments.dropFirst())
if let data = try? JSONEncoder().encode(result), let text = String(data: data, encoding: .utf8) {
    print(text)
    exit(result.exitCode)
}
print("{\"status\":\"error\",\"pending\":true,\"changed\":0,\"conflicts\":0,\"message\":\"Could not encode helper result\"}")
exit(1)
