package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"oretrace/internal/library"
	"oretrace/internal/netwatch"
)

func TestTrayReconnectAfterDarkWake(t *testing.T) {
	dir := t.TempDir()
	profiles, _, err := library.ParseProfiles([]byte("vless://11111111-1111-4111-8111-111111111111@de.example:443#DE"), "Lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := library.SaveProfiles(dir, "test", profiles); err != nil {
		t.Fatal(err)
	}
	profiles, err = library.LoadProfiles(dir)
	if err != nil || len(profiles) != 1 {
		t.Fatal(err)
	}
	id := profiles[0].ID
	s := traySession{directory: dir, client: filepath.Join(dir, "client"), updates: make(chan trayUpdate, 8)}
	if err := os.WriteFile(s.client, []byte(`#!/bin/sh
echo "$5" >> "$2/events"
echo profile >&2
if [ ! -e "$2/ready" ]; then exit 1; fi
echo 'TUN verified — HTTP 204 · 57 ms' >&2
`), 0700); err != nil {
		t.Fatal(err)
	}
	next := func() {
		t.Helper()
		select {
		case u := <-s.updates:
			s.update(u)
		case <-time.After(10 * time.Second):
			t.Fatal("no CLI update")
		}
	}
	helper := func() (bool, error) { return true, nil }
	s.Active = trayProfile{ID: id, Name: "DE"}
	s.Since = 123
	s.sleeping = true
	s.update(trayUpdate{exited: true, failed: true})
	s.reconnect(helper)
	if s.process != nil || s.retry != nil || s.Event.State != recovering || s.Since != 0 {
		t.Fatal("background wake started a process or lost the verified target")
	}
	available := false
	s.network = trayNetwork{read: func() (netwatch.Path, bool) {
		return netwatch.Path{Available: available}, true
	}, helper: helper}
	for range 5 {
		s.sleeping = true
		s.wake()
		if s.process != nil || s.retries != 1 {
			t.Fatal("consumed retry during offline wake")
		}
	}
	s.nextAttempt = time.Now().Add(time.Minute)
	available = true
	s.checkReconnect()
	if s.process == nil || s.retry != nil {
		t.Fatal("new route did not immediately start the replacement CLI")
	}
	s.wake()
	next()
	s.wake() // duplicate wake after the first launch already failed
	msg := s.menuMessage("")
	if !msg.Running || msg.Verified || msg.ID != id || s.retry == nil || s.process != nil {
		t.Fatal("failed first retry left no cancellable reconnect", msg)
	}
	s.connect(id)
	next()
	if s.retry == nil || s.Event.State != recovering {
		t.Fatal("retrying the same profile manually lost reconnect intent")
	}
	s.stop()
	s.Paused, s.ResumeAt = trayProfile{ID: id, Name: "DE"}, 1
	s.resume()
	next()
	if s.retry == nil || s.Event.State != recovering {
		t.Fatal("DNS failure after pause lost reconnect intent")
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	s.reconnect(helper)
	if s.menuMessage("").Verified {
		t.Fatal("reused the previous GET")
	}
	next()
	if s.Event.State != online || s.retries != 0 || s.retry != nil {
		t.Fatal("did not confirm the replacement", s.traySnapshot)
	}
	next() // unexpected clean exit also needs a retry
	if s.retry == nil {
		t.Fatal("missing reconnect timer")
	}
	s.stop()
	s.reconnect(helper)
	events, err := os.ReadFile(filepath.Join(dir, "events"))
	if err != nil || string(events) != strings.Repeat(id+"\n", 4) || s.process != nil || s.Event.State != offline || s.retry != nil {
		t.Fatal("manual stop failed or duplicate launch", string(events), s.traySnapshot, err)
	}
}

func TestTrayProfileCacheInvalidatesOnReplacement(t *testing.T) {
	dir := t.TempDir()
	ps, _, err := library.ParseProfiles([]byte(sampleSubscription), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := library.SaveProfiles(dir, "cache", ps); err != nil {
		t.Fatal(err)
	}
	var cache trayLibrary
	cache.load(dir)
	s := traySession{directory: dir, library: &cache}
	id := cache.Servers[0].ID
	if _, ok := s.target(id); !ok || !cache.current(dir) {
		t.Fatal("missing cached profile")
	}
	if !cache.verified(dir, id) || cache.verified(dir, id) {
		t.Fatal("redundant cache update")
	}
	if err := library.SaveProfiles(dir, "cache", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.target(id); ok {
		t.Fatal("reused removed profile")
	}
}

func TestTrayReconnectRequiresPriorVerificationAndHelper(t *testing.T) {
	s := traySession{}
	s.Active = trayProfile{ID: "test"}
	s.update(trayUpdate{exited: true, failed: true})
	if s.Event.State != failed || s.retries != 0 {
		t.Fatal("retried an unverified initial connection")
	}
	s.Active = trayProfile{ID: "test"}
	s.Since = 1
	s.update(trayUpdate{exited: true, failed: true})
	s.reconnect(func() (bool, error) { return false, nil })
	if s.Event.State != failed || s.retry != nil || s.retries != 0 || s.Active.ID != "" {
		t.Fatal("kept retrying without an installed helper")
	}
}

// A disposable CLI and a private Unix socket exercise the same ownership
// boundary as Ghostty and the status item, without opening a network device.
func TestTrayLifecycle(t *testing.T) {
	dir := t.TempDir()
	const prefix = "vless://11111111-1111-4111-8111-111111111111@"
	ps, _, err := library.ParseProfiles([]byte(prefix+"de.example:443#DE\n"+prefix+"fi.example:443#FI"), "Lab")
	if err != nil {
		t.Fatal(err)
	}
	if err = library.SaveProfiles(dir, "test", ps); err != nil {
		t.Fatal(err)
	}
	ps, err = library.LoadProfiles(dir)
	if err != nil || len(ps) != 2 {
		t.Fatal(err)
	}
	cli := filepath.Join(dir, "client")
	script := `#!/bin/sh
set -eu
[ "$3" = --tun ] && [ "$4" = connect ] || exit 3
trap 'echo stopped >> "$2/events"; exit 0' INT
echo "$5" >> "$2/events"
echo 'fixture profile' >&2
echo 'TUN switch ready' >&2
echo 'Preparing TUN — secret detail' >&2
echo 'TUN verified — private host' >&2
if [ "$5" = "$ORETRACE_TEST_DE" ]; then
    IFS= read -r target
    echo "TUN switched — $target" >&2
    echo 'TUN verified — 45 ms' >&2
fi
while true; do sleep 0.05; done
`
	t.Setenv("ORETRACE_TEST_DE", ps[0].ID)
	if err = os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("/tmp", "oretrace-tray-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(root)
	socket := filepath.Join(root, "test.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	commands := make(chan trayMenuCommand, 2)
	done := make(chan error, 1)
	var unixTime atomic.Int64
	unixTime.Store(time.Now().Unix())
	clock := func() time.Time { return time.Unix(unixTime.Load(), 0) }
	network := trayNetwork{read: simulatedAvailablePath, helper: func() (bool, error) { return true, nil }}
	go func() { done <- trayLoop(ctx, l, dir, cli, &trayMenu{commands: commands}, clock, network) }()
	attach := func() *trayView {
		c, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		v := &trayView{Conn: c, reader: json.NewDecoder(c)}
		if err = v.send(trayRequest{Action: "attach"}); err != nil {
			t.Fatal(err)
		}
		return v
	}
	send := func(v *trayView, id string) {
		t.Helper()
		if err := v.send(trayRequest{"connect", id}); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(v *trayView, state sessionState, id string) traySnapshot {
		t.Helper()
		_ = v.SetReadDeadline(time.Now().Add(4 * time.Second))
		for {
			var snapshot traySnapshot
			if err := v.reader.Decode(&snapshot); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(snapshot.Event.Detail, "secret") || strings.Contains(snapshot.Event.Detail, "private") {
				t.Fatal("raw CLI detail leaked")
			}
			if snapshot.Event.State == failed {
				t.Fatal(snapshot.Event)
			}
			if snapshot.Event.State == state && snapshot.Active.ID == id {
				return snapshot
			}
		}
	}
	de, fi := ps[0].ID, ps[1].ID
	v := attach()
	expect(v, offline, "")
	send(v, de)
	expect(v, online, de)
	v.Close()
	v = attach()
	expect(v, online, de)
	send(v, de)
	send(v, fi)
	for {
		if snapshot := expect(v, online, de); snapshot.Next.ID == fi {
			break
		}
	}
	expect(v, online, fi)
	commands <- trayMenuCommand{Action: "favorite", ID: de}
	// An expired action from the previous profile must never pause the new one.
	commands <- trayMenuCommand{Action: "pause", ID: de, Minutes: 5}
	commands <- trayMenuCommand{Action: "pause", ID: fi, Minutes: 5}
	paused := expect(v, trayPaused, "")
	if paused.Paused.ID != fi || paused.ResumeAt != unixTime.Load()+300 || paused.Since != 0 {
		t.Fatal(paused)
	}
	v.Close()
	unixTime.Add(700) // sleep through the deadline
	commands <- trayMenuCommand{Action: "wake"}
	v = attach()
	expect(v, online, fi)
	commands <- trayMenuCommand{Action: "pause", ID: fi, Minutes: 15}
	expect(v, trayPaused, "")
	commands <- trayMenuCommand{Action: "resume", ID: fi}
	expect(v, online, fi)
	commands <- trayMenuCommand{Action: "pause", ID: fi, Minutes: 60}
	expect(v, trayPaused, "")
	commands <- trayMenuCommand{Action: "disconnect", ID: fi}
	expect(v, offline, "")
	unixTime.Add(4000)
	commands <- trayMenuCommand{Action: "wake"}
	commands <- trayMenuCommand{Action: "connect", ID: de}
	expect(v, online, de)
	v.Close()
	commands <- trayMenuCommand{Action: "quit"}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("background session did not shut down")
	}
	events, err := os.ReadFile(filepath.Join(dir, "events"))
	if err != nil || string(events) != de+"\nstopped\n"+strings.Repeat(fi+"\nstopped\n", 2)+de+"\nstopped\n" {
		t.Fatalf("unexpected CLI starts/stops: %q, %v", events, err)
	}
	var library trayLibrary
	library.load(dir)
	if !slices.Equal(library.Favorites, []string{de}) || !slices.Equal(library.Recent, []string{de, fi}) {
		t.Fatal(library.trayPreferences)
	}
	library.favorite(dir, de)
	library.load(dir)
	if len(library.Favorites) != 0 {
		t.Fatal("could not remove favorite")
	}
}

func TestTrayStatusDoesNotMoveSelection(t *testing.T) {
	m := tuiModel{
		tray: &trayView{}, config: runOptions{tun: true},
		tuiLibrary:  tuiLibrary{profiles: []profile{{ID: "de", Name: "DE"}, {ID: "fi", Name: "FI"}}, cursor: 1, home: true},
		tuiViewport: tuiViewport{width: 100, height: 26},
	}
	m.rebuildCollections()
	m.applyTray(traySnapshot{Active: trayProfile{"de", "DE"}, Event: sessionEvent{State: online}})
	if !m.hasSession() || m.current.ID != "de" || m.cursor != 1 || m.cancel != nil || !m.animatePortal() {
		t.Fatal("incorrect attached state")
	}
	for _, label := range []string{"Q Hide", "TUN verified", "FI", "DE"} {
		if !strings.Contains(m.View().Content, label) {
			t.Errorf("missing %q", label)
		}
	}
}

func TestTrayMenuPrivacyAndDuplicates(t *testing.T) {
	dir := t.TempDir()
	const secret = "11111111-1111-4111-8111-111111111111"
	var raw strings.Builder
	for i := range 500 {
		fmt.Fprintf(&raw, "vless://%s@node-%d.example:443#Germany\n", secret, i)
	}
	profiles, _, err := library.ParseProfiles([]byte(raw.String()), "Home")
	if err != nil {
		t.Fatal(err)
	}
	for _, collection := range []string{"a", "b"} {
		if err := library.SaveProfiles(dir, collection, profiles); err != nil {
			t.Fatal(err)
		}
	}
	var l trayLibrary
	l.load(dir)
	if len(l.Servers) != 1000 {
		t.Fatal(len(l.Servers))
	}
	first, other := l.Servers[0], l.Servers[500]
	if first.Name != other.Name || first.Group == other.Group || first.ID == other.ID || first.Endpoint == l.Servers[1].Endpoint {
		t.Fatal("ambiguous profile identity")
	}
	l.favorite(dir, other.ID)
	l.favorite(dir, "invalid")
	l.load(dir)
	if !slices.Equal(l.Favorites, []string{other.ID}) {
		t.Fatal(l.Favorites)
	}
	encoded, err := json.Marshal(l)
	if err != nil || strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), "vless://") {
		t.Fatal("credentials in menu")
	}
	path := filepath.Join(dir, "profiles", trayPreferencesFile)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("shortcuts not private")
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "example") || strings.Contains(string(data), "Germany") {
		t.Fatal("persisted display details")
	}
}
func TestTrayMissingPausedProfile(t *testing.T) {
	s := traySession{directory: t.TempDir()}
	s.Paused = trayProfile{ID: "removed", Name: "DE"}
	s.ResumeAt = 1
	s.Event.State = trayPaused
	s.resume()
	if s.process != nil || s.Event.State != failed || s.ResumeAt != 0 {
		t.Fatal("resumed an unavailable profile", s.traySnapshot)
	}
}
func TestTrayProbeDetail(t *testing.T) {
	const valid = "HTTP 204 · 74 ms"
	if probeLatency(valid) != "74 ms" || probeLatency("74 ms") != "74 ms" {
		t.Fatal("valid latency dropped")
	}
	for _, invalid := range []string{valid + " private data", "HTTP 204 · -1 ms", "HTTP 0 · 200 ms", "HTTP 204 · 12 ms\n", "token", "74 ms extra", "-1 ms", "600001 ms", "74 ms\n"} {
		if probeLatency(invalid) != "" {
			t.Fatal("raw detail accepted")
		}
	}
}
