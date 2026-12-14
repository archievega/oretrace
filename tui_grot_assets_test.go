package main

import (
	"oretrace/internal/config"

	"image"
	"image/color"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

func TestGrotMovesExistingButtonPlacement(t *testing.T) {
	assets := &grotMenuAssets{buttons: image.NewNRGBA(image.Rect(0, 0, 200, 106))}
	before := grotMenuPlacement{width: 80, height: 24, cellWidth: 9, cellHeight: 18}
	before.buttons[0] = grotMenuButton{x: 4, y: 14, width: 20}
	after := before
	after.buttons[0].y++
	moved := assets.render(before, after)
	if strings.Contains(moved, "a=t") || strings.Contains(moved, "a=d") || !strings.Contains(moved, "a=p,i=181102,p=1") {
		t.Fatalf("moving the button must replace its placement only, got %q", moved)
	}

	after.buttons[0].focused = true
	if changed := assets.render(before, after); !strings.Contains(changed, "a=t") {
		t.Fatal("changing the focus did not send the highlighted sprite")
	}
}

func TestGrotKeepsTextControlsUntilResizeSettles(t *testing.T) {
	m := tuiModel{
		tuiViewport: tuiViewport{menuAssets: &grotMenuAssets{}, width: 108, height: 32, cellWidth: 9, cellHeight: 18},
	}
	m, _ = m.withGrotMenu(nil)
	m.menuPlacement, m.menuInFlight = m.menuDesired, false

	for _, width := range []int{90, 60, 98} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 32})
		m = next.(tuiModel)
		if m.menuDesired.width != 0 || !strings.Contains(m.View().Content, "Enter") {
			t.Fatalf("width %d: unexpected sprite upload or missing controls during resize", width)
		}
	}
	next, _ := m.Update(grotResizeSettled{})
	m = next.(tuiModel)
	if m.menuResizeUntil.IsZero() {
		t.Fatal("an early timer restarted graphics during the resize burst")
	}
	m.menuResizeUntil = time.Now().Add(-time.Second)
	next, _ = m.Update(grotResizeSettled{})
	m = next.(tuiModel)
	if m.menuDesired.width != 98 || !m.menuResizeUntil.IsZero() {
		t.Fatal("graphics did not resume at the final viewport size")
	}
}

func TestGrotDiscardsPreparedFrameAfterResize(t *testing.T) {
	assets := &grotMenuAssets{backdrop: image.NewNRGBA(image.Rect(0, 0, 2, 2))}
	m := tuiModel{
		tuiViewport: tuiViewport{menuAssets: assets, width: 54, height: 24, cellWidth: 1, cellHeight: 1, menuInFlight: true},
	}
	m, _ = m.withGrotMenu(nil)
	latest := m.menuDesired
	stale := latest
	stale.width--

	next, cmd := m.Update(grotMenuPrepared{placement: stale, graphics: "obsolete"})
	m = next.(tuiModel)
	frame, ok := cmd().(grotMenuPrepared)
	if !ok || frame.placement != latest {
		t.Fatalf("stale frame should be replaced before sending anything to Ghostty: %+v", frame.placement)
	}
	next, cmd = m.Update(frame)
	m = next.(tuiModel)
	raw, ok := cmd().(tea.RawMsg)
	if !ok {
		t.Fatal("current frame was not sent to Ghostty")
	}
	next, cmd = m.Update(raw)
	m = next.(tuiModel)
	if m.menuPlacement != latest || m.menuInFlight || cmd != nil {
		t.Fatal("graphics acknowledgement did not settle on the latest size")
	}
}

