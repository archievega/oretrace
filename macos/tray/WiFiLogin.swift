import AppKit
import Network
import SystemConfiguration
import WebKit

struct WiFiRequest: Encodable {
    let ID: String
    let Index: UInt32
    let DNS: [String]
    let Manual: Bool
}

struct WiFiReply: Decodable {
    let LoginID, Result: String
    let Port: UInt16?
    let Password: String?
    let Alternate: Bool?
}

// No SSID, location permission or system-wide resolver. Read the service
// for the physical Wi-Fi interface and discard unrelated service records.
struct WiFiNetwork: Equatable {
    let index: UInt32
    let dns: [String]
    let identity: String

    static func current() -> Self? {
        guard let interfaces = SCNetworkInterfaceCopyAll() as? [SCNetworkInterface],
              let store = SCDynamicStoreCreate(nil, "Oretrace Wi-Fi" as CFString, nil, nil),
              let entries = SCDynamicStoreCopyMultiple(store, nil,
                ["State:/Network/Service/[^/]+/(IPv4|IPv6|DNS)$"] as CFArray) as? [String: [String: Any]]
        else { return nil }
        let wifi = interfaces.compactMap { iface -> String? in
            guard SCNetworkInterfaceGetInterfaceType(iface) as String? == kSCNetworkInterfaceTypeIEEE80211 as String else { return nil }
            return SCNetworkInterfaceGetBSDName(iface) as String?
        }
        for family in ["IPv4", "IPv6"] {
            for key in entries.keys.sorted() where key.hasSuffix("/" + family) {
                guard let ip = entries[key], let name = ip["InterfaceName"] as? String, wifi.contains(name),
                      let addresses = ip["Addresses"] as? [String], !addresses.isEmpty,
                      let dns = entries[String(key.dropLast(family.count)) + "DNS"]?["ServerAddresses"] as? [String],
                      !dns.isEmpty else { continue }
                let index = if_nametoindex(name)
                guard index > 0 else { continue }
                let identity = [key, ip["Router"] as? String ?? "", addresses[0]].joined(separator: "|")
                return Self(index: index, dns: dns, identity: identity)
            }
        }
        return nil
    }
}

final class WiFiLogin: NSObject, NSWindowDelegate, WKNavigationDelegate, WKUIDelegate {
    private var window: NSWindow?
    private var browser: WKWebView?
    private var request: WiFiRequest?
    private var network: WiFiNetwork?
    private var lastCheck = Date.distantPast
    private var retry: DispatchWorkItem?
    private var failedChecks = 0
    var start: (WiFiRequest) -> Void = { _ in }
    var stop: (String) -> Void = { _ in }

    func reset() {
        retry?.cancel()
        retry = nil
        failedChecks = 0
        if let current = request { stop(current.ID) }
        request = nil
        network = nil
        lastCheck = .distantPast
        closeWindow()
    }

    func networkChanged(running: Bool) {
        guard network != WiFiNetwork.current() else { return }
        reset()
        if running { check() }
    }

    func check(manual: Bool = false, force: Bool = false) {
        if manual, let window { window.makeKeyAndOrderFront(nil); return }
        guard let path = WiFiNetwork.current() else {
            reset()
            if manual { notice("Join a Wi-Fi network first", "Wait for the network to assign an address and DNS server, then try again.") }
            return
        }
        if path != network { reset(); network = path }
        if request != nil && !manual { return }
        if !manual && !force && Date().timeIntervalSince(lastCheck) < 60 { return }
        retry?.cancel()
        lastCheck = Date()
        let next = WiFiRequest(ID: UUID().uuidString, Index: path.index, DNS: path.dns, Manual: manual)
        request = next
        start(next)
    }

