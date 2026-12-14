import SwiftUI

struct SplitRule: Codable, Equatable {
    var Kind, Value, Action: String
    var title: String {
        if Kind == "app" { return URL(fileURLWithPath: Value).lastPathComponent }
        return Value
    }
}

struct SplitPolicy: Codable, Equatable {
    var Preset = "full"
    var Ads = false
    var Rules: [SplitRule] = []
}

struct SplitReply: Decodable {
    let SplitID: String
    let Policy: SplitPolicy?
    let Revision: String
    let Categories: [String: Int]?
    let ProblemText: String
}

final class SplitEditor: ObservableObject {
    @Published var draft = SplitPolicy()
    @Published private(set) var busy = false
    @Published private(set) var ready = false
    @Published private(set) var saved = false
    @Published var problem = ""
    private var original = SplitPolicy()
    private var revision = ""
    private var pending = ""
    private(set) var categories: [String:Int] = [:]
    private(set) var codes: [String] = []
    var dirty: Bool { draft != original }

    func open(_ send: (Command) -> Void) {
        guard !busy, !(ready && dirty) else { return }
        read(send)
    }
    func discard() {
        draft = original
        problem = ""
    }
    func read(_ send: (Command) -> Void) {
        ready = false
        start(false, send)
    }
    func save(_ send: (Command) -> Void) {
        guard ready, dirty, !busy else { return }
        guard let data = try? JSONEncoder().encode(draft), data.count <= 256 * 1024 else {
            problem = "Rules exceed 256 KiB. Shorten this list."
            return
        }
        start(true, send)
    }
    private func start(_ save: Bool, _ send: (Command) -> Void) {
        busy = true
        saved = false
        problem = ""
        pending = UUID().uuidString
        send(Command(Action: save ? "split-save" : "split-read", ID: pending, Minutes: 0,
                     Policy: save ? draft : nil, Revision: save ? revision : nil))
    }
    func receive(_ reply: SplitReply) {
        guard busy, reply.SplitID == pending else { return }
        busy = false
        guard let next = reply.Policy else { problem = reply.ProblemText; return }
        saved = ready
        if let counts = reply.Categories {
            categories = counts
            codes = counts.keys.sorted()
        }
        original = next
        revision = reply.Revision
        draft = next
        ready = true
    }

    func matches(_ kind: String, _ text: String) -> [String] {
        let term = text.lowercased().trimmingCharacters(in: .whitespacesAndNewlines)
            .replacingOccurrences(of: kind + ":", with: "")
        let top = kind == "geosite"
            ? ["category-ru","category-bank-ru","category-gov-ru","category-ecommerce-ru","youtube","telegram","openai","discord","vk","yandex"]
            : ["ru","private","telegram","google","cloudflare"]
        let prefix = kind + ":"
        let first = (term.isEmpty ? top : [term]).map { prefix + $0 }.filter { categories[$0] != nil }
        return first + codes.filter { $0.hasPrefix(prefix) && (term.isEmpty || $0.dropFirst(prefix.count).contains(term)) && !first.contains($0) }
    }
}

private struct Preset: Identifiable {
    let id, title, icon, detail: String
    static let all = [
        Preset(id: "full", title: "Full VPN", icon: "lock.shield", detail: "All traffic through the VPN"),
        Preset(id: "russia", title: "Russia Direct", icon: "globe", detail: "Russian domains and IP ranges go direct"),
        Preset(id: "smart", title: "Smart", icon: "sparkles", detail: "Russian banks, government and shops go direct"),
        Preset(id: "custom", title: "Custom", icon: "list.number", detail: "Your rules in order, then VPN")
    ]
}

private let ruleTypes = [("geosite","GeoSite"),("geoip","GeoIP"),("domain","Domain"),("ip","IP"),("app","App")]
private let routeActions = ["direct","vpn","block"]
private func routeName(_ route: String) -> String { route == "vpn" ? "VPN" : route.capitalized }
private func routeColor(_ route: String) -> Color { route == "vpn" ? lavender : (route == "direct" ? mint : .orange) }

struct SplitPanel: View {
    @ObservedObject var editor: SplitEditor
    @ObservedObject private var guardEditor: GuardEditor
    let model: MenuState
    let height: CGFloat
    let back: () -> Void
    @State var rulesPage = false
    @State var editing: Int?
    @State private var discard = false

    init(editor: SplitEditor, model: MenuState, height: CGFloat, rules: Bool = false,
         editing: Int? = nil, back: @escaping () -> Void) {
        self.editor = editor
        self.model = model
        self.guardEditor = model.guardEditor
        self.height = height
        self.back = back
        _rulesPage = State(initialValue: rules)
        _editing = State(initialValue: editing)
    }

