package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"oretrace/internal/library"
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
	imp, err := library.ImportSubscription(t.Context(), dir, server.URL, library.ImportOptions{AddOnly: true})
	if err != nil || imp.Profiles != 2 || imp.Skipped != 1 || imp.Group != title {
		t.Fatal(imp, err)
	}
	profiles, err := library.LoadProfiles(dir)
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
	var doc struct {
		Outbounds []json.RawMessage
		Routing   struct {
			Balancers []struct{ FallbackTag string }
		}
	}
	if json.Unmarshal(config, &doc) != nil || len(doc.Outbounds) != 2 || len(doc.Routing.Balancers) != 1 || doc.Routing.Balancers[0].FallbackTag != "member-1" || !strings.Contains(string(config), defaultProbeURL) {
		t.Fatal("missing local routing or observatory")
	}
	config, err = xrayConfig(p, 11080, "")
	if err != nil || strings.Contains(string(config), "Observatory") || strings.Contains(string(config), "first.example") || !strings.Contains(string(config), "second.example") {
		t.Fatal("disabled probes must only use fallback")
	}
	custom, err := library.ImportSubscription(t.Context(), dir, server.URL, library.ImportOptions{Group: "Mine", Named: true, AddOnly: true})
	if err != nil || custom.Group != "Mine" {
		t.Fatal(custom, err)
	}
	title = "New title"
	for id, want := range map[string]string{imp.CollectionID: title, custom.CollectionID: "Mine"} {
		refresh, err := library.RefreshSubscription(t.Context(), dir, id)
		if err != nil || refresh.Group != want || refresh.Unchanged != (want == "Mine") {
			t.Fatal(refresh, err)
		}
	}
}
