package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const sampleSubscription = `[
 {"remarks":"🇩🇪 Авто • Германия","inbounds":[{"port":54321}],
 "outbounds":[
  {"tag":"proxy_1","protocol":"trojan","settings":{"address":"first.example","port":443,"password":"test"},"streamSettings":{"security":"tls","sockopt":{"domainStrategy":"AsIs"}}},
  {"tag":"proxy_2","protocol":"trojan","settings":{"address":"second.example","port":443,"password":"test"},"streamSettings":{"security":"tls"}},
  {"tag":"proxy_3","protocol":"trojan","settings":{"address":"chain.example","port":443},"streamSettings":{"sockopt":{"dialerProxy":"bridge"}}},
  {"tag":"other","protocol":"trojan","settings":{"address":"other.example","port":443}},
  {"tag":"direct","protocol":"freedom","settings":{}}
 ],
 "routing":{"rules":[{"network":"tcp,udp","balancerTag":"main"}],
 "balancers":[{"tag":"main","selector":["proxy_"],"fallbackTag":"proxy_2","strategy":{"type":"leastLoad"}}]},
 "burstObservatory":{"pingConfig":{"destination":"https://provider.example/"}}},
 {"remarks":"Alpha","outbounds":[{"tag":"proxy_1","protocol":"trojan","settings":{"address":"first.example","port":443}},{"protocol":"blackhole"}]}
]`

func TestDocumentSubscriptionRoundTrip(t *testing.T) {
	title := "🎄 Example 🎄"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Profile-Title", "base64:"+base64.StdEncoding.EncodeToString([]byte(title)))
		_, _ = w.Write([]byte(sampleSubscription))
	}))
	defer server.Close()
	dir := t.TempDir()
	imp, err := importSubscription(t.Context(), settings{}, dir, server.URL, "", "", false, true)
	if err != nil || imp.imported != 2 || imp.skipped != 1 || imp.group != title {
		t.Fatal(imp, err)
	}
	profiles, err := loadProfiles(dir)
	if err != nil || len(profiles) != 2 {
		t.Fatal(len(profiles), err)
	}
	p := profiles[0]
	if p.Name != "🇩🇪 Авто • Германия" || profiles[1].Name != "Alpha" || p.Pool == nil || len(p.Pool.Members) != 2 || p.Pool.Fallback != 1 || p.Pool.Skipped != 1 {
		t.Fatal("lost order, name or pool")
	}
	config, err := xrayConfig(p, 11080, defaultProbeURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"54321", "provider.example", "chain.example", "other.example", "freedom", "proxy_"} {
		if strings.Contains(string(config), key) {
			t.Fatalf("included provider field %s", key)
		}
	}
	var doc xrayDocument
	if json.Unmarshal(config, &doc) != nil || len(doc.Outbounds) != 2 || len(doc.Routing.Balancers) != 1 || doc.Routing.Balancers[0].FallbackTag != "member-1" || !strings.Contains(string(config), defaultProbeURL) {
		t.Fatal("missing local routing or observatory")
	}
	config, err = xrayConfig(p, 11080, "")
	if err != nil || strings.Contains(string(config), "Observatory") || strings.Contains(string(config), "first.example") || !strings.Contains(string(config), "second.example") {
		t.Fatal("disabled probes must only use fallback")
	}
	custom, err := importSubscription(t.Context(), settings{}, dir, server.URL, "Mine", "", true, true)
	if err != nil || custom.group != "Mine" {
		t.Fatal(custom, err)
	}
	title = "New title"
	for id, want := range map[string]string{imp.collectionID: title, custom.collectionID: "Mine"} {
		refresh, err := refreshSubscription(t.Context(), dir, id)
		if err != nil || refresh.group != want || refresh.unchanged != (want == "Mine") {
			t.Fatal(refresh, err)
		}
	}
}

func TestStoredPoolIsRevalidated(t *testing.T) {
	for _, raw := range []string{`{"sockopt":{"customSockopt":[]}}`, `{"sockopt":{"dialerProxy":"direct"}}`, `{"finalmask":{"tcp":[{"type":"script"}]}}`, `{"tlsSettings":{"keyFile":"/tmp/key"}}`} {
		p := profile{Outbound: json.RawMessage(`{"protocol":"trojan","settings":{}}`)}
		bad := json.RawMessage(`{"protocol":"trojan","settings":{},"streamSettings":` + raw + `}`)
		p.Pool = &routePool{Members: []json.RawMessage{bad}}
		if _, ok := restoreProfile(p); ok {
			t.Fatal("unsafe pool member accepted")
		}
	}
}
