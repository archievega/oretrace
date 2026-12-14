import SwiftUI

final class GuardEditor: ObservableObject {
    @Published var apps: [String] = []
    @Published var stored: GuardSnapshot?
    @Published var busy = false
    @Published var notice = ""
    @Published var verified = false
    var dirty: Bool { apps != (stored?.apps ?? []) }
    var enabled: Bool { verified && stored?.Enabled == true }

    func add(_ path: String) {
        let path = URL(fileURLWithPath:path).resolvingSymlinksInPath().path
        if !apps.contains(path), apps.count < 64 { apps = (apps + [path]).sorted() }
    }

    func open() {
        request(preserve:dirty)
    }

    func request(disable: Bool? = nil, preserve: Bool = false) {
        guard !busy else { return }
        let host = URL(fileURLWithPath:"/Applications/OretraceGuard.app/Contents/MacOS/OretraceGuard")
        guard FileManager.default.isExecutableFile(atPath:host.path) else {
            verified = false
            notice = "Signed Oretrace Guard required. This list is a preview."
            return
        }
        var input: Data?
        if let disable {
            guard verified, let stored, disable ? stored.Enabled : !apps.isEmpty,
                  let edit = try? JSONEncoder().encode(GuardEdit(previous:stored.revision, apps:disable ? [] : apps))
            else { return }
            input = edit
        }
        busy = true
        verified = false
        notice = input == nil ? "Reading macOS settings…" : "Waiting for approval in macOS…"
        DispatchQueue.global(qos:.userInitiated).async { [input] in
            let result = Self.run(host, input)
            DispatchQueue.main.async {
                self.busy = false
                self.notice = result.1
                if let saved = result.0 {
                    if preserve && self.stored?.revision != saved.revision {
                        self.notice = "Saved list changed. Reload before editing."
                        return
                    }
                    self.stored = saved
                    self.verified = true
                    if !preserve { self.apps = saved.apps }
                    if saved.Enabled && saved.apps.contains(where: { !FileManager.default.fileExists(atPath:$0) }) {
                        self.notice = "App missing. Re-add any moved apps to protect them."
                    }
                }
            }
        }
    }

    private static func run(_ host: URL, _ input: Data?) -> (GuardSnapshot?, String) {
        let task = Process(), output = Pipe(), errors = Pipe(), request = Pipe()
        task.executableURL = host
        task.arguments = [input == nil ? "status" : "apply"]
        task.standardOutput = output
        task.standardError = errors
        task.standardInput = request
        do {
            try task.run()
            if let input { try? request.fileHandleForWriting.write(contentsOf: input) }
            request.fileHandleForWriting.closeFile()
            let data = output.fileHandleForReading.readDataToEndOfFile()
            task.waitUntilExit()
            if task.terminationStatus == 0, let result = try? JSONDecoder().decode(GuardSnapshot.self,from:data),
               !result.Enabled || !result.apps.isEmpty {
                return (result, "")
            }
            switch String(decoding: errors.fileHandleForReading.readDataToEndOfFile(), as:UTF8.self).split(separator:"\n").last {
            case "busy": return (nil,"Disconnect before editing. Reload to try again.")
            case "conflict": return (nil,"List changed elsewhere. Reload before editing.")
            case "cancelled": return (nil,"Cancelled. Reload to check the saved list.")
            case "invalid": return (nil,"Check your app paths and Guard installation.")
            case "upgrade": return (nil,"Update the Oretrace CLI and TUN helper first.")
            case "foreign": return (nil,"Another account or filter owns this configuration.")
            default: break
            }
        } catch { }
        return (nil,"Check macOS filter approval and reload.")
    }
}

struct GuardPanel: View {
    @ObservedObject var editor: GuardEditor
    @ObservedObject var model: MenuState
    let height: CGFloat
    let back: () -> Void
    private var offline: Bool { model.status?.Running == false && model.status?.paused == false }
    var body: some View {
        VStack(alignment:.leading, spacing:12) {
            HStack {
                Button(action:back) { Image(systemName:"chevron.left").frame(width:22,height:22) }
                    .buttonStyle(.plain).keyboardShortcut(.cancelAction).accessibilityLabel("Back")
                Label("VPN Only", systemImage:"lock.shield").font(.headline)
                Spacer()
                Text(!editor.verified ? "Unverified" : editor.enabled ? "Enabled in macOS" : "Off")
                    .foregroundStyle(editor.enabled ? mint : muted)
                Button { editor.request() } label: { Image(systemName:"arrow.clockwise") }
                    .buttonStyle(.plain).help("Reload saved list and discard edits").disabled(editor.busy)
            }
            Text("Apps at these paths require Oretrace TUN even after quitting. Restart them after enabling.")
            HStack {
                Text("Applications · \(editor.apps.count)/64").fontWeight(.semibold)
                if editor.dirty { Text("Unsaved").foregroundStyle(lavender) }
                Spacer()
                Button("Add app…") { model.pickApplication(editor.add) }
                    .disabled(editor.busy || editor.apps.count >= 64)
            }
            ScrollView {
                LazyVStack(spacing:4) {
                    if editor.apps.isEmpty {
                        Text("Choose an app to require VPN.").foregroundStyle(muted).padding(.top,22)
                    }
                    ForEach(editor.apps,id:\.self) { path in
                        HStack(spacing:9) {
                            Image(nsImage:NSWorkspace.shared.icon(forFile:path)).resizable().frame(width:28,height:28)
                            VStack(alignment:.leading,spacing:2) {
                                Text(URL(fileURLWithPath:path).deletingPathExtension().lastPathComponent).fontWeight(.medium)
                                Text(path).font(.caption).foregroundStyle(muted)
                            }.lineLimit(1).truncationMode(.middle).help(path)
                            Spacer()
                            Button { editor.apps.removeAll { $0 == path } } label: {
                                Image(systemName:"minus.circle").frame(width:24,height:24)
                            }.buttonStyle(.plain).disabled(editor.busy).accessibilityLabel("Remove \(path)")
                        }.padding(9).background(.white.opacity(0.055),in:RoundedRectangle(cornerRadius:9))
                    }
                }
            }.frame(maxWidth:.infinity,maxHeight:.infinity)
            Text("While enabled, TUN pauses Direct rules for all apps. Block rules stay on.").foregroundStyle(muted)
            if !editor.notice.isEmpty { Text(editor.notice).foregroundStyle(.orange) }
            else if !offline { Text("Disconnect and cancel any resume timer to edit.").foregroundStyle(.orange) }
            HStack {
                if editor.enabled {
                    Button("Turn Off…") { editor.request(disable:true) }
                }
                Spacer()
                Button(editor.enabled ? "Apply Changes…" : "Enable VPN Only…") { editor.request(disable:false) }
                    .buttonStyle(.borderedProminent)
                    .disabled(editor.apps.isEmpty || (editor.enabled && !editor.dirty))
            }.disabled(!offline || editor.busy || !editor.verified)
        }.padding(16).font(.system(size:12)).frame(width:392,height:height)
            .background(Color(red:0.101,green:0.098,blue:0.126))
            .environment(\.colorScheme,.dark).tint(lavender)
            .disabled(model.quitting)
    }
}
