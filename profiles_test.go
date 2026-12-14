package main

import (
	"strings"
	"testing"

	"oretrace/internal/library"
)

func TestImportDoesNotReuseProviderListeners(t *testing.T) {
	body := []byte(`{"inbounds":[{"listen":"0.0.0.0","port":31415}],"outbounds":[
	{"tag":"safe","protocol":"vless","settings":{"address":"node.example","port":443}},
	{"tag":"linked","protocol":"vless","settings":{"address":"node.example","port":443},"proxySettings":{"tag":"safe"}},
	{"tag":"file","protocol":"vless","settings":{"address":"node.example","port":443},"streamSettings":{"tlsSettings":{"masterKeyLog":"/tmp/keylog"}}}
]}`)
	profiles, skipped, err := library.ParseProfiles(body, "Lab")
	if err != nil || len(profiles) != 1 || skipped != 2 {
		t.Fatalf("profiles=%d skipped=%d err=%v", len(profiles), skipped, err)
	}
	config, err := xrayConfig(profiles[0], 11080, defaultProbeURL)
	if err != nil || strings.Contains(string(config), "31415") || !strings.Contains(string(config), "127.0.0.1") {
		t.Fatal("expected only the Oretrace loopback listener")
	}
}