    private func goBack() {
        if editing != nil { editing = nil }
        else if rulesPage { rulesPage = false }
        else if editor.ready && editor.dirty { discard = true }
        else { back() }
    }

    var body: some View {
        VStack(spacing: 12) {
            if let i = editing {
                RuleForm(editor: editor, model: model, index: i) { editing = nil }
            } else {
                HStack {
                    Button(action: goBack) { Image(systemName: "chevron.left").frame(width: 22,height: 24) }
                        .buttonStyle(.plain).accessibilityLabel("Back").keyboardShortcut(.cancelAction)
                    Text(rulesPage ? "Custom rules" : "Split tunneling").font(.system(size: 17, weight: .semibold))
                    Spacer()
                    if editor.busy { ProgressView().controlSize(.small) }
                    Button("Save") { editor.save(model.submit) }
                        .buttonStyle(.borderedProminent).tint(lavender).foregroundStyle(.black)
                        .keyboardShortcut("s").disabled(!editor.ready || !editor.dirty || editor.busy)
                }
                if editor.ready {
                    Group {
                        if rulesPage { ruleList } else { presets }
                    }.disabled(editor.busy)
                } else { Spacer() }
                if discard {
                    HStack {
                        Text("Discard changes?")
                        Spacer()
                        Button("Keep editing") { discard = false }
                        Button("Discard") { editor.discard(); back() }
                    }
                } else if !editor.problem.isEmpty {
                    HStack {
                        Text(editor.problem).foregroundStyle(.orange).lineLimit(3).help(editor.problem)
                        Spacer()
                        Button(editor.dirty ? "Discard & reload" : "Reload") { editor.read(model.submit); rulesPage = false }
                    }
                } else {
                    HStack(spacing: 7) {
                        Image(systemName: editor.saved && !editor.dirty ? "checkmark.circle.fill" : "info.circle")
                            .foregroundStyle(editor.saved && !editor.dirty ? mint : muted)
                        Text(guardEditor.enabled ? "VPN Only pauses Direct rules for all apps. Your rules stay saved." :
                             (editor.saved && !editor.dirty ? "Saved for the next VPN connection." : "Applies on reconnect. Switching servers keeps current rules."))
                            .foregroundStyle(muted).fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                    }
                }
            }
        }
        .font(.system(size: 12))
        .padding(16).frame(width: 392, height: height)
        .background(Color(red: 0.101, green: 0.098, blue: 0.126))
        .environment(\.colorScheme, .dark).tint(lavender)
        .onChange(of: editor.draft) { _,_ in discard = false }
    }

    private var presets: some View {
        ScrollView {
            VStack(spacing: 7) {
                ForEach(Preset.all) { item in
                    let active = editor.draft.Preset == item.id
                    Button {
                        if item.id == "custom" { rulesPage = true }
                        else { editor.draft.Preset = item.id }
                    } label: {
                        HStack(spacing: 11) {
                            Image(systemName: item.icon).frame(width: 23).font(.system(size: 16)).foregroundStyle(active ? lavender : muted)
                            VStack(alignment: .leading, spacing: 3) {
                                Text(item.title).font(.system(size: 14, weight: .semibold))
                                Text(item.detail).foregroundStyle(muted).font(.system(size: 11)).fixedSize(horizontal: false, vertical: true)
                            }
                            Spacer(minLength: 0)
                            if item.id == "custom" { Text("\(editor.draft.Rules.count)").monospacedDigit().foregroundStyle(muted) }
                            Image(systemName: active ? "checkmark.circle.fill" : "circle")
                                .font(.system(size: 16)).foregroundStyle(active ? lavender : muted)
                            if item.id == "custom" { Image(systemName: "chevron.right").foregroundStyle(muted) }
                        }
                        .padding(.horizontal, 12).frame(minHeight: 57)
                        .background(active ? lavender.opacity(0.13) : Color.white.opacity(0.055),in: RoundedRectangle(cornerRadius: 9))
                        .overlay(RoundedRectangle(cornerRadius: 9).stroke(active ? lavender.opacity(0.66) : .clear))
                    }.buttonStyle(.plain).accessibilityValue(active ? "Selected" : "")
                }
                Divider().padding(.vertical, 5)
                HStack {
                    VStack(alignment: .leading, spacing: 3) {
                        Text("Block ads").font(.system(size: 13, weight: .semibold))
                        Text("GeoSite · checked before other rules").foregroundStyle(muted).font(.caption)
                    }
                    Spacer()
                    Toggle("Block ads", isOn: $editor.draft.Ads).labelsHidden().toggleStyle(.switch).controlSize(.small)
                }.padding(.horizontal, 5)
                VStack(alignment: .leading, spacing: 6) {
                    Label("Direct uses your network IP.", systemImage: "arrow.up.right")
                    Label("Everything else stays on VPN.", systemImage: "lock.shield")
                }.font(.system(size: 12)).foregroundStyle(muted)
                    .frame(maxWidth:.infinity,alignment:.leading).padding(.top, 10)
            }.padding(.horizontal, 1)
        }
    }

