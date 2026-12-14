package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportXHTTPPreservesTransport(t *testing.T) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	query := url.Values{
		"type": {"xhttp"}, "security": {"reality"}, "encryption": {"none"},
		"sni": {"site.example"}, "fp": {"chrome"}, "sid": {"0123456789abcdef"},
		"pbk":  {base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())},
		"path": {"/stream"}, "mode": {"packet-up"}, "extra": {`{"xPaddingBytes":"150-250"}`},
	}
	line := "vless://11111111-1111-4111-8111-111111111111@node.example:443?" + query.Encode()
	body := base64.RawStdEncoding.EncodeToString([]byte(line + "#Shop\n" + line + "#API\nnot-a-link"))
	profiles, skipped, err := parseProfiles([]byte(body), "Lab")
	if err != nil || len(profiles) != 2 || skipped != 1 {
		t.Fatalf("profiles=%d skipped=%d err=%v", len(profiles), skipped, err)
	}
	if profiles[0].ID == profiles[1].ID || profiles[0].Name != "Shop" || profiles[1].Name != "API" {
		t.Fatal("distinct labels must remain selectable")
	}
	var data struct {
		Stream struct {
			Settings struct {
				Path  string          `json:"path"`
				Mode  string          `json:"mode"`
				Extra json.RawMessage `json:"extra"`
			} `json:"xhttpSettings"`
		} `json:"streamSettings"`
	}
	if err := json.Unmarshal(profiles[0].Outbound, &data); err != nil {
		t.Fatal(err)
	}
	stream := data.Stream.Settings
	if profiles[0].Transport != "xhttp" || profiles[0].Security != "reality" ||
		stream.Path != "/stream" || stream.Mode != "packet-up" || !strings.Contains(string(stream.Extra), "150-250") {
		t.Fatal("import lost XHTTP/REALITY attributes")
	}
}

func TestImportDoesNotReuseProviderListeners(t *testing.T) {
	body := []byte(`{"inbounds":[{"listen":"0.0.0.0","port":31415}],"outbounds":[
	{"tag":"safe","protocol":"vless","settings":{"address":"node.example","port":443}},
	{"tag":"linked","protocol":"vless","settings":{"address":"node.example","port":443},"proxySettings":{"tag":"safe"}},
	{"tag":"file","protocol":"vless","settings":{"address":"node.example","port":443},"streamSettings":{"tlsSettings":{"masterKeyLog":"/tmp/keylog"}}}
]}`)
	profiles, skipped, err := parseProfiles(body, "Lab")
	if err != nil || len(profiles) != 1 || skipped != 2 {
		t.Fatalf("profiles=%d skipped=%d err=%v", len(profiles), skipped, err)
	}
	config, err := xrayConfig(profiles[0], 11080, defaultProbeURL)
	if err != nil || strings.Contains(string(config), "31415") || !strings.Contains(string(config), "127.0.0.1") {
		t.Fatal("expected only the Oretrace loopback listener")
	}
}

