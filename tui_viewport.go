package main

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

type tuiViewport struct {
	width           int
	height          int
	portalFrame     int
	portalViews     [portalFrames]*tea.View
	portalPending   bool
	blurred         bool
	menuAssets      *grotMenuAssets
	menuPlacement   grotMenuPlacement
	menuDesired     grotMenuPlacement
	menuInFlight    bool
	menuResizeUntil time.Time
	cellWidth       int
	cellHeight      int
	monochrome      bool
	menuView        *tea.View
}

func (m *tuiViewport) updateViewport(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.BlurMsg:
		m.blurred = true
	case tea.FocusMsg:
		m.blurred = false
	case tea.WindowSizeMsg:
		resized := m.width != msg.Width || m.height != msg.Height
		m.width, m.height = msg.Width, msg.Height
		if resized && m.menuAssets != nil {
			first := m.menuResizeUntil.IsZero()
			m.menuResizeUntil = time.Now().Add(grotResizeQuietPeriod)
			if first {
				return waitForGrotResize(grotResizeQuietPeriod)
			}
		}
	case grotResizeSettled:
		if delay := time.Until(m.menuResizeUntil); delay > 0 {
			return waitForGrotResize(delay)
		}
		m.menuResizeUntil = time.Time{}
		return tea.Raw(ansi.WindowOp(16))
	case uv.CellSizeEvent:
		m.cellWidth, m.cellHeight = msg.Width, msg.Height
	case tea.ColorProfileMsg:
		m.monochrome = msg.Profile <= colorprofile.Ascii
	}
	return nil
}
