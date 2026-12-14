package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

//go:embed art/portal.png
var homePortalPNG []byte

const (
	portalFrames   = 16
	portalInterval = 80 * time.Millisecond
)

type portalTick struct{}

// The atlas contains one closed frame followed by two independent loops.
func (m tuiModel) portalIndex() int {
	switch m.state.State {
	case online:
		return 1 + m.portalFrame
	case starting, probing, checking, recovering, localReady, tunStarting, tunChecking:
		return 1 + portalFrames + m.portalFrame
	default:
		return 0
	}
}

func (m tuiModel) animatePortal() bool {
	return m.home && m.subscription == nil && !m.serverDetails && !m.blurred &&
		m.width >= 38 && m.height >= 18 && m.menuResizeUntil.IsZero() && m.portalIndex() != 0
}

func (m *tuiModel) schedulePortal(cmd tea.Cmd) tea.Cmd {
	if m.portalPending || !m.animatePortal() {
		return cmd
	}
	m.portalPending = true
	return tea.Batch(cmd, tea.Tick(portalInterval, func(time.Time) tea.Msg { return portalTick{} }))
}

// Keep at most one loop (1 MiB of text) while this window is animating.
// Never reuse controls across an outstanding Ghostty placement change.
func (m tuiModel) renderPortalTick(cmd tea.Cmd) (tuiModel, tea.Cmd) {
	if view := m.portalViews[m.portalFrame]; view != nil {
		m.menuView = view
		return m, cmd
	}
	if m.menuAssets == nil {
		view := m.grotView(nil)
		m.menuView = &view
	} else {
		m, cmd = m.withGrotMenu(cmd)
	}
	if !m.menuInFlight && len(m.menuView.Content) <= (1<<20)/portalFrames {
		m.portalViews[m.portalFrame] = m.menuView
	}
	return m, cmd
}

var portalImage = sync.OnceValue(func() image.Image {
	img, _ := png.Decode(bytes.NewReader(homePortalPNG))
	return img
})

// Cache only frames actually viewed at this size and color depth.
func cachedPortal(width, height int, color bool) func(int) []string {
	var frames [1 + 2*portalFrames]func() []string
	for i := range frames {
		frames[i] = sync.OnceValue(func() []string {
			img := portalImage()
			if img == nil {
				return nil
			}
			return renderPortalFrame(img, i, width, height, color)
		})
	}
	return func(index int) []string { return frames[index]() }
}

type portalSize struct {
	width       int
	color, mono func(int) []string
}

func newPortalSize(width, height int) portalSize {
	return portalSize{width, cachedPortal(width, height, true), cachedPortal(width, height, false)}
}

var (
	compactPortal = newPortalSize(19, 4)
	smallPortal   = newPortalSize(26, 8)
	widePortal    = newPortalSize(30, 10)
	largePortal   = newPortalSize(40, 14)
	fullPortal    = newPortalSize(48, 18)
)

func renderPortalFrame(img image.Image, frame, width, height int, color bool) []string {
	const frameHeight = 44
	const shades = " .:-=+*#%@"
	rows := make([]string, height)
	for y := range rows {
		var line strings.Builder
		py := frame*frameHeight + y*frameHeight/height
		for x := range width {
			px := 3 + x*48/width
			r, g, b, _ := img.At(px, py).RGBA()
			r2, g2, b2, _ := img.At(px, py+frameHeight/(2*height)).RGBA()
			if color {
				fmt.Fprintf(&line, "\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀", r>>8, g>>8, b>>8, r2>>8, g2>>8, b2>>8)
			} else {
				level := (3*(r+r2) + 6*(g+g2) + b + b2) / 20
				line.WriteByte(shades[level*9/0xffff])
			}
		}
		if color {
			line.WriteString("\x1b[0m")
		}
		rows[y] = line.String()
	}
	return rows
}

