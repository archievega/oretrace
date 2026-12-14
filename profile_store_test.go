package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"oretrace/internal/library"
)

// Compute legacy fixture IDs independently of the current storage code.
func fixtureHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", sum[:8])
}

func TestProfileLookup(t *testing.T) {
	dir := t.TempDir()
	ps, _, err := library.ParseProfiles([]byte(sampleSubscription), "Group")
	if err != nil {
		t.Fatal(err)
	}
	first, second := ps[0], ps[1]
	bad := first
	bad.Pool = &library.RoutePool{Members: []json.RawMessage{first.Outbound, json.RawMessage(`{"protocol":"freedom","settings":{}}`)}}
	if err := library.SaveProfiles(dir, "a", []profile{bad, first, first, second}); err != nil {
		t.Fatal(err)
	}
	if err := library.SaveProfiles(dir, "b", []profile{bad, second}); err != nil {
		t.Fatal(err)
	}
	all, err := library.LoadProfiles(dir)
	if err != nil || len(all) != 3 {
		t.Fatalf("valid profiles: %d, %v", len(all), err)
	}
	for _, want := range all {
		got, err := library.LoadProfileByID(dir, want.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("lookup mismatch for %s: %v", want.ID, err)
		}
	}
	got, err := library.LoadProfileByID(dir, first.ID)
	if err != nil || got.Name != first.Name || got.Pool == nil || got.Pool.Fallback != 1 {
		t.Fatalf("unique legacy ID: %v", err)
	}
	if _, err := library.LoadProfileByID(dir, second.ID); err == nil || !strings.Contains(err.Error(), "several collections") {
		t.Fatalf("ambiguous legacy ID: %v", err)
	}
	badID := fixtureHash(fixtureHash("b") + "\x00" + bad.ID)
	if _, err := library.LoadProfileByID(dir, badID); err == nil {
		t.Fatal("accepted invalid pool")
	}
}

func TestConnectProfileSelection(t *testing.T) {
	dir := t.TempDir()
	ps, _, err := library.ParseProfiles([]byte(sampleSubscription), "Group")
	if err != nil {
		t.Fatal(err)
	}
	// A legacy ID in another collection must not shadow the current ID.
	id := fixtureHash(fixtureHash("a") + "\x00" + ps[0].ID)
	ps[1].ID = id
	for i, key := range []string{"a", "b"} {
		if err := library.SaveProfiles(dir, key, ps[i:i+1]); err != nil {
			t.Fatal(err)
		}
	}
	selected, err := connectProfile(dir, []string{id})
	if err != nil || selected.ID != id || selected.Name != ps[0].Name {
		t.Fatalf("current ID did not win: %v", err)
	}
	if err := library.RememberProfile(dir, selected); err != nil {
		t.Fatal(err)
	}
	last, err := connectProfile(dir, []string{"--last"})
	if err != nil || !reflect.DeepEqual(last, selected) {
		t.Fatalf("last verified profile changed: %v", err)
	}
	// Still surface store errors even when the requested profile was found.
	if err := os.WriteFile(filepath.Join(dir, "profiles", "z.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := connectProfile(dir, []string{id}); err == nil || !strings.Contains(err.Error(), "z.json") {
		t.Fatalf("missed unreadable collection: %v", err)
	}
}

func BenchmarkProfileStore(b *testing.B) {
	dir := b.TempDir()
	ps, _, err := library.ParseProfiles([]byte(sampleSubscription), "Fixture")
	if err != nil {
		b.Fatal(err)
	}
	for n := range 4 {
		items := make([]profile, 100)
		for i := range items {
			p := ps[i%len(ps)]
			p.ID = fmt.Sprintf("profile-%d", i)
			p.Group = fmt.Sprintf("Group %d", n%2)
			items[i] = p
		}
		if err := library.SaveProfiles(dir, fmt.Sprint(n), items); err != nil {
			b.Fatal(err)
		}
	}
	id := fixtureHash(fixtureHash("3") + "\x00profile-98")
	b.Run("list", func(b *testing.B) {
		for b.Loop() {
			profiles, err := library.LoadProfiles(dir)
			if err != nil || len(profiles) != 400 {
				b.Fatal(err)
			}
		}
	})
	b.Run("byID", func(b *testing.B) {
		for b.Loop() {
			p, err := library.LoadProfileByID(dir, id)
			if err != nil || p.ID != id || p.Pool == nil {
				b.Fatal(err)
			}
		}
	})
	var library trayLibrary
	library.load(dir)
	session := traySession{directory: dir, library: &library}
	b.Run("trayCached", func(b *testing.B) {
		for b.Loop() {
			got, ok := session.target(id)
			if !ok || got.ID != id {
				b.Fatal("missing cached target")
			}
		}
	})
}
