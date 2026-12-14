package main

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"oretrace/internal/library"
)

func TestGrotHomeAndRussianShortcuts(t *testing.T) {
	m := tuiModel{
		tuiLibrary:  tuiLibrary{home: true},
		tuiSession:  tuiSession{state: sessionEvent{State: offline}},
		tuiViewport: tuiViewport{width: 38, height: 18, monochrome: true},
	}
	visible := ansi.Strip(m.View().Content)
	if !strings.Contains(visible, "Inventory") || !strings.Contains(visible, "Portal") || strings.Count(visible, "\n")+1 > m.height {
		t.Fatalf("home did not fit or did not show the portal at %d × %d", m.width, m.height)
	}
	send := func(r rune) {
		t.Helper()
		next, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = next.(tuiModel)
	}
	send('Т') // Physical N.
	if m.subscription == nil || m.subscription.manual {
		t.Fatal("Russian N did not open the subscription form")
	}
	if view := ansi.Strip(m.View().Content); strings.Contains(view, "https://") || !strings.Contains(view, "▏") {
		t.Fatal("empty subscription field should show only the cursor")
	}
	send('ш') // Text entry must still use the typed letter.
	if m.subscription.address != "ш" {
		t.Fatalf("form changed typed text to %q", m.subscription.address)
	}
	m.width, m.height = 100, 26
	const link = "https://provider.test/sub/test-token"
	next, _ := m.Update(tea.PasteMsg{Content: link})
	m = next.(tuiModel)
	if !strings.Contains(ansi.Strip(m.View().Content), link) {
		t.Fatal("subscription form did not show the pasted URL")
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(tuiModel)
	send('и') // Physical B.
	if m.home || !strings.Contains(ansi.Strip(m.View().Content), "Select server") {
		t.Fatal("Russian B did not open the server list")
	}
	send('р')
	if !m.home {
		t.Fatal("Russian H did not return to portal")
	}
	send('и')
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyF1})
	m = next.(tuiModel)
	if !m.home {
		t.Fatal("F1 did not return to home")
	}
}

func TestServerLibraryImportsVLESSAndKeepsCollectionFocus(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	const link = "vless://" + id + "@manual.example:443#Personal"
	directory := t.TempDir()
	initial, _, err := library.ParseProfiles([]byte("vless://"+id+"@remote.example:443#Remote"), "Z Network")
	if err != nil {
		t.Fatal(err)
	}
	if err := library.SaveProfiles(directory, "initial", initial); err != nil {
		t.Fatal(err)
	}
	profiles, err := library.LoadProfiles(directory)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	defer workers.Wait()
	m := tuiModel{
		ctx: t.Context(), directory: directory, workers: &workers,
		tuiLibrary:  tuiLibrary{profiles: profiles},
		tuiViewport: tuiViewport{width: 90, height: 24},
	}
	m.rebuildCollections()
	m.search = true
	next, _ := m.Update(tea.PasteMsg{Content: link})
	m = next.(tuiModel)
	if m.subscription == nil || !m.subscription.manual || strings.Contains(m.View().Content, id) {
		t.Fatal("VLESS paste did not open a masked import form")
	}
	next, submit := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if submit == nil {
		t.Fatal("manual import did not start")
	}
	next, _ = next.Update(submit())
	m = next.(tuiModel)
	if !m.home || m.subscription != nil || len(m.filtered()) != 1 || m.filtered()[0].Name != "Personal" {
		t.Fatal("successful import did not select the Manual profile")
	}
	m.selectCollection("")
	if m.filtered()[m.cursor].Name != "Remote" {
		t.Fatal("returning to All servers lost the previously highlighted row")
	}
	if _, err := library.ImportManualVLESS(t.Context(), directory, link); err != nil {
		t.Fatal(err)
	}
	if _, err := library.ImportManualVLESS(t.Context(), directory, strings.Replace(link, ":443", ":65537", 1)); err == nil {
		t.Fatal("out-of-range VLESS port was accepted")
	}
	all, err := library.LoadProfiles(directory)
	if err != nil || len(all) != 2 {
		t.Fatalf("duplicate or invalid import changed the library: count %d, error %v", len(all), err)
	}
}

