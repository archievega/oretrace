package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"slices"
	"testing"
)

func TestVPNOnlySplit(t *testing.T) {
	policy := []byte(`{"Version":1,"UID":501,"Apps":["/Applications/Chat.app"]}`)
	input, _ := json.Marshal(map[string]any{"Enabled": true, "Policy": policy})
	rules := splitRules{{"domain", "example.com", "direct"}, {"app", "/Applications/Chat.app", "direct"}, {"domain", "blocked.example", "block"}, {"domain", "private.example", "vpn"}}
	before := slices.Clone(rules)
	filtered, ip, err := applyGuard(input, 501, rules)
	if err != nil || ip.String() != "fd74:6f72:6755:8ece:6c84:2b39:643d:acea" || !slices.Equal(filtered, before[2:]) || !slices.Equal(rules, before) {
		t.Fatalf("guard = %v, %v, %v", filtered, ip, err)
	}
	for _, device := range []string{"utun9", ""} {
		data, err := tunPlan(profile{Outbound: json.RawMessage(`{"protocol":"trojan"}`)}, "https://probe.example/", device, 12000, url.UserPassword("test", "test"), "test", filtered)
		if err != nil || bytes.Contains(data, []byte("local-direct")) || bytes.Contains(data, []byte("freedom")) || !bytes.Contains(data, []byte("blocked.example")) {
			t.Fatalf("unsafe plan: %s %v", data, err)
		}
	}
	normal, marker, err := applyGuard([]byte(`{"Enabled":false}`), 501, rules)
	if err != nil || marker != nil || !slices.Equal(normal, before) {
		t.Fatal("split not restored")
	}
}

func TestVPNOnlyRejectsBadSettings(t *testing.T) {
	for _, input := range []string{"null", "{}", `{"Enabled":true}`, `{"Enabled":null}`, `{"Enabled":true,"Policy":"x"}`} {
		if _, _, err := applyGuard([]byte(input), 501, nil); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	for _, policy := range []guardPolicy{{1, 502, []string{"/Chat.app"}}, {1, 501, nil}, {1, 501, []string{"Chat.app"}}, {2, 501, []string{"/Chat.app"}}, {1, 501, []string{"/a/../Chat.app"}}} {
		raw, _ := json.Marshal(policy)
		data, _ := json.Marshal(map[string]any{"Enabled": true, "Policy": raw})
		if _, _, err := applyGuard(data, 501, nil); err == nil {
			t.Errorf("accepted %+v", policy)
		}
	}
}
