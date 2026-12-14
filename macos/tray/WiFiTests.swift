#if WIFI_TEST
import AppKit
import Network
import WebKit

// The reserved .invalid hostname is only served by the loopback Go fixture.
@main
final class WiFiTests: NSObject, WKNavigationDelegate {
    static func main() {
        NSApplication.shared.setActivationPolicy(.prohibited)
        let port = NWEndpoint.Port(rawValue: UInt16(CommandLine.arguments[1])!)!
        let config = WiFiLogin.browserConfig(port: port, password: readLine()!)
        precondition(!config.websiteDataStore.isPersistent)
        let web = WKWebView(frame: NSRect(x: 0, y: 0, width: 500, height: 600), configuration: config)
        let handler = WiFiTests()
        web.navigationDelegate = handler
        web.load(URLRequest(url: URL(string: "http://hotel.invalid:65098/hotspot-detect.html")!))
        DispatchQueue.main.asyncAfter(deadline: .now()+10) { exit(4) }
        withExtendedLifetime((handler, web)) { NSApp.run() }
    }

    func webView(_ view: WKWebView, didFinish navigation: WKNavigation!) {
        view.evaluateJavaScript("document.title") { value, _ in
            exit((value as? String) == "Login fixture" ? 0 : 1)
        }
    }
    func webView(_ view: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        print("WebKit failed", (error as NSError).code)
        exit(3)
    }
}
#endif