func TestGrotBackdropRetainsExactColorsWhenTiled(t *testing.T) {
	for _, size := range []int{2, 17} {
		source := image.NewNRGBA(image.Rect(3, 5, 3+size, 5+size))
		for y := range size {
			for x := range size {
				source.SetNRGBA(x+3, y+5, color.NRGBA{R: uint8(x * 4), G: uint8(y * 4), B: 100, A: 70})
			}
		}
		tile := darkenGrotBackdrop(source)
		_, indexed := tile.(*image.Paletted)
		if indexed != (size == 2) {
			t.Fatalf("unexpected color representation for %dx%d source: %T", size, size, tile)
		}
		const width, height, scale = 55, 53, 3
		rendered := grotMenuBackdropImage(tile, width, height, scale)
		for y := range height {
			for x := range width {
				want := color.NRGBA{R: uint8(x / scale % size), G: uint8(y / scale % size), B: 25, A: 255}
				got := color.NRGBAModel.Convert(rendered.At(x, y))
				if got != want {
					t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, got, want)
				}
			}
		}
	}
}

func TestGrotButtonRetainsAtlasPixels(t *testing.T) {
	atlas := image.NewNRGBA(image.Rect(0, 0, 200, 106))
	for y := range atlas.Rect.Dy() {
		for x := range atlas.Rect.Dx() {
			atlas.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 30, A: uint8(x + y)})
		}
	}
	const width, scale = 615, 3
	button := grotMenuButtonImage(atlas, 2, width, scale)
	for _, pt := range []struct{ x, y, atlasX int }{
		{0, 0, 0}, {15, 2, 5}, {588, 34, 4}, {614, 59, 199},
	} {
		want := atlas.NRGBAAt(pt.atlasX, 86+pt.y/scale)
		if got := button.NRGBAAt(pt.x, pt.y); got != want {
			t.Fatalf("pixel (%d,%d) = %v, want %v", pt.x, pt.y, got, want)
		}
	}
}

func TestPortalKeepsButtonCenterOnHTTPUpdate(t *testing.T) {
	p := profile{ID: "de", Name: "🇩🇪 Германия 3", Group: "🎄 EXAMPLE VPN 🎄"}
	for _, h := range []int{24, 26, 28, 32} {
		m := tuiModel{
			config:      runOptions{Settings: config.Settings{Accent: "#52E4B0"}},
			tuiLibrary:  tuiLibrary{home: true, profiles: []profile{p}},
			tuiViewport: tuiViewport{width: 120, height: h},
		}
		before := grotMenuPlacement{cellWidth: 19, cellHeight: 42}
		m.grotView(&before)
		m.current = &p
		m.cancel = func() {}
		m.state = httpProbeResult{status: 204, elapsed: 450 * time.Millisecond}.event()
		if m.state.Detail != "450 ms" {
			t.Fatalf("unexpected ping: %q", m.state.Detail)
		}
		after := grotMenuPlacement{cellWidth: 19, cellHeight: 42}
		view := m.grotView(&after)
		if before != after || after.buttonCount != 3 {
			t.Fatalf("height %d: moved buttons on probe update", h)
		}
		rows := strings.Split(view.Content, "\n")
		for i, key := range []string{"Disconnect", "Servers", "Add URL"} {
			b := after.buttons[i]
			if b.y+1 >= len(rows)-1 || !strings.Contains(rows[b.y], key) {
				t.Fatalf("height %d: %s not centered above footer", h, key)
			}
		}
	}
}

func TestButtonBitmapCenteredOnCaption(t *testing.T) {
	atlas := image.NewNRGBA(image.Rect(0, 0, 200, 106))
	for i := range atlas.Pix {
		atlas.Pix[i] = 255
	}
	for _, h := range []int{17, 18, 21, 34, 41, 42} {
		canvas := grotButtonCanvas(atlas, 1, 128, h)
		top, bottom := canvas.Rect.Dy(), 0
		for y := range canvas.Rect.Dy() {
			if canvas.NRGBAAt(64, y).A > 0 {
				top = min(top, y)
				bottom = y + 1
			}
		}
		if delta := 3*h - top - bottom; delta < 0 || delta > 1 || canvas.Rect.Dy() != 3*h {
			t.Fatalf("height %d: bitmap not centered", h)
		}
	}
}