    func receive(_ reply: WiFiReply) {
        guard let current = request, current.ID == reply.LoginID else { return }
        if reply.Result == "login", let port = reply.Port, let password = reply.Password {
            guard WiFiNetwork.current() == network else { reset(); return }
            show(port: port, password: password, alternate: reply.Alternate == true)
            return
        }
        request = nil
        let visible = window != nil
        closeWindow()
        if reply.Result == "unknown" && !current.Manual && failedChecks < 2 {
            failedChecks += 1
            let item = DispatchWorkItem { [weak self] in self?.check(force: true) }
            retry = item
            DispatchQueue.main.asyncAfter(deadline: .now() + (failedChecks == 1 ? 3 : 10), execute: item)
        } else if current.Manual && !visible {
            if reply.Result == "online" {
                notice("Wi-Fi is online", "The network check passed. No sign-in page appeared.")
            } else {
                notice("Unable to open Wi-Fi sign-in", "Check your Wi-Fi connection and try again.")
            }
        }
    }

    private func notice(_ title: String, _ detail: String) {
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = detail
        alert.runModal()
    }

    static func browserConfig(port proxyPort: NWEndpoint.Port, password: String) -> WKWebViewConfiguration {
        var proxy = ProxyConfiguration(socksv5Proxy: .hostPort(host: "127.0.0.1", port: proxyPort))
        proxy.applyCredential(username: "oretrace", password: password)
        proxy.allowFailover = false
        let config = WKWebViewConfiguration()
        let store = WKWebsiteDataStore.nonPersistent()
        store.proxyConfigurations = [proxy]
        config.websiteDataStore = store
        return config
    }

    private func show(port: UInt16, password: String, alternate: Bool) {
        guard let proxyPort = NWEndpoint.Port(rawValue: port) else { reset(); return }
        let view = WKWebView(frame: .zero, configuration: Self.browserConfig(port: proxyPort, password: password))
        browser = view
        view.navigationDelegate = self
        view.uiDelegate = self
        let panel = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 540, height: 640),
                             styleMask: [.titled, .closable, .resizable], backing: .buffered, defer: false)
        panel.isReleasedWhenClosed = false
        panel.delegate = self
        panel.title = "Oretrace · Wi-Fi sign-in · Outside VPN"
        panel.subtitle = "Opening the network sign-in page…"
        panel.contentView = view
        panel.center()
        window = panel
        NSApp.activate(ignoringOtherApps: true)
        panel.makeKeyAndOrderFront(nil)
        let target = alternate ? "http://www.gstatic.com/generate_204" : "http://captive.apple.com/hotspot-detect.html"
        view.load(URLRequest(url: URL(string: target)!,
                             cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 15))
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        guard let url = action.request.url, let scheme = url.scheme?.lowercased(),
              ["http", "https"].contains(scheme), let host = url.host, url.user == nil, url.password == nil,
              !["localhost", "[::1]", "0.0.0.0"].contains(host.lowercased()), !host.hasPrefix("127."),
              !host.lowercased().hasSuffix(".localhost") else {
            decisionHandler(.cancel)
            return
        }
        if action.targetFrame?.isMainFrame == true {
            window?.subtitle = (scheme == "https" ? "HTTPS · " : "Unencrypted HTTP · ") + host
        }
        decisionHandler(.allow)
    }

    func webView(_ view: WKWebView, didCommit navigation: WKNavigation!) {
        guard let url = view.url, let host = url.host else { return }
        window?.subtitle = (url.scheme == "https" ? "HTTPS · " : "Unencrypted HTTP · ") + host
    }

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration,
                 for action: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if action.targetFrame == nil { webView.load(action.request) }
        return nil
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        guard (error as NSError).code != NSURLErrorCancelled else { return }
        window?.subtitle = "Page unavailable · Close this window and retry from the menu"
    }

    private func closeWindow() {
        browser?.stopLoading()
        browser = nil
        window?.delegate = nil
        window?.close()
        window = nil
    }

    func windowWillClose(_ notification: Notification) {
        window = nil
        browser?.stopLoading()
        browser = nil
        if let current = request { stop(current.ID) }
        request = nil
    }
}
