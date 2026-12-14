package main

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"oretrace/internal/config"
)

func TestHomePortalLoops(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	for _, size := range [][2]int{{38, 18}, {64, 26}, {80, 24}, {100, 26}, {120, 34}} {
		for _, mono := range []bool{false, true} {
			for _, state := range []sessionState{tunChecking, online} {
				t.Run(fmt.Sprintf("%dx%d/mono=%t/%s", size[0], size[1], mono, state), func(t *testing.T) {
					m := tuiModel{
						config:      runOptions{Settings: config.Settings{Accent: "#52E4B0"}, tun: true},
						tuiLibrary:  tuiLibrary{home: true},
						tuiSession:  tuiSession{state: sessionEvent{State: state}},
						tuiViewport: tuiViewport{width: size[0], height: size[1], monochrome: mono},
					}
					first := m.View().Content
					frames := map[string]bool{}
					for range portalFrames {
						content := m.View().Content
						frames[content] = true
						if lines := strings.Split(content, "\n"); len(lines) != m.height {
							t.Fatalf("height %d", len(lines))
						} else {
							for _, line := range lines {
								if ansi.StringWidth(line) > m.width {
									t.Fatal("overflow")
								}
							}
						}
						next, cmd := m.Update(portalTick{})
						m = next.(tuiModel)
						if !m.portalPending || cmd == nil {
							t.Fatal("lost animation timer")
						}
					}
					if m.View().Content != first || len(frames) < 2 {
						t.Fatalf("broken loop with %d distinct frames", len(frames))
					}
				})
			}
		}
	}
}

func TestHomePortalTimer(t *testing.T) {
	m := tuiModel{
		tuiLibrary:  tuiLibrary{home: true},
		tuiSession:  tuiSession{state: sessionEvent{State: online}},
		tuiViewport: tuiViewport{width: 100, height: 26},
	}
	step := func(msg tea.Msg) tea.Cmd {
		next, cmd := m.Update(msg)
		m = next.(tuiModel)
		return cmd
	}
	if step(tea.FocusMsg{}) == nil || step(tea.FocusMsg{}) != nil {
		t.Fatal("expected a single timer")
	}
	if step(portalTick{}) == nil || m.portalFrame != 1 {
		t.Fatal("timer failed to advance")
	}
	for _, pair := range [][2]tea.Msg{
		{tea.BlurMsg{}, tea.FocusMsg{}},
		{tea.KeyPressMsg{Code: tea.KeyF2}, tea.KeyPressMsg{Code: tea.KeyF1}},
		{tea.KeyPressMsg{Code: 'n', Text: "n"}, tea.KeyPressMsg{Code: tea.KeyEscape}},
		{tea.WindowSizeMsg{Width: 37, Height: 16}, tea.WindowSizeMsg{Width: 100, Height: 26}},
	} {
		step(pair[0])
		if step(portalTick{}) != nil || m.portalPending || m.portalFrame != 1 {
			t.Fatalf("still animating after %T", pair[0])
		}
		if step(pair[1]) == nil || !m.portalPending {
			t.Fatalf("stayed paused after %T", pair[1])
		}
	}
	for _, state := range []sessionState{offline, failed, stopping, degraded, unreachable} {
		m.state.State = state
		if step(portalTick{}) != nil || m.portalIndex() != 0 {
			t.Fatal("closed portal animated", state)
		}
	}
}

func TestPortalKeepsGrotPlacement(t *testing.T) {
	m := tuiModel{
		config:      runOptions{Settings: config.Settings{Accent: "#52E4B0"}},
		tuiLibrary:  tuiLibrary{home: true},
		tuiSession:  tuiSession{state: sessionEvent{State: online}},
		tuiViewport: tuiViewport{width: 100, height: 26, cellWidth: 9, cellHeight: 18, menuAssets: &grotMenuAssets{}},
	}
	m, _ = m.withGrotMenu(nil)
	m.menuPlacement, m.menuInFlight = m.menuDesired, false
	m, _ = m.withGrotMenu(nil)
	before := m.View().Content
	next, _ := m.Update(portalTick{})
	m = next.(tuiModel)
	if m.menuInFlight || m.menuDesired != m.menuPlacement || m.View().Content == before {
		t.Fatal("stale frame or unexpected sprite upload")
	}
}
func TestPortalFrameCacheFollowsUpdates(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "")
	for _, native := range []bool{false, true} {
		for _, mono := range []bool{false, true} {
			m := renderFixture("home")
			m.monochrome = mono
			if native {
				m.cellWidth, m.cellHeight, m.menuAssets = 9, 18, &grotMenuAssets{}
				m, _ = m.withGrotMenu(nil)
				m.menuPlacement, m.menuInFlight = m.menuDesired, false
				m, _ = m.withGrotMenu(nil)
			}
			step := func(msg tea.Msg) {
				t.Helper()
				next, _ := m.Update(msg)
				m = next.(tuiModel)
				var placement *grotMenuPlacement
				if native && !mono && !m.menuInFlight && m.menuResizeUntil.IsZero() {
					placement = &grotMenuPlacement{cellWidth: m.cellWidth, cellHeight: m.cellHeight}
				}
				if got, want := m.View().Content, m.grotView(placement).Content; got != want {
					t.Fatalf("stale render after %T, native=%v mono=%v frame=%d", msg, native, mono, m.portalFrame)
				}
			}
			for range portalFrames {
				step(portalTick{})
			}
			first := m.portalViews[1]
			step(portalTick{})
			if first == nil || m.menuView != first {
				t.Fatal("did not reuse the completed frame")
			}
			step(traySnapshot{Active: trayProfile{"new", "🇫🇮 New"}, Event: sessionEvent{State: tunChecking}})
			if m.portalViews[1] != nil {
				t.Fatal("stale connection frame")
			}
			for range portalFrames + 1 {
				step(portalTick{})
			}
			step(tea.KeyPressMsg{Code: tea.KeyDown})
			step(portalTick{})
			step(tea.BlurMsg{})
			step(tea.FocusMsg{})
			step(tea.WindowSizeMsg{Width: 38, Height: 18})
			step(portalTick{})
			step(tea.WindowSizeMsg{Width: 24, Height: 12})
		}
	}
}

func BenchmarkPortalAnimation(b *testing.B) {
	b.Setenv("TERM", "xterm-256color")
	b.Setenv("NO_COLOR", "")
	m := renderFixture("home")
	step := func() {
		next, _ := m.Update(portalTick{})
		m = next.(tuiModel)
		_ = m.View()
	}
	for range portalFrames {
		step()
	}
	b.ReportAllocs()
	for b.Loop() {
		step()
	}
}