func TestSubscriptionErrorsRedactCredentials(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Hwid") != "device-abcdef" {
			t.Error("device ID missing")
		}
		w.Header().Set("X-Hwid-Max-Devices-Reached", "true")
		w.WriteHeader(http.StatusNotFound)
	}))
	defer s.Close()
	headers := make(http.Header)
	headers.Set("X-Hwid", "device-abcdef")
	_, err := fetchSubscription(context.Background(), s.URL+"/test-private-token", headers, "")
	if err == nil || !strings.Contains(err.Error(), "device limit") || strings.Contains(err.Error(), "test-private-token") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSubscriptionRefreshKeepsStoredProfilesOnUnchangedOrInvalidResponse(t *testing.T) {
	const payload = "vless://11111111-1111-4111-8111-111111111111@node.example:443#Lab"
	type step struct {
		wantETag, replyETag, body string
		status                    int
	}
	steps := make(chan step, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next := <-steps
		if got := r.Header.Get("If-None-Match"); got != next.wantETag {
			t.Errorf("If-None-Match = %q, want %q", got, next.wantETag)
		}
		w.Header().Set("ETag", next.replyETag)
		w.WriteHeader(next.status)
		_, _ = w.Write([]byte(next.body))
	}))
	defer server.Close()
	directory := t.TempDir()
	ctx := context.Background()
	steps <- step{"", `"first"`, payload, http.StatusOK}
	if _, err := importSubscription(ctx, settings{}, directory, server.URL, "Lab", "", false, false); err != nil {
		t.Fatal(err)
	}
	id := shortHash(server.URL)
	path := filepath.Join(directory, "profiles", id+".json")
	read := func() []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	original := read()
	steps <- step{`"first"`, "", "", http.StatusNotModified}
	if result, err := refreshSubscription(ctx, directory, id); err != nil || !result.unchanged || result.profiles != 1 {
		t.Fatalf("304 refresh = %+v, %v", result, err)
	}
	if !bytes.Equal(original, read()) {
		t.Fatal("304 changed the saved collection")
	}
	steps <- step{`"first"`, `"second"`, payload, http.StatusOK}
	if result, err := refreshSubscription(ctx, directory, id); err != nil || !result.unchanged {
		t.Fatalf("identical payload refresh = %+v, %v", result, err)
	}
	metadataUpdated := read()
	steps <- step{`"second"`, `"invalid"`, "<html>", http.StatusOK}
	if _, err := refreshSubscription(ctx, directory, id); err == nil || !bytes.Equal(metadataUpdated, read()) {
		t.Fatalf("invalid payload changed saved collection or returned no error: %v", err)
	}
}

func TestRefreshedFocusPreservesUniqueIdentity(t *testing.T) {
	selected := profile{ID: "old", CollectionID: "sub", Protocol: "vless", Endpoint: "node:443",
		Name: "Old label", Outbound: json.RawMessage(`{"protocol":"vless","settings":{}}`)}
	renamed := selected
	renamed.ID, renamed.Name = "new", "New label"
	renamed.Outbound = json.RawMessage(`{"settings":{},"protocol":"vless"}`)
	other := renamed
	other.ID, other.CollectionID = "other", "other-sub"
	if got := refreshedFocus([]profile{other, renamed}, selected); got != 1 {
		t.Fatalf("renamed profile index = %d, want 1", got)
	}
	other.CollectionID = selected.CollectionID
	if got := refreshedFocus([]profile{other, renamed}, selected); got != -1 {
		t.Fatalf("ambiguous profile index = %d, want -1", got)
	}
	renamed.Name = selected.Name
	renamed.Outbound = json.RawMessage(`{"protocol":"vless","settings":{"updated":true}}`)
	if got := refreshedFocus([]profile{renamed}, selected); got != 0 {
		t.Fatalf("updated profile index = %d, want 0", got)
	}
}

func TestRefreshRejectsDeviceLimitWithPlaceholderProfile(t *testing.T) {
	const prefix = "vless://11111111-1111-4111-8111-111111111111@"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Hwid-Max-Devices-Reached", "true")
		_, _ = w.Write([]byte(prefix + "placeholder.example:443#Limit"))
	}))
	defer server.Close()
	dir := t.TempDir()
	profiles, _, err := parseProfiles([]byte(prefix+"original.example:443#Original"), "Lab")
	if err != nil {
		t.Fatal(err)
	}
	source := subscriptionSource{URL: server.URL, Group: "Lab"}
	if err := storeSubscription(t.Context(), dir, server.URL, profiles, source, responseValidator{}, false); err != nil {
		t.Fatal(err)
	}
	_, err = refreshSubscription(t.Context(), dir, shortHash(server.URL))
	if err == nil || !strings.Contains(err.Error(), "device limit") {
		t.Errorf("missing device limit error: %v", err)
	}
	saved, err := loadProfiles(dir)
	if err != nil || len(saved) != 1 || saved[0].Name != "Original" {
		t.Errorf("device limit replaced the saved server: %v", err)
	}
}