    private var ruleList: some View {
        VStack(spacing: 10) {
            if editor.draft.Preset != "custom" {
                HStack {
                    Text("Saving only edits this list.").foregroundStyle(muted)
                    Spacer()
                    Button("Use Custom") { editor.draft.Preset = "custom" }
                }
            }
            HStack {
                Text("First match wins · default VPN").foregroundStyle(muted)
                Spacer()
                Button { editing = editor.draft.Rules.count } label: { Label("Add rule",systemImage:"plus") }
                    .disabled(editor.draft.Rules.count >= 512)
            }
            ScrollView {
                LazyVStack(spacing: 5) {
                    ForEach(editor.draft.Rules.indices, id: \.self) { i in
                        let rule = editor.draft.Rules[i]
                        HStack(spacing: 7) {
                            Text("\(i+1)").monospacedDigit().foregroundStyle(muted).frame(minWidth: 18)
                            Button { editing = i } label: {
                                VStack(alignment: .leading, spacing: 3) {
                                    Text(rule.title).fontWeight(.medium).lineLimit(1).truncationMode(.middle)
                                    Text(rule.Kind.uppercased()).font(.system(size: 10,design:.monospaced)).foregroundStyle(muted)
                                }.frame(maxWidth:.infinity, alignment:.leading).contentShape(Rectangle())
                            }.buttonStyle(.plain).help(rule.Value)
                            Menu {
                                ForEach(routeActions,id:\.self) { action in
                                    Button(routeName(action)) { editor.draft.Rules[i].Action = action }
                                }
                            } label: { Text(routeName(rule.Action)).foregroundStyle(routeColor(rule.Action)) }
                                .menuStyle(.borderlessButton).fixedSize()
                            Menu {
                                Button("Edit") { editing = i }
                                Button("Move up") { editor.draft.Rules.swapAt(i,i-1) }.disabled(i == 0)
                                Button("Move down") { editor.draft.Rules.swapAt(i,i+1) }.disabled(i+1 == editor.draft.Rules.count)
                                Button("Move to top") { editor.draft.Rules.insert(editor.draft.Rules.remove(at:i),at:0) }.disabled(i==0)
                                Divider()
                                Button("Remove", role:.destructive) { editor.draft.Rules.remove(at:i) }
                            } label: { Image(systemName: "ellipsis.circle").font(.system(size: 15)) }
                            .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize().accessibilityLabel("Options for \(rule.title)")
                        }.padding(.horizontal,9).frame(height:46)
                            .background(.white.opacity(0.06), in: RoundedRectangle(cornerRadius:7))
                    }
                }
            }.overlay {
                if editor.draft.Rules.isEmpty {
                    VStack(spacing: 10) {
                        Image(systemName: "list.number").font(.title).foregroundStyle(lavender)
                        Text("No rules yet").font(.headline)
                        Text("Add a category, domain, IP range or app.\nEverything else stays on VPN.").foregroundStyle(muted).multilineTextAlignment(.center)
                    }
                }
            }
            if editor.draft.Ads { Text("Ad blocking runs before this list.").foregroundStyle(muted) }
        }
    }
}

private struct RuleForm: View {
    @ObservedObject var editor: SplitEditor
    let model: MenuState
    let index: Int
    let done: () -> Void
    @State private var rule: SplitRule
    @State private var query = ""
    @State private var issue = ""
    @FocusState private var focus: Bool

    init(editor: SplitEditor, model: MenuState, index: Int, done: @escaping () -> Void) {
        self.editor = editor
        self.model = model
        self.index = index
        self.done = done
        _rule = State(initialValue: editor.draft.Rules.indices.contains(index)
            ? editor.draft.Rules[index] : SplitRule(Kind:"geosite", Value:"", Action:"direct"))
    }

