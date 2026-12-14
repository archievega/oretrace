import AppKit
import SwiftUI

struct Server: Decodable, Identifiable, Equatable {
    let ID, Name, Group, Endpoint: String
    var id: String { self.ID }
}

struct Library: Decodable {
    let Servers: [Server]
    let Favorites, Recent: [String]?
    let Notice: String

    func select(_ scope: Scope, group: String, query: String) -> [Server] {
        let terms = query.split(whereSeparator: \.isWhitespace).map(String.init)
        var rows = Servers
        if scope != .all {
            let ids = (scope == .recent ? Recent : Favorites) ?? []
            let lookup = Dictionary(Servers.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
            rows = ids.compactMap { lookup[$0] }
        }
        return rows.filter { server in
            guard group.isEmpty || server.Group == group else { return false }
            return terms.allSatisfy { term in
                [server.Name, server.Group, server.Endpoint].contains { $0.localizedStandardContains(term) }
            }
        }
    }

    var last: Server? {
        guard let id = Recent?.first else { return nil }
        return Servers.first { $0.id == id }
    }
}

struct Update: Decodable {
    let Label, Name, ID, Detail, Next: String
    let Running, Verified, Problem, Open, ShowPanel: Bool
    let Since, ResumeAt: Int
    let Library: Library?

    var paused: Bool { !Running && ResumeAt > 0 }
    // The menu can update independently of the installed Go client.
    var ping: String? {
        guard Verified, let match = Detail.wholeMatch(of: #/(?:HTTP [1-5][0-9]{2} · )?([0-9]+ ms)/#) else { return nil }
        return String(match.1)
    }
    var summary: String { Name.isEmpty ? Label : "\(Label) · \(Name)" }
}

struct Command: Encodable {
    let Action, ID: String
    let Minutes: Int
    var WiFi: WiFiRequest? = nil
    var Policy: SplitPolicy? = nil
    var Revision: String? = nil
}

final class MenuState: ObservableObject {
    let split = SplitEditor()
    let guardEditor = GuardEditor()
    var pickApplication: (@escaping (String) -> Void) -> Void = { _ in }
    @Published var status: Update?
    @Published var library = Library(Servers: [], Favorites: [], Recent: [], Notice: "")
    @Published var launchError = false
    @Published var quitting = false
    var open: () -> Void = {}
    var close: () -> Void = {}
    var login: () -> Void = {}
    var submit: (Command) -> Void = { command in
        guard var data = try? JSONEncoder().encode(command) else { return }
        data.append(10)
        FileHandle.standardOutput.write(data)
    }

    func apply(_ update: Update) {
        if let library = update.Library { self.library = library }
        status = update
    }

    func send(_ action: String, _ id: String = "", minutes: Int = 0) {
        guard !quitting else { return }
        if action == "quit" { quitting = true }
        submit(Command(Action: action, ID: id, Minutes: minutes))
    }
}

final class MenuBar: NSObject, NSApplicationDelegate, NSPopoverDelegate {
    private var item: NSStatusItem!
    private var windowApp: NSRunningApplication?
    private var opening = false
    private let state = MenuState()
    private let panel = NSPopover()
    private let wifi = WiFiLogin()
    private var asleep = false