func (m tuiModel) viewHome(header string, notes []string, theme grotTheme) tea.View {
	panelWidth := min(110, m.width-2)
	contentWidth := panelWidth - 6
	detail := notes[1:min(3, len(notes))]
	// Reserve status rows so a new HTTP result cannot move the portal or buttons.
	if m.height >= 20 {
		detail = append([]string{"", ""}[:2-len(detail)], detail...)
	}
	room := m.height - 4 - len(detail)
	wide := contentWidth >= 64 && room >= 14
	buttonsRaised := wide && room >= 16
	inventory, heart := theme.panel, theme.panel
	if theme.color {
		inventory = lipgloss.NewStyle().Foreground(lipgloss.Color("#292929")).Background(lipgloss.Color("#C6C6C6"))
		heart = inventory
		if m.state.State == online {
			heart = heart.Foreground(lipgloss.Color("#B92031")).Bold(true)
		}
	}
	selected := "No saved profile"
	profiles := m.filtered()
	group, stack, position := "Add a subscription or VLESS", "", "Profiles"
	if len(profiles) > 0 {
		p := profiles[min(m.cursor, len(profiles)-1)]
		selected = profileDisplayName(p)
		group = p.Group
		position = fmt.Sprintf("Profiles   %d / %d", m.cursor+1, len(profiles))
		stack = strings.ToUpper(strings.Join([]string{p.Protocol, p.Transport, p.Security}, " / "))
		if p.Pool != nil {
			stack += fmt.Sprintf(" · %d routes", len(p.Pool.Members))
		}
	}
	status := m.config.sessionLabel(m.state.State)
	if status == "" {
		status = string(offline)
	}
	stateMark := "♡ "
	if m.state.State == online {
		stateMark = "♥ "
	}
	active := "—"
	if m.current != nil && m.hasSession() {
		active = profileDisplayName(*m.current)
	}
	portal, inventoryWidth := compactPortal, contentWidth
	if wide {
		portal = widePortal
		if contentWidth >= 96 && room >= 24 {
			portal = fullPortal
		} else if contentWidth >= 82 && room >= 20 {
			portal = largePortal
		}
		inventoryWidth -= portal.width + 6
	} else if room >= 16 {
		portal = smallPortal
	}
	boxWidth := inventoryWidth - 2
	left := []string{
		grotLine(inventory.Bold(true), boxWidth, "  Inventory"),
		grotLine(heart, boxWidth, "  "+stateMark+status),
		grotLine(inventory, boxWidth, "  Selected  "+selected),
		grotLine(inventory, boxWidth, "  Active    "+active),
	}
	portalLabel := "Portal · Local SOCKS5"
	if m.config.tun {
		portalLabel = "Portal · TUN"
	} else if m.config.systemProxy {
		portalLabel = "Portal · System proxy"
	}
	artWidth, load := portal.width, portal.mono
	if theme.color {
		load = portal.color
	}
	art := load(m.portalIndex())
	var body []string
	if wide {
		slot, focus, edge := theme.slot, theme.focus, inventory
		if theme.color {
			slot = slot.Background(lipgloss.Color("#303030")).Foreground(lipgloss.Color("#F4F4F4"))
			focus = inventory.Background(lipgloss.Color("#DDD9EB")).Bold(true)
			edge = inventory.Foreground(lipgloss.Color("#555555"))
			heart = slot.Foreground(lipgloss.Color("#C4C4C4"))
			if m.state.State == online {
				heart = heart.Foreground(lipgloss.Color("#FF4545"))
			}
		}
		start, end := edge.Render(" ▌"), edge.Render("▐ ")
		rim := func(style lipgloss.Style, text string) string {
			return start + grotLine(style, boxWidth-4, text) + end
		}
		rail := func(ch string) string { return grotLine(edge, boxWidth, " "+strings.Repeat(ch, boxWidth-2)) }
		left = []string{left[0], rail("▄"), rim(heart, " "+stateMark+status),
			rim(slot, " Active"), rim(slot, " "+active), rail("▀"),
			grotLine(inventory.Bold(true), boxWidth, "  "+position),
			grotLine(inventory, boxWidth, "  "+group),
			rim(focus, " › "+selected),
			grotLine(inventory, boxWidth, "  "+stack)}
		if len(art) >= 14 {
			left = slices.Insert(left, 1, grotLine(inventory, boxWidth, ""))
			left = slices.Insert(left, 7, grotLine(inventory, boxWidth, ""))
			left = slices.Insert(left, 10, rail("▄"))
			left = slices.Insert(left, 12, rail("▀"))
		}
		for len(left) < 1+len(art) {
			left = append(left, grotLine(inventory, boxWidth, ""))
		}
		left = theme.frame(left, inventoryWidth, inventory, true)
		right := []string{grotLine(theme.panelDim, artWidth+2, grotCenter(portalLabel, artWidth+2))}
		for _, row := range art {
			right = append(right, " "+row+" ")
		}
		for len(right) < len(left)-2 {
			right = append(right, grotLine(theme.slot, artWidth+2, ""))
		}
		right = theme.frame(right, artWidth+4, theme.slot, false)
		gap := grotLine(theme.panel, 2, "")
		for i, row := range left {
			body = append(body, row+gap+right[i])
		}
	} else {
		body = theme.frame(left, inventoryWidth, inventory, true)
		body = append(body, grotLine(theme.panelDim, contentWidth, grotCenter(portalLabel, contentWidth)))
		for _, row := range art {
			// Use the measured art width even when the monochrome row ends in spaces.
			leftPad := (contentWidth - artWidth) / 2
			body = append(body, strings.Repeat(" ", leftPad)+row+strings.Repeat(" ", contentWidth-artWidth-leftPad))
		}
	}
	action := "[Enter] Connect"
	if len(m.profiles) == 0 {
		action = "[Enter] Add link"
	} else if m.hasSession() {
		action = "[Enter] Switch"
		if m.current != nil && len(profiles) > 0 && profiles[m.cursor].ID == m.current.ID {
			action = "[D] Disconnect"
		}
	} else if m.config.tun {
		action = "[Enter] Start TUN"
	} else if m.config.systemProxy {
		action = "[Enter] Enable proxy"
	}
	buttons := []string{action, "[B/F2] Servers", "[N] Add URL"}
	if contentWidth < 54 {
		buttons = []string{"Enter Use", "B Servers", "N URL"}
	}

	body = append(body, theme.buttons(buttons, contentWidth, buttonsRaised, len(body))...)
	keys := "↑↓ Select   V VLESS   D Stop   Q Quit"
	if contentWidth < 44 {
		keys = "↑↓ Select   V Add   D Stop   Q Quit"
	}
	if m.tray != nil {
		keys = "Q Hide   D Stop   ↑↓ Select   V VLESS"
	} else if runtime.GOOS == "darwin" {
		modeKey := "M macOS proxy"
		if m.config.systemProxy {
			modeKey = "M Local only"
		}
		tunKey := "T TUN"
		if m.config.tun {
			tunKey = "T Local"
		}
		keys = tunKey + "   " + modeKey + "   " + keys
		if m.width < 68 {
			keys = tunKey + "  M Proxy  D Stop  Q Quit"
		}
	}
	return theme.screen("Grot", header, detail, body, []string{keys}, m.width, m.height, panelWidth)
}
