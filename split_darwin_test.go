package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"oretrace/geo"
)

func TestSplitRouting(t *testing.T) {
	server := func(label string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, label) }))
		t.Cleanup(s.Close)
		return s.Listener.Addr().String()
	}
	vpn := func(label string) profile {
		return profile{Outbound: json.RawMessage(fmt.Sprintf(`{"protocol":"freedom","settings":{"redirect":%q}}`, server(label)))}
	}
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().(*net.TCPAddr)
	proxy := privateSOCKSProxy(addr)
	l.Close()
	rules := splitRules{
		{"domain", "example.org", "direct"}, {"ip", "192.0.2.0/24", "direct"},
		{"geosite", "category-bank-ru", "block"}, {"geoip", "ru", "direct"},
		{"app", "/Applications/OretraceFixture.app", "direct"},
	}
	const target = "http://probe.example.org/check"
	raw, err := tunPlan(vpn("DE"), target, "utun99", addr.Port, proxy.User, "initial", rules)
	if err != nil {
		t.Fatal(err)
	}
	var config sessionConfig
	if err = json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	// Simulate the TUN tag via SOCKS while preserving the original sniffing.
	// Send only IP literals. Every outbound is redirected to a local fixture.
	in := config.Inbounds.([]any)
	sock := in[1].(map[string]any)
	sock["tag"] = "oretrace-tun"
	sock["sniffing"] = in[0].(map[string]any)["sniffing"]
	config.Inbounds = []any{sock}
	direct := server("direct")
	for _, out := range config.Outbounds {
		m := out.(map[string]any)
		if m["tag"] == "local-direct" {
			m["settings"] = map[string]any{"redirect": direct}
		}
	}
	raw, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	var change coreControl
	start := time.Now()
	dir, err := geo.Prepare(rules.assets())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Log("GeoData preparation", time.Since(start))
	start = time.Now()
	startControlledUTUN(t, string(raw), &change, "xray.location.asset="+dir)
	t.Log("Xray with both data files", time.Since(start))
	tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
	client := http.Client{Transport: tr, Timeout: 2 * time.Second}
	get := func(ip, host, want string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+ip+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		resp, err := client.Do(req)
		if want == "blocked" && err != nil && !os.IsTimeout(err) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(body) != want {
			t.Fatalf("%s %s: got %q want %q err %v", ip, host, body, want, err)
		}
	}
	for _, active := range []string{"DE", "FI"} {
		if active == "FI" {
			next, err := tunPlan(vpn("FI"), target, "", 0, nil, "second", rules)
			if err != nil || !change(coreChange{Action: "stage", Config: next}) || !change(coreChange{Action: "commit"}) || !change(coreChange{Action: "confirm"}) {
				t.Fatal("switch", err)
			}
		}
		get("198.51.100.1", "example.org", "direct")
		get("198.51.100.1", "a.example.org", "direct")
		get("198.51.100.1", "notexample.org", active)
		get("192.0.2.8", "other.invalid", "direct")
		get("192.0.2.8", "probe.example.org", active)
		get("192.0.2.8:853", "example.org", active)
		get("77.88.55.242", "other.invalid", "direct")
		get("77.88.55.242", "sberbank.ru", "blocked")
		get("77.88.55.242", "probe.example.org", active)
	}
	install := func(p splitPolicy, name string) {
		t.Helper()
		plan, err := tunPlan(vpn(name), target, "", 0, nil, name, p.effective())
		if err != nil || !change(coreChange{Action: "stage", Config: plan}) || !change(coreChange{Action: "commit"}) || !change(coreChange{Action: "confirm"}) {
			t.Fatal("install", name, err)
		}
	}
	install(splitPolicy{Preset: "smart"}, "Smart")
	get("198.51.100.1", "www.sberbank.ru", "direct")
	get("198.51.100.1", "gosuslugi.ru", "direct")
	get("198.51.100.1", "ozon.ru", "direct")
	get("198.51.100.1", "test.ru", "Smart")
	get("198.51.100.1", "youtube.com", "Smart")
	install(splitPolicy{Preset: "russia"}, "Russia")
	get("198.51.100.1", "test.ru", "direct")
	get("198.51.100.1", "vk.com", "direct")
	get("77.88.55.242", "other.invalid", "direct")
	get("198.51.100.1", "test.ru.other.invalid", "Russia")
	install(splitPolicy{Preset: "custom", Ads: true, Rules: splitRules{
		{"domain", "safe.ru", "vpn"}, {"geosite", "category-ru", "direct"}, {"domain", "doubleclick.net", "direct"}, {"domain", "stop.invalid", "block"},
	}}, "Custom")
	get("198.51.100.1", "safe.ru", "Custom")
	get("198.51.100.1", "test.ru", "direct")
	get("198.51.100.1", "doubleclick.net", "blocked")
	get("198.51.100.1", "stop.invalid", "blocked")
	install(splitPolicy{Preset: "full"}, "FI")
	get("198.51.100.1", "test.ru", "FI")
	// Target the SOCKS listener's exact local tuple. This lets Darwin
	// identify this test process while the fixture redirects the HTTP GET.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	get(addr.String(), "app.invalid", "FI")
	plan, err := tunPlan(vpn("next"), target, "", 0, nil, "app", splitRules{{"app", exe, "direct"}})
	if err != nil || !change(coreChange{Action: "stage", Config: plan}) || !change(coreChange{Action: "commit"}) {
		t.Fatal("app rules", err)
	}
	get(addr.String(), "app.invalid", "direct")
	get(addr.String(), "probe.example.org", "next")
}
