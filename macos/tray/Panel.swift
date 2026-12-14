import SwiftUI

enum Scope: String, CaseIterable {
    case all = "All", favorites = "Favorites", recent = "Recent"
}

let lavender = Color(red: 0.79, green: 0.69, blue: 1)
let mint = Color(red: 0.59, green: 0.95, blue: 0.66)
let muted = Color(white: 0.70)

private struct Portal: View {
    @Environment(\.accessibilityReduceMotion) var reduceMotion
    let index: Int
    static let frames: [CGImage] = {
        let path = URL(fileURLWithPath: CommandLine.arguments[0]).deletingLastPathComponent()
            .appendingPathComponent("portal.png")
        guard let atlas = NSImage(contentsOf: path)?.cgImage(forProposedRect: nil, context: nil, hints: nil)
        else { return [] }
        // Render whole pixels at Retina resolution once, even on macOS builds
        // that interpolate a small CGImage when hosting SwiftUI in AppKit.
        return (0..<33).compactMap { i in
            guard let tile = atlas.cropping(to: CGRect(x: 0, y: i * 44, width: 54, height: 44)),
                  let context = CGContext(data: nil, width: 216, height: 176, bitsPerComponent: 8,
                      bytesPerRow: 0, space: CGColorSpaceCreateDeviceRGB(),
                      bitmapInfo: CGImageAlphaInfo.noneSkipLast.rawValue) else { return nil }
            context.interpolationQuality = .none
            context.draw(tile, in: CGRect(x: 0, y: 0, width: 216, height: 176))
            return context.makeImage()
        }
    }()

    var body: some View {
        TimelineView(.animation(minimumInterval: 0.10, paused: index == 0 || reduceMotion)) { tick in
            let offset = index == 0 || reduceMotion ? 0 : Int(tick.date.timeIntervalSince1970 * 10) % 16
            if Self.frames.count == 33 {
                Image(decorative: Self.frames[index + offset], scale: 1)
                    .interpolation(.none).resizable()
            } else {
                Image(systemName: "shield").font(.largeTitle).foregroundStyle(lavender)
            }
        }
        .frame(width: 108, height: 88)
        .clipShape(RoundedRectangle(cornerRadius: 6))
        .accessibilityHidden(true)
    }
}

private struct SessionClock: View {
    let status: Update
    var body: some View {
        TimelineView(.periodic(from: .now, by: 1)) { tick in
            let now = Int(tick.date.timeIntervalSince1970)
            let seconds = max(0, status.paused ? status.ResumeAt - now : now - status.Since)
            Text(String(format: "%02d:%02d:%02d", seconds / 3600, seconds / 60 % 60, seconds % 60))
                .monospacedDigit().accessibilityLabel(status.paused ? "Time until reconnect" : "Session time")
        }
    }
}

struct TrayPanel: View {
    @ObservedObject var model: MenuState
    let height: CGFloat
    @State private var query = ""
    @State private var group = ""
    @State private var scope = Scope.all
    @State private var cursor: String?
    @FocusState private var searching: Bool
    @State private var routing = false
    @State private var guarding = false

    private var groups: [String] {
        Set(model.library.Servers.map(\.Group)).sorted { $0.localizedStandardCompare($1) == .orderedAscending }
    }