func TestServerLibraryDenseResults(t *testing.T) {
	const duplicateLabel = "🇫🇮 👩‍💻 芬兰   shared subscription premium backup profile longest display name TAIL_ONLY"
	profiles := make([]profile, 384)
	for i := range profiles {
		profiles[i] = profile{ID: fmt.Sprintf("%08x%08x", i, i+1), Name: duplicateLabel,
			Endpoint: fmt.Sprintf("edge-%03d.example:443", i), Group: "Provider", CollectionID: "one"}
	}
	m := tuiModel{
		tuiLibrary:  tuiLibrary{profiles: profiles},
		tuiSession:  tuiSession{state: sessionEvent{State: offline}},
		tuiViewport: tuiViewport{width: 108, height: 28},
	}
	m.rebuildCollections()
	m.selectCollection("one")
	visible := ansi.Strip(m.View().Content)
	if !strings.Contains(visible, "384 servers") || !strings.Contains(visible, "shared subscription") ||
		!strings.Contains(visible, "edge-000.example:443") || strings.Contains(visible, "edge-001.example:443") ||
		strings.Contains(visible, "0000000100000002") ||
		strings.Contains(visible, "#00000001") || strings.Contains(visible, "TAIL_ONLY") {
		t.Fatal("dense view did not reserve the selected address for the footer")
	}
	m.width = 38
	compact := ansi.Strip(m.View().Content)
	if !strings.Contains(compact, "edge-000.example:443") || strings.Contains(compact, "edge-002.example:443") {
		t.Fatal("compact view did not reserve the selected address for the footer")
	}
	m.width = 108
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m = next.(tuiModel)
	expected, _ := m.serverRows(len(m.sessionNotes()))
	if m.cursor != expected {
		t.Fatalf("page moved to row %d, want %d", m.cursor, expected)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	m = next.(tuiModel)
	for _, width := range []int{108, 48, 38} {
		m.width = width
		content := ansi.Strip(m.View().Content)
		if !strings.Contains(content, "TAIL_ONLY") || !strings.Contains(content, "Server details") ||
			!strings.Contains(content, profiles[m.cursor].ID) {
			t.Fatalf("full name or ID is missing at width %d", width)
		}
		for _, line := range strings.Split(content, "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatalf("line exceeds width %d: %q", width, line)
			}
		}
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(tuiModel)
	m.setProfileFilter("#0000003f")
	if got := m.filtered(); len(got) != 1 || got[0].Endpoint != "edge-063.example:443" {
		t.Fatalf("server ID did not resolve a single duplicate: %d results", len(got))
	}
}

func TestRefreshingLibraryInvalidatesProfileSearch(t *testing.T) {
	m := tuiModel{
		tuiLibrary: tuiLibrary{profiles: []profile{{ID: "saved", Name: "old-name"}}},
	}
	m.rebuildCollections()
	m.setProfileFilter("old")
	if len(m.filtered()) != 1 {
		t.Fatal("expected the original profile to match")
	}
	m.finishLibraryChange(libraryResult{profiles: []profile{{ID: "saved", Name: "renamed"}}})
	if len(m.filtered()) != 0 {
		t.Fatal("profile still matched its old name after refresh")
	}
	m.setProfileFilter("renamed")
	if got := m.filtered(); len(got) != 1 || got[0].ID != "saved" {
		t.Fatalf("updated name was not searchable: %+v", got)
	}
}

func TestHomePreservesSelectionWhenLeavingSearch(t *testing.T) {
	m := tuiModel{
		tuiLibrary: tuiLibrary{profiles: []profile{{ID: "de", Name: "DE"}, {ID: "fi", Name: "FI"}}, cursor: 1},
	}
	m.rebuildCollections()
	press := func(code rune) {
		t.Helper()
		next, _ := m.Update(tea.KeyPressMsg{Code: code})
		m = next.(tuiModel)
	}
	press(tea.KeyEscape)
	if !m.home || m.cursor != 1 {
		t.Fatalf("Esc changed the selected server to row %d", m.cursor)
	}
	press(tea.KeyF2)
	m.setProfileFilter("fi")
	press(tea.KeyF1)
	if m.filter != "" || m.cursor != 1 {
		t.Fatalf("F1 left a hidden filter or lost FI: filter=%q row=%d", m.filter, m.cursor)
	}
	press(tea.KeyF2)
	m.setProfileFilter("unknown")
	press(tea.KeyF1)
	if len(m.filtered()) != 2 || !m.home {
		t.Fatal("empty search left the home screen without a selectable profile")
	}
}

func TestHomeShowsSwitchOutcomeOverOldPing(t *testing.T) {
	de := profile{ID: "de", Name: "DE"}
	m := tuiModel{
		tuiLibrary: tuiLibrary{home: true, profiles: []profile{de}, httpNote: "HTTP ping · 1/2 OK"},
		tuiSession: tuiSession{state: sessionEvent{online, "HTTP 204"}, current: &de, cancel: func() {}, switchNote: "Could not switch to FI"},
	}
	for _, size := range [][2]int{{38, 18}, {80, 24}, {100, 28}} {
		m.width, m.height = size[0], size[1]
		content := ansi.Strip(m.View().Content)
		if !strings.Contains(content, m.switchNote) || strings.Count(content, "\n")+1 > m.height {
			t.Errorf("missing switch outcome or frame overflow at %dx%d", m.width, m.height)
		}
	}
}

func TestRefreshExitsMissingServerDetails(t *testing.T) {
	m := tuiModel{
		tuiLibrary: tuiLibrary{profiles: []profile{{ID: "de", Name: "DE"}}, serverDetails: true},
	}
	m.setProfileFilter("de")
	m.finishLibraryChange(libraryResult{profiles: []profile{{ID: "fi", Name: "FI"}}})
	if m.serverDetails {
		t.Fatal("invisible details still intercept keys after refresh")
	}
}

func TestTUIProxyModeRequiresExplicitDisconnectedToggle(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS proxy")
	}
	m := tuiModel{
		tuiLibrary:  tuiLibrary{home: true},
		tuiSession:  tuiSession{state: sessionEvent{State: offline}},
		tuiViewport: tuiViewport{width: 120, height: 26},
	}
	toggle := func(r rune) { m.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)}) }
	toggle('ь')
	if !m.config.systemProxy || m.cancel != nil || !strings.Contains(m.View().Content, "macOS proxy") {
		t.Fatal("Russian M should only select system proxy")
	}
	m.cancel = func() {}
	m.state = sessionEvent{State: online}
	toggle('m')
	if !m.config.systemProxy || !strings.Contains(m.View().Content, "macOS proxy enabled") {
		t.Fatal("changed the mode of a running session")
	}
	m.cancel = nil
	m.state = sessionEvent{State: offline}
	toggle('m')
	if m.config.systemProxy {
		t.Fatal("did not return to local mode")
	}
	m.state = sessionEvent{State: online}
	if !strings.Contains(m.View().Content, "Local SOCKS5 only") {
		t.Fatal("local HTTP probe must not imply system routing")
	}
}
