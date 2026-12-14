package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"oretrace/internal/library"
)

func TestSplitMenuRoundTrip(t *testing.T) {
	dir := t.TempDir()
	request := func(command trayMenuCommand) splitReply {
		t.Helper()
		var output bytes.Buffer
		if err := replySplit(t.Context(), dir, command, &output); err != nil {
			t.Fatal(err)
		}
		var result splitReply
		if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.SplitID != command.ID {
			t.Fatal(err)
		}
		return result
	}
	read := trayMenuCommand{Action: "split-read", ID: "one"}
	initial := request(read)
	if initial.Policy == nil || initial.Policy.Preset != "full" || initial.Policy.Rules == nil || len(initial.Categories) != 1829 || initial.Categories["geoip:ru"] == 0 || initial.Categories["geosite:category-bank-ru"] == 0 {
		t.Fatal("missing initial policy or categories")
	}
	custom := &splitPolicy{Preset: "custom", Ads: true, Rules: splitRules{{"domain", "Safe.RU.", "vpn"}, {"geoip", "RU", "direct"}, {"geosite", "google", "block"}}}
	save := trayMenuCommand{Action: "split-save", ID: "two", Policy: custom, Revision: initial.Revision}
	updated := request(save)
	if updated.Policy == nil || updated.Revision == initial.Revision || updated.Policy.Rules[0].Value != "safe.ru" || updated.Categories != nil {
		t.Fatal(updated)
	}
	if stale := request(save); stale.Policy != nil || !strings.Contains(stale.ProblemText, "changed elsewhere") {
		t.Fatal(stale)
	}
	save.Revision = updated.Revision
	custom.Rules = append(custom.Rules, splitRule{"geoip", "ru", "block"})
	if bad := request(save); bad.Policy != nil || !strings.Contains(bad.ProblemText, "duplicates") {
		t.Fatal(bad)
	}
	custom.Rules[3] = splitRule{"geosite", "does-not-exist", "direct"}
	if bad := request(save); bad.Policy != nil || !strings.Contains(bad.ProblemText, "unknown") {
		t.Fatal(bad)
	}
	if request(read).Revision != updated.Revision {
		t.Fatal("invalid draft persisted")
	}
	rules, err := loadSplit(dir)
	if err != nil || len(rules) != 4 || rules[0].Value != "category-ads-all" || rules[1].Action != "vpn" {
		t.Fatal(rules, err)
	}
}
func TestSplitPreservesPreviousPolicy(t *testing.T) {
	dir := t.TempDir()
	store, err := library.Directory(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(store, splitFile)
	write := func(data string) {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"Direct":[{"Kind":"app","Value":"/Applications/Old.app"}]}`)
	cmd := func(args ...string) error { return splitCommand(t.Context(), dir, args, io.Discard) }
	p, err := loadPolicy(dir)
	if err != nil || p.Preset != "custom" || p.Rules[0].Action != "direct" {
		t.Fatal(p, err)
	}
	if cmd("preset", "full") != nil || cmd("add", "domain", "site.example", "block") == nil {
		t.Fatal("silently reactivated dormant exceptions")
	}
	p, err = loadPolicy(dir)
	if err != nil || len(p.Rules) != 1 || len(p.effective()) != 0 {
		t.Fatal(p, err)
	}
	if cmd("preset", "custom") != nil || cmd("add", "domain", "site.example", "block") != nil || cmd("ads", "on") != nil {
		t.Fatal("explicit activation failed")
	}
	rules, err := loadSplit(dir)
	if err != nil || len(rules) != 3 || rules[2].Action != "block" {
		t.Fatal(rules, err)
	}
	write(`{"Preset":"custom","Rules":[{"Kind":"geosite","Value":"expired-set","Action":"block"}]}`)
	if _, err := loadSplit(dir); err == nil {
		t.Fatal("opened with missing active category")
	}
	if cmd("preset", "full") != nil || cmd("remove", "geosite", "expired-set") != nil {
		t.Fatal("cannot recover retired category")
	}
	write("{")
	if cmd("reset") != nil {
		t.Fatal("reset failed")
	}
	backups, _ := filepath.Glob(filepath.Join(store, ".split-backup-*", splitFile))
	if len(backups) != 1 {
		t.Fatal(backups)
	}
	if b, _ := os.ReadFile(backups[0]); string(b) != "{" {
		t.Fatal("previous settings lost")
	}
	if p, err = loadPolicy(dir); err != nil || p.Preset != "full" {
		t.Fatal(p, err)
	}
}