    private var category: Bool { ["geosite","geoip"].contains(rule.Kind) }
    private var adding: Bool { index == editor.draft.Rules.count }
    private var trimmed: String { rule.Value.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var hint: String {
        switch rule.Kind {
        case "domain": return "example.org"
        case "ip": return "192.168.0.0/16"
        default: return "/Applications/Example.app"
        }
    }

    private func accept() {
        guard !trimmed.isEmpty else { return }
        guard trimmed.utf8.count <= 4096 else { issue = "Rule values are limited to 4096 bytes."; return }
        var final = rule
        final.Value = trimmed
        if final.Kind == "domain" {
            final.Value = trimmed.lowercased()
            if final.Value.last == "." { final.Value.removeLast() }
        }
        if editor.draft.Rules.enumerated().contains(where: { i, other in
            i != index && other.Kind == final.Kind && other.Value == final.Value
        }) { issue = "Already in this list. Edit the existing rule."; return }
        if adding { editor.draft.Rules.append(final) } else { editor.draft.Rules[index] = final }
        done()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Button("Cancel",action:done).buttonStyle(.plain).keyboardShortcut(.cancelAction)
                Spacer()
                Text(adding ? "New rule" : "Edit rule").font(.headline)
                Spacer()
                Button(adding ? "Add" : "Done",action:accept)
                    .buttonStyle(.borderedProminent).tint(lavender).foregroundStyle(.black)
                    .disabled(trimmed.isEmpty)
            }
            Picker("Match",selection:$rule.Kind) {
                ForEach(ruleTypes,id:\.0) { entry in Text(entry.1).tag(entry.0) }
            }.pickerStyle(.segmented).labelsHidden()
                .onChange(of:rule.Kind) { _,_ in rule.Value = ""; query = ""; issue = ""; focus = true }
            HStack {
                Text("Route").foregroundStyle(muted)
                Picker("Route",selection:$rule.Action) {
                    ForEach(routeActions,id:\.self) { Text(routeName($0)).tag($0) }
                }.labelsHidden().pickerStyle(.segmented)
            }
            if category {
                categories
            } else {
                Text(rule.Kind == "app" ? "Application or executable" : (rule.Kind == "ip" ? "IP address or CIDR range" : "Domain and subdomains"))
                    .font(.headline)
                TextField(hint, text:$rule.Value).textFieldStyle(.roundedBorder).focused($focus)
                    .onSubmit(accept)
                if rule.Kind == "app" {
                    Button("Choose application…") { model.pickApplication { rule.Value = $0 } }
                    Text("Includes helpers inside the bundle. Separate helpers need their own rule.").foregroundStyle(muted)
                }
                Spacer()
            }
            if !issue.isEmpty { Text(issue).foregroundStyle(.orange) }
            else if rule.Action == "direct" { Text("Direct connections use your network IP.").foregroundStyle(muted) }
        }.onChange(of:rule.Value) { _,_ in issue = "" }
    }

    private var categories: some View {
        let results = editor.matches(rule.Kind,query)
        return VStack(spacing: 8) {
            TextField(rule.Kind == "geoip" ? "Search by country code or service" : "Search categories and services",text:$query)
                .textFieldStyle(.roundedBorder).focused($focus)
                .accessibilityLabel("Find a category")
                .onChange(of:query) { _,_ in rule.Value = "" }
                .onSubmit { if let key = results.first { rule.Value = String(key.dropFirst(rule.Kind.count+1)) } }
            HStack {
                Text(rule.Value.isEmpty ? "\(results.count) results" : "Selected · \(rule.Value)").lineLimit(1)
                Spacer()
                Text(rule.Kind == "geoip" ? "IP ranges" : "Entries")
            }.font(.caption).foregroundStyle(muted)
            ScrollView {
                LazyVStack(spacing: 2) {
                    ForEach(results,id:\.self) { key in
                        let name = String(key.dropFirst(rule.Kind.count+1))
                        let active = rule.Value == name
                        Button { rule.Value = name } label: {
                            HStack {
                                Image(systemName: active ? "checkmark.circle.fill" : "circle")
                                    .foregroundStyle(active ? lavender : muted)
                                Text(name).lineLimit(1).truncationMode(.middle)
                                Spacer()
                                Text("\(editor.categories[key] ?? 0)").foregroundStyle(muted).monospacedDigit()
                            }.padding(.horizontal,7).frame(height:28).contentShape(Rectangle())
                                .background(active ? lavender.opacity(0.13) : Color.clear, in: RoundedRectangle(cornerRadius:5))
                        }.buttonStyle(.plain).help(key)
                    }
                }
            }.id(rule.Kind + query).overlay {
                if results.isEmpty { Text("No matching categories").foregroundStyle(muted) }
            }
        }
    }
}
