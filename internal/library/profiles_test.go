package library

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
	profiles, skipped, err := ParseProfiles([]byte(body), "Lab")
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
	if _, err := ImportSubscription(ctx, directory, server.URL, ImportOptions{Group: "Lab"}); err != nil {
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
	if result, err := RefreshSubscription(ctx, directory, id); err != nil || !result.Unchanged || result.Profiles != 1 {
		t.Fatalf("304 refresh = %+v, %v", result, err)
	}
	if !bytes.Equal(original, read()) {
		t.Fatal("304 changed the saved collection")
	}
	steps <- step{`"first"`, `"second"`, payload, http.StatusOK}
	if result, err := RefreshSubscription(ctx, directory, id); err != nil || !result.Unchanged {
		t.Fatalf("identical payload refresh = %+v, %v", result, err)
	}
	metadataUpdated := read()
	steps <- step{`"second"`, `"invalid"`, "<html>", http.StatusOK}
	if _, err := RefreshSubscription(ctx, directory, id); err == nil || !bytes.Equal(metadataUpdated, read()) {
		t.Fatalf("invalid payload changed saved collection or returned no error: %v", err)
	}
}

func TestRefreshedFocusPreservesUniqueIdentity(t *testing.T) {
	selected := Profile{ID: "old", CollectionID: "sub", Protocol: "vless", Endpoint: "node:443",
		Name: "Old label", Outbound: json.RawMessage(`{"protocol":"vless","settings":{}}`)}
	renamed := selected
	renamed.ID, renamed.Name = "new", "New label"
	renamed.Outbound = json.RawMessage(`{"settings":{},"protocol":"vless"}`)
	other := renamed
	other.ID, other.CollectionID = "other", "other-sub"
	if got := MatchProfile([]Profile{other, renamed}, selected); got != 1 {
		t.Fatalf("renamed profile index = %d, want 1", got)
	}
	other.CollectionID = selected.CollectionID
	if got := MatchProfile([]Profile{other, renamed}, selected); got != -1 {
		t.Fatalf("ambiguous profile index = %d, want -1", got)
	}
	renamed.Name = selected.Name
	renamed.Outbound = json.RawMessage(`{"protocol":"vless","settings":{"updated":true}}`)
	if got := MatchProfile([]Profile{renamed}, selected); got != 0 {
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
	profiles, _, err := ParseProfiles([]byte(prefix+"original.example:443#Original"), "Lab")
	if err != nil {
		t.Fatal(err)
	}
	source := subscriptionSource{URL: server.URL, Group: "Lab"}
	if err := storeSubscription(t.Context(), dir, server.URL, profiles, source, responseValidator{}, false); err != nil {
		t.Fatal(err)
	}
	_, err = RefreshSubscription(t.Context(), dir, shortHash(server.URL))
	if err == nil || !strings.Contains(err.Error(), "device limit") {
		t.Errorf("missing device limit error: %v", err)
	}
	saved, err := LoadProfiles(dir)
	if err != nil || len(saved) != 1 || saved[0].Name != "Original" {
		t.Errorf("device limit replaced the saved server: %v", err)
	}
}

func TestStoredPoolIsRevalidated(t *testing.T) {
	for _, raw := range []string{`{"sockopt":{"customSockopt":[]}}`, `{"sockopt":{"dialerProxy":"direct"}}`, `{"finalmask":{"tcp":[{"type":"script"}]}}`, `{"tlsSettings":{"keyFile":"/tmp/key"}}`} {
		p := Profile{Outbound: json.RawMessage(`{"protocol":"trojan","settings":{}}`)}
		bad := json.RawMessage(`{"protocol":"trojan","settings":{},"streamSettings":` + raw + `}`)
		p.Pool = &RoutePool{Members: []json.RawMessage{bad}}
		if _, ok := restoreProfile(p); ok {
			t.Fatal("unsafe pool member accepted")
		}
	}
}
