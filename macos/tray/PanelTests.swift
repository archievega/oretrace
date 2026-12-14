#if PANEL_TEST
import SwiftUI

// Render the real hosting view into a bitmap. No menu item or visible window,
// application activation, installed client, account data or network requests.
func runPanelTests() {
    NSApplication.shared.setActivationPolicy(.prohibited)
    if CommandLine.arguments.count > 2 {
        let path = CommandLine.arguments[2]
        let records = try! String(contentsOfFile: path, encoding: .utf8).split(separator: "\n")
        let events = records.map { try! JSONDecoder().decode(Update.self, from: Data($0.utf8)) }
        precondition(events.contains { $0.ShowPanel })
        precondition(events.contains { $0.Open })
        precondition(events.contains { $0.Verified && $0.ping == "57 ms" && $0.Library?.last?.id == $0.ID })
        precondition(events.last?.Running == false)
        print("Decoded the simulated Go session in Swift")
    }
    let rows = [
        Server(ID: "nl", Name: "🇳🇱  Amsterdam", Group: "Northwind", Endpoint: "ams-02.example:443"),
        Server(ID: "de", Name: "🇩🇪  Германия 3", Group: "Northwind", Endpoint: "fra-01.example:443"),
        Server(ID: "de2", Name: "🇩🇪  Германия 3", Group: "Northwind", Endpoint: "fra-02.example:443"),
        Server(ID: "fi", Name: "🇫🇮  Helsinki", Group: "Home", Endpoint: "hel-01.example:443"),
        Server(ID: "se", Name: "🇸🇪  Stockholm • Extended route for mobile devices • Premium #2",
               Group: "Nordic", Endpoint: "sto-09.example:443"),
        Server(ID: "jp", Name: "🇯🇵  東京", Group: "Home", Endpoint: "tokyo.example:443")
    ]
    let lib = Library(Servers: rows, Favorites: ["nl","fi"], Recent: ["de","nl"], Notice: "")
    precondition(lib.select(.all, group: "", query: "ГермаНИЯ fra-02").map(\.id) == ["de2"])
    precondition(lib.select(.favorites, group: "Home", query: "").map(\.id) == ["fi"])
    precondition(lib.select(.recent, group: "", query: "").map(\.id) == ["de", "nl"])
    precondition(lib.last?.id == "de")
    let state = MenuState()
    for (detail, expected) in [("HTTP 204 · 174 ms", "174 ms"), ("74 ms", "74 ms"), ("Switch failed", nil)] {
        let update = Update(Label:"TUN verified", Name:"DE", ID:"de", Detail:detail, Next:"",
                            Running:true, Verified:true, Problem:false, Open:false, ShowPanel:false,
                            Since:0, ResumeAt:0, Library:nil)
        precondition(update.ping == expected)
    }
    var commands: [Command] = []
    state.submit = { commands.append($0) }
    state.send("favorite","de2")
    state.send("pause","de",minutes: 5)
    precondition(commands.count == 2 && commands.first?.ID == "de2" && commands.last?.Minutes == 5)
    let split = state.split
    split.open(state.submit)
    let initial = commands.last!.ID
    let index = try! JSONSerialization.jsonObject(with: Data(contentsOf:URL(fileURLWithPath:"geo/catalog.json"))) as! [String:Any]
    let counts = index["Counts"] as! [String:Int]
    split.receive(SplitReply(SplitID: initial, Policy: SplitPolicy(), Revision: "abc", Categories: counts, ProblemText: ""))
    precondition(split.ready && split.matches("geoip","ru").first=="geoip:ru")
    precondition(split.matches("geosite","bank-ru").contains("geosite:category-bank-ru"))
    split.draft.Preset = "smart"
    split.draft.Ads = true
    split.open(state.submit)
    precondition(split.dirty && commands.last?.ID == initial)
    split.save(state.submit)
    let save = commands.last!
    precondition(save.Action == "split-save" && save.Revision == "abc" && save.Policy?.Preset == "smart")
    split.receive(SplitReply(SplitID: initial, Policy: SplitPolicy(), Revision:"abc", Categories:nil, ProblemText:""))
    precondition(split.busy)
    split.receive(SplitReply(SplitID: save.ID, Policy: save.Policy, Revision:"def", Categories:nil, ProblemText:""))
    precondition(split.saved && !split.dirty)
    let sampleRules = [
        SplitRule(Kind:"geosite",Value:"youtube",Action:"vpn"),
        SplitRule(Kind:"geosite",Value:"category-bank-ru",Action:"direct"),
        SplitRule(Kind:"app",Value:"/Applications/Telegram.app",Action:"vpn"),
        SplitRule(Kind:"domain",Value:"ads.example.org",Action:"block"),
        SplitRule(Kind:"geoip",Value:"ru",Action:"direct")
    ]
    let now = Int(Date().timeIntervalSince1970)
    for name in ["online", "switching", "paused", "empty", "recovering", "offline"] {
        let online = name == "online" || name == "switching", paused = name == "paused", running = online || name == "recovering"
        let label = online ? "TUN verified" : (paused ? "Paused · VPN off" : (running ? "Reconnecting" : "Disconnected"))
        state.apply(Update(Label: label, Name: rows[1].Name, ID: "de", Detail: online ? "HTTP 204 · 174 ms" : "",
                           Next: name == "switching" ? rows[3].Name : "", Running: running, Verified: online, Problem: false, Open: false, ShowPanel: false,
                           Since: online ? now - 7952 : 0, ResumeAt: paused ? now + 300 : 0,
                           Library: name == "empty" ? Library(Servers: [], Favorites: nil, Recent: nil, Notice: "") : lib))
        snapshot(name, TrayPanel(model: state, height: 558))
    }
    snapshot("presets",SplitPanel(editor:split,model:state,height:558,back:{}))
    split.draft = SplitPolicy(Preset:"custom",Ads:true,Rules:sampleRules)
    snapshot("custom",SplitPanel(editor:split,model:state,height:558,rules:true,back:{}))
    snapshot("categories",SplitPanel(editor:split,model:state,height:558,rules:true,editing:sampleRules.count,back:{}))
    snapshot("app",SplitPanel(editor:split,model:state,height:370,rules:true,editing:2,back:{}),370)
    snapshot("short",SplitPanel(editor:split,model:state,height:370,back:{}),370)
    let guardUI = state.guardEditor
    guardUI.notice = "Signed Oretrace Guard required. This list is a preview."
    snapshot("vpn-unavailable",GuardPanel(editor:guardUI,model:state,height:370,back:{}),370)
    guardUI.notice = ""
    guardUI.stored = GuardSnapshot(Enabled:false,Policy:nil)
    guardUI.verified = true
    for path in ["/System/Applications/Mail.app","/System/Applications/Messages.app","/System/Applications/Mail.app"] { guardUI.add(path) }
    precondition(guardUI.apps.count == 2 && guardUI.dirty && !guardUI.enabled)
    snapshot("vpn-only",GuardPanel(editor:guardUI,model:state,height:558,back:{}))
    guardUI.stored = GuardSnapshot(Enabled:true,Policy:try! JSONEncoder().encode(GuardPolicy(uid:501,apps:guardUI.apps)))
    precondition(guardUI.enabled && !guardUI.dirty)
    guardUI.apps.removeLast()
    precondition(guardUI.enabled && guardUI.dirty)
    snapshot("vpn-edit",GuardPanel(editor:guardUI,model:state,height:370,back:{}),370)
    print("Panel filters, commands, split editor and VPN Only layouts OK")
}

private func snapshot<V: View>(_ name:String, _ root:V, _ height:CGFloat = 558) {
        let view = NSHostingView(rootView: root)
        let window = NSWindow(contentRect: NSRect(x: 0,y: 0,width: 392,height: height), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.appearance = NSAppearance(named: .darkAqua)
        window.contentView = view
        view.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.10))
        let bitmap = view.bitmapImageRepForCachingDisplay(in: view.bounds)!
        view.cacheDisplay(in: view.bounds, to: bitmap)
        let path = URL(fileURLWithPath: CommandLine.arguments[1]).appendingPathComponent(name + ".png")
        try! bitmap.representation(using: .png, properties: [:])!.write(to: path)
        window.contentView = nil
}
#endif