    func applicationDidFinishLaunching(_ notification: Notification) {
        item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        if let button = item.button {
            button.target = self
            button.action = #selector(togglePanel)
            button.sendAction(on: [.leftMouseUp, .rightMouseUp])
        }
        panel.behavior = .transient
        panel.animates = false
        panel.delegate = self
        state.close = { [weak self] in self?.panel.performClose(nil) }
        state.open = { [weak self] in self?.openTerminal() }
        state.pickApplication = { [weak self] selected in
            guard let self, let window = self.panel.contentViewController?.view.window else { return }
            let picker = NSOpenPanel()
            picker.directoryURL = URL(fileURLWithPath: "/Applications")
            picker.allowedContentTypes = [.applicationBundle]
            picker.allowsMultipleSelection = false
            self.panel.behavior = .applicationDefined
            picker.beginSheetModal(for: window) { response in
                self.panel.behavior = .transient
                if response == .OK, let url = picker.url { selected(url.path) }
            }
        }
        wifi.start = { [weak self] request in
            self?.state.submit(Command(Action: "wifi", ID: "", Minutes: 0, WiFi: request))
        }
        wifi.stop = { [weak self] id in self?.state.send("wifi-stop", id) }
        state.login = { [weak self] in
            self?.state.close()
            self?.wifi.check(manual: true)
        }
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(willSleep),
            name: NSWorkspace.willSleepNotification, object: nil)
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(wake),
            name: NSWorkspace.didWakeNotification, object: nil)
        draw()
        DispatchQueue.global(qos: .userInitiated).async {
            let decoder = JSONDecoder()
            while let line = readLine() {
                let data = Data(line.utf8)
                guard let update = try? decoder.decode(Update.self, from: data) else {
                    if let split = try? decoder.decode(SplitReply.self, from: data) {
                        DispatchQueue.main.async { self.state.split.receive(split) }
                        continue
                    }
                    if let reply = try? decoder.decode(WiFiReply.self, from: data) {
                        DispatchQueue.main.async {
                            if self.asleep { return }
                            if reply.Result == "network" {
                                self.wifi.networkChanged(running: self.state.status?.Running == true)
                            } else {
                                self.wifi.receive(reply)
                            }
                        }
                    }
                    continue
                }
                DispatchQueue.main.async {
                    let old = self.state.status
                    self.state.apply(update)
                    if !self.asleep && update.Running &&
                        (old?.Running != true || (update.Problem && old?.Problem != true)) {
                        self.wifi.check()
                    }
                    if !update.Running && !update.Problem && old?.Running == true { self.wifi.reset() }
                    self.draw()
                    if update.Open { self.openTerminal() }
                    if update.ShowPanel { self.showPanel() }
                }
            }
            DispatchQueue.main.async { NSApp.terminate(nil) }
        }
    }

    @objc private func willSleep() {
        asleep = true
        wifi.reset()
        state.send("sleep")
    }
    @objc private func wake() {
        asleep = false
        state.send("wake")
        if state.status?.Running == true { wifi.check() }
    }

    private func draw() {
        let symbol: String
        let current = state.status
        if current?.paused == true { symbol = "pause.circle" }
        else if current?.Problem == true { symbol = "exclamationmark.shield.fill" }
        else if current?.Verified == true { symbol = "checkmark.shield.fill" }
        else if current?.Running == true { symbol = "shield.lefthalf.filled" }
        else { symbol = "shield" }
        let button = item.button
        button?.toolTip = "Oretrace · \(current?.summary ?? "Starting…")"
        button?.image = NSImage(systemSymbolName: symbol, accessibilityDescription: button?.toolTip)
        button?.title = button?.image == nil ? "O" : ""
    }

    @objc private func togglePanel() {
        guard !state.quitting else { return }
        if panel.isShown { panel.performClose(nil); return }
        showPanel()
    }

    private func showPanel() {
        guard !state.quitting, let button = item.button else { return }
        state.send("library")
        if panel.isShown { return }
        let available = button.window?.screen?.visibleFrame.height ?? 700
        let view = TrayPanel(model: state, height: min(558, max(370, available - 42)))
        panel.contentViewController = NSHostingController(rootView: view)
        panel.appearance = NSAppearance(named: .darkAqua)
        NSApp.activate(ignoringOtherApps: true)
        panel.show(relativeTo: button.bounds, of: button, preferredEdge: .minY)
        panel.contentViewController?.view.window?.makeKey()
    }

    func popoverDidClose(_ notification: Notification) {
        // Release the animation and search state when the panel is hidden.
        panel.contentViewController = nil
    }

    private func openTerminal() {
        guard !opening, !state.quitting else { return }
        state.close()
        if let app = windowApp, !app.isTerminated {
            app.unhide()
            if app.activate(options: [.activateAllWindows]) { return }
        }
        let workspace = NSWorkspace.shared
        guard let url = workspace.urlForApplication(withBundleIdentifier: "com.mitchellh.ghostty") else {
            state.launchError = true
            NSSound.beep()
            return
        }
        let args = CommandLine.arguments
        let config = NSWorkspace.OpenConfiguration()
        config.createsNewApplicationInstance = true
        config.activates = true
        config.arguments = ["--window-save-state=never", "-e", args[1], "--config-dir", args[2], "--xray", args[3], "tray", "attach"]
        opening = true
        workspace.openApplication(at: url, configuration: config) { app, error in
            DispatchQueue.main.async {
                self.opening = false
                self.windowApp = app
                self.state.launchError = error != nil
                if error != nil { NSSound.beep() }
            }
        }
    }
}

#if PANEL_TEST
runPanelTests()
#else
guard CommandLine.arguments.count == 4 else { exit(2) }
let app = NSApplication.shared
let delegate = MenuBar()
app.setActivationPolicy(.accessory)
app.delegate = delegate
app.run()
#endif