    private var hero: some View {
        let status = model.status
        let live = status?.Verified == true
        let paused = status?.paused == true
        let running = status?.Running == true
        let issue = status?.Problem == true
        let last = model.library.last
        let name = running || paused ? status?.Name : last?.Name
        let server = running || paused ? model.library.Servers.first { $0.id == status?.ID } : last
        let color: Color = live ? mint : (paused || issue ? .orange : lavender)
        return HStack(spacing: 14) {
            Portal(index: live ? 1 : (running && !issue ? 17 : 0))
            VStack(alignment: .leading, spacing: 4) {
                HStack(spacing: 5) {
                    Image(systemName: live ? "checkmark.shield.fill" : (paused ? "pause.circle" : "shield"))
                    Text(model.quitting ? "QUITTING…" : (status?.Label ?? "Starting").uppercased())
                        .lineLimit(1).minimumScaleFactor(0.82)
                }
                .font(.system(size: 11, weight: .bold, design: .monospaced)).foregroundStyle(color)
                Text(name ?? (model.library.Servers.isEmpty ? "Add a server" : "Choose a server"))
                    .font(.system(size: 19, weight: .semibold)).lineLimit(1).truncationMode(.middle).help(name ?? "")
                if let server {
                    Text([server.Group, server.Endpoint].filter { !$0.isEmpty }.joined(separator: "  ·  "))
                        .font(.system(size: 11)).lineLimit(1).truncationMode(.middle).foregroundStyle(muted)
                }
                HStack(spacing: 7) {
                    if let s = status, paused {
                        Text("Direct · resume in").foregroundStyle(.orange)
                        SessionClock(status: s)
                    } else if let s = status, !s.Next.isEmpty {
                        Text("Checking · \(s.Next)").help(s.Next)
                    } else if let s = status, live {
                        if s.Since > 0 { SessionClock(status: s) }
                        if let ping = s.ping {
                            Text(ping).monospacedDigit()
                                .help("Ping at the last tunnel check")
                        } else if !s.Detail.isEmpty {
                            Text(s.Detail).foregroundStyle(.orange).help(s.Detail)
                        }
                    } else if let s = status, !s.Detail.isEmpty {
                        Text(s.Detail).help(s.Detail)
                    } else {
                        Text(running ? "Waiting for verification" : (last == nil ? "VPN is off" : "Last verified server"))
                    }
                }
                .lineLimit(1).minimumScaleFactor(0.83)
                .font(.system(size: 11, design: .monospaced)).foregroundStyle(muted)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    @ViewBuilder private var actions: some View {
        if let status = model.status {
            HStack(spacing: 8) {
                if status.paused {
                    action("Resume now", icon: "play.fill", primary: true) { model.send("resume", status.ID) }
                    action("Keep VPN off", icon: "xmark") { model.send("disconnect", status.ID) }
                } else if status.Running {
                    action(status.Verified ? "Disconnect" : (status.Next.isEmpty ? "Stop" : "Cancel switch"),
                           icon: "power") { model.send("disconnect", status.ID) }
                    if status.Verified {
                        Menu {
                            Text("Traffic goes directly while paused.")
                            ForEach([5, 15, 60], id: \.self) { minutes in
                                Button("VPN off for \(minutes) min") { model.send("pause", status.ID, minutes: minutes) }
                            }
                        } label: {
                            Label("Pause", systemImage: "pause.fill")
                        }
                        .menuStyle(.borderlessButton).fixedSize()
                        .padding(.horizontal, 22).frame(height: 34)
                        .background(.white.opacity(0.09), in: RoundedRectangle(cornerRadius: 7))
                    }
                } else if let last = model.library.last {
                    action("Connect to last server", icon: "bolt.fill", primary: true) { model.send("connect", last.id) }
                } else if model.library.Servers.isEmpty {
                    action("Open library in Ghostty", icon: "terminal", primary: true) { model.open() }
                } else {
                    action("Find a server", icon: "magnifyingglass", primary: true) { searching = true }
                }
            }
        }
    }

    private func action(_ label: String, icon: String, primary: Bool = false,
                        perform: @escaping () -> Void) -> some View {
        Button(action: perform) {
            Label(label, systemImage: icon)
                .font(.system(size: 13, weight: .semibold))
                .frame(maxWidth: .infinity).frame(height: 34)
                .foregroundStyle(primary ? Color.black : Color.white)
                .background(primary ? lavender : Color.white.opacity(0.10), in: RoundedRectangle(cornerRadius: 7))
                .contentShape(Rectangle())
        }.buttonStyle(.plain)
    }

    private var filters: some View {
        VStack(spacing: 10) {
            HStack(spacing: 8) {
                Image(systemName: "magnifyingglass").foregroundStyle(muted)
                TextField("Search servers, addresses, subscriptions", text: $query)
                    .textFieldStyle(.plain).focused($searching).accessibilityLabel("Search servers")
                    .onSubmit { connectFocused() }
                if !query.isEmpty {
                    Button { query = "" } label: { Image(systemName: "xmark.circle.fill") }
                        .buttonStyle(.plain).accessibilityLabel("Clear search")
                }
            }.padding(.horizontal, 10).frame(height: 32)
                .background(.black.opacity(0.29), in: RoundedRectangle(cornerRadius: 7))
                .overlay(RoundedRectangle(cornerRadius: 7).stroke(searching ? lavender : .white.opacity(0.13)))
            HStack(spacing: 8) {
                Picker("Servers", selection: $scope) {
                    ForEach(Scope.allCases, id: \.self) { Text($0.rawValue).tag($0) }
                }.pickerStyle(.segmented).labelsHidden().frame(width: 213)
                Spacer(minLength: 0)
                Menu {
                    Picker("Subscription", selection: $group) {
                        Text("All subscriptions").tag("")
                        ForEach(groups, id: \.self) { Text($0).tag($0) }
                    }
                } label: {
                    Text(group.isEmpty ? "All subscriptions" : group).lineLimit(1).truncationMode(.tail)
                }
                .menuStyle(.borderlessButton).foregroundStyle(lavender)
                .help(group.isEmpty ? "All subscriptions" : group)
            }
        }
    }

    private var results: [Server] { model.library.select(scope, group: group, query: query) }

    private func connectFocused() {
        let rows = results
        guard let row = rows.first(where: { $0.id == cursor }) ?? (rows.count == 1 ? rows.first : nil) else { return }
        model.send("connect", row.id)
    }

    private func move(_ step: Int) -> KeyPress.Result {
        let rows = results
        guard !rows.isEmpty else { return .ignored }
        let index = rows.firstIndex { $0.id == cursor } ?? (step > 0 ? -1 : rows.count)
        cursor = rows[min(rows.count - 1, max(0, index + step))].id
        return .handled
    }

    private var servers: some View {
        let rows = results
        return ScrollViewReader { scroll in
            ScrollView {
                LazyVStack(spacing: 2) {
                    ForEach(rows) { server in
                        ServerRow(server: server,
                                  isActive: model.status?.Running == true && server.id == model.status?.ID,
                                  verified: model.status?.Verified == true,
                                  isFavorite: model.library.Favorites?.contains(server.id) == true,
                                  focused: cursor == server.id,
                                  send: { model.send($0, server.id) })
                        .id(server.id)
                    }
                }
            }
            .overlay {
                if rows.isEmpty {
                    VStack(spacing: 8) {
                        Image(systemName: scope == .favorites ? "star" : "magnifyingglass").font(.title2)
                        if !query.isEmpty || !group.isEmpty {
                            Text("No matching servers")
                            Button("Clear filters") { query = ""; group = ""; scope = .all }
                        } else if scope == .favorites {
                            Text("Star a server to keep it here.")
                        } else {
                            Text("Verified connections appear here.")
                        }
                    }.foregroundStyle(muted)
                }
            }
            .onChange(of: cursor) { _, id in if let id { scroll.scrollTo(id) } }
            .onChange(of: rows.map(\.id)) { _, ids in
                cursor = nil
                if let first = ids.first { scroll.scrollTo(first, anchor: .top) }
            }
        }
    }

    private var footer: some View {
        HStack {
            Button(action: model.open) { Label("Ghostty", systemImage: "terminal") }
                .buttonStyle(.plain).keyboardShortcut("o")
            Spacer()
            Button {
                searching = false
                guarding = true
                model.guardEditor.open()
            } label: { Label("VPN Only", systemImage: "lock.shield") }
                .buttonStyle(.plain).foregroundStyle(lavender)
            Spacer()
            Button {
                searching = false
                routing = true
                model.guardEditor.open()
                model.split.open(model.submit)
            } label: { Label("Split", systemImage: "slider.horizontal.3") }
                .buttonStyle(.plain).foregroundStyle(lavender).keyboardShortcut(",")
            Menu {
                Button("Wi-Fi sign-in…", action: model.login)
                Button("Reload server list") { model.send("library") }
                Divider()
                Button(model.status?.Running == true ? "Disconnect and Quit Oretrace" :
                        (model.status?.paused == true ? "Cancel Resume and Quit" : "Quit Oretrace")) { model.send("quit") }
            } label: { Image(systemName: "ellipsis.circle").font(.system(size: 16)) }
                .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize().accessibilityLabel("More options")
        }.font(.system(size: 12, weight: .medium))
    }

    var body: some View {
        if guarding {
            GuardPanel(editor:model.guardEditor, model:model, height:height) { guarding = false }
        } else if routing {
            SplitPanel(editor: model.split, model: model, height: height) { routing = false }
        } else {
            serverPanel
        }
    }

    private var serverPanel: some View {
        VStack(spacing: 12) {
            hero
            actions
            if model.launchError || !model.library.Notice.isEmpty {
                Text(model.launchError ? "Ghostty unavailable · run oretrace-tray attach" : model.library.Notice)
                    .foregroundStyle(.orange).font(.caption)
            }
            if !model.library.Servers.isEmpty {
                filters
                servers
            } else {
                Text("Use N for a subscription or V for a VLESS link.")
                    .foregroundStyle(muted).font(.system(size: 12))
            }
            Divider()
            footer
        }
        .padding(16).frame(width: 392, height: model.library.Servers.isEmpty ? nil : height)
        .background(Color(red: 0.101, green: 0.098, blue: 0.126))
        .environment(\.colorScheme, .dark).tint(lavender)
        .disabled(model.quitting)
        .onChange(of: groups) { _, names in if !names.contains(group) { group = "" } }
        .onKeyPress(.downArrow) { move(1) }
        .onKeyPress(.upArrow) { move(-1) }
        .onKeyPress(.return) { connectFocused(); return .handled }
        .onKeyPress(.escape) {
            if !query.isEmpty { query = "" } else { model.close() }
            return .handled
        }
    }
}

private struct ServerRow: View {
    let server: Server
    let isActive, verified, isFavorite, focused: Bool
    let send: (String) -> Void
    @State private var hovered = false

    var body: some View {
        HStack(spacing: 0) {
            Button {
                if !isActive { send("connect") }
            } label: {
                HStack(spacing: 10) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(server.Name).font(.system(size: 13, weight: .semibold))
                        Text([server.Group, server.Endpoint].filter { !$0.isEmpty }.joined(separator: "  ·  "))
                            .font(.system(size: 11)).foregroundStyle(muted)
                    }.lineLimit(1).truncationMode(.middle)
                    Spacer(minLength: 2)
                    if isActive {
                        Image(systemName: verified ? "checkmark" : "clock")
                            .foregroundStyle(verified ? mint : lavender).accessibilityLabel(verified ? "Verified server" : "Pending verification")
                    } else if hovered || focused {
                        Image(systemName: "arrow.right").foregroundStyle(lavender)
                    }
                }
                .padding(.leading, 10).frame(height: 46).contentShape(Rectangle())
            }.buttonStyle(.plain)
            .help([server.Name, server.Group, server.Endpoint].joined(separator: "\n"))
            Button { send("favorite") } label: {
                Image(systemName: isFavorite ? "star.fill" : "star")
                    .foregroundStyle(isFavorite ? Color.yellow : muted).frame(width: 38, height: 44)
                    .contentShape(Rectangle())
            }.buttonStyle(.plain)
                .accessibilityLabel(isFavorite ? "Remove \(server.Name) from favorites" : "Favorite \(server.Name)")
        }
        .background(isActive ? (verified ? mint : lavender).opacity(0.10) : .white.opacity(hovered || focused ? 0.08 : 0),
                    in: RoundedRectangle(cornerRadius: 7))
        .overlay(RoundedRectangle(cornerRadius: 7).stroke(focused ? lavender : .clear))
        .onHover { hovered = $0 }
    }
}
