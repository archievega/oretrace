package main

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func renderFixture(screen string) tuiModel {
	var m tuiModel
	m.tray = &trayView{}
	m.config.tun, m.config.Accent = true, "#52E4B0"
	m.httpChecks = make(map[string]profileHTTPCheck)
	for i := range 1000 {
		id := fmt.Sprintf("server-%04d", i)
		m.profiles = append(m.profiles, profile{
			ID: id, Name: []string{"🇩🇪 Германия", "🇫🇮 Финляндия · Mobile"}[i%2],
			Group: "Travel", CollectionID: "travel", Endpoint: id + ".example:443",
			Protocol: "trojan", Transport: "tcp", Security: "tls",
		})
		ping := int64(30 + (i*19)%370)
		m.httpChecks[id] = profileHTTPCheck{id: id, label: fmt.Sprintf("%d ms", ping), ok: true, milliseconds: ping}
	}
	m.width, m.height = 120, 34
	m.rebuildCollections()
	m.selectCollection("travel")
	m.cursor = 501
	m.current = &m.profiles[0]
	m.state = sessionEvent{State: online}
	switch screen {
	case "home":
		m.home = true
	case "servers":
		m.toggleHTTPSort()
	case "details":
		m.serverDetails = true
	case "import":
		m.handleLibraryPaste("https://travel.example/sub")
	}
	return m
}

var renderScreens = []struct{ name, title string }{
	{"home", "Grot"},
	{"servers", "Select server"},
	{"details", "Server details"},
	{"import", "Add subscription"},
}

func TestTUIRenderAfterResize(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	for _, screen := range renderScreens {
		t.Run(screen.name, func(t *testing.T) {
			m := renderFixture(screen.name)
			for _, mono := range []bool{false, true} {
				m.monochrome = mono
				first := m.View().Content
				for _, size := range [][2]int{{38, 18}, {80, 24}, {120, 34}} {
					next, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
					m = next.(tuiModel)
					view := m.View()
					if view.WindowTitle != "Oretrace / "+screen.title || !view.AltScreen || !view.ReportFocus {
						t.Fatalf("%v: unexpected screen %q or terminal modes", size, view.WindowTitle)
					}
					lines := strings.Split(view.Content, "\n")
					if len(lines) != m.height {
						t.Fatalf("%v: got %d lines", size, len(lines))
					}
					for i, line := range lines {
						if width := ansi.StringWidth(line); width > m.width {
							t.Fatalf("%v: row %d spans %d columns", size, i, width)
						}
					}
				}
				if m.View().Content != first {
					t.Fatalf("layout changed after a resize round trip (mono=%v)", mono)
				}
			}
		})
	}
}

func TestTUIPagingKeepsSelectionAcrossPanels(t *testing.T) {
	m := renderFixture("servers")
	step := func(code rune) {
		next, _ := m.Update(tea.KeyPressMsg{Code: code})
		m = next.(tuiModel)
	}
	cursor := m.cursor
	rows, _ := m.serverRows(len(m.sessionNotes()))
	step(tea.KeyPgDown)
	if m.cursor != cursor+rows {
		t.Fatalf("cursor=%d, want %d", m.cursor, cursor+rows)
	}
	selected := m.filtered()[m.cursor].ID
	step(tea.KeyLeft)
	step(tea.KeyPgUp)
	if m.collection != "" {
		t.Fatal("expected All servers")
	}
	step(tea.KeyPgDown)
	step(tea.KeyRight)
	if m.collection != "travel" || m.filtered()[m.cursor].ID != selected {
		t.Fatal("lost selection after paging through collections")
	}
	step(tea.KeyPgUp)
	if m.cursor != cursor || m.current.ID != m.profiles[0].ID {
		t.Fatal("paging changed the active profile or failed to restore the cursor")
	}
}

func BenchmarkTUIRender(b *testing.B) {
	b.Setenv("TERM", "xterm-256color")
	b.Setenv("NO_COLOR", "")
	for _, screen := range renderScreens {
		b.Run(screen.name, func(b *testing.B) {
			m := renderFixture(screen.name)
			b.ReportAllocs()
			for b.Loop() {
				_ = m.View()
			}
		})
	}
}

func BenchmarkTUIInteraction(b *testing.B) {
	b.Setenv("TERM", "xterm-256color")
	b.Setenv("NO_COLOR", "")
	b.Run("cold-portal", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = cachedPortal(48, 18, true)(1)
		}
	})
	b.Run("search-1000", func(b *testing.B) {
		m := renderFixture("home")
		m.setProfileFilter("mobile")
		b.ReportAllocs()
		for b.Loop() {
			m.setProfileFilter("Германия 02")
			m.setProfileFilter("mobile")
		}
	})
	b.Run("resize", func(b *testing.B) {
		m := renderFixture("servers")
		b.ReportAllocs()
		for b.Loop() {
			for _, w := range []int{38, 80, 120} {
				next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 30})
				m = next.(tuiModel)
				_ = m.View()
			}
		}
	})
}
