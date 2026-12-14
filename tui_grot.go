package main

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type grotTheme struct {
	native                                                                  *grotMenuPlacement
	color                                                                   bool
	bar, panel, panelDim, well, wellDim, slot, focus, field, live, accepted lipgloss.Style
}

func newGrotTheme(accent string, color bool) grotTheme {
	if !color || accent == "" {
		bold := lipgloss.NewStyle().Bold(true)
		return grotTheme{bar: bold, focus: bold, live: bold, accepted: bold}
	}
	paint := func(foreground, background string) lipgloss.Style {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(foreground)).Background(lipgloss.Color(background))
	}
	return grotTheme{
		color:    true,
		bar:      paint("#AAAAAA", "#100D0B"),
		panel:    paint("#FFFFFF", "#100E0D"),
		panelDim: paint("#AAAAAA", "#100E0D"),
		well:     paint("#FFFFFF", "#100E0D"),
		wellDim:  paint("#AAAAAA", "#100E0D"),
		slot:     paint("#EEEEEE", "#100E0D"),
		focus:    paint("#FFFFFF", "#282522").Bold(true),
		field:    paint("#FFFFFF", "#090808"),
		live:     paint(accent, "#100E0D").Bold(true),
		accepted: paint("#80FF20", "#100E0D"),
	}
}

func (g grotTheme) httpPingStyle(base lipgloss.Style, check profileHTTPCheck) lipgloss.Style {
	if !g.color || check.label == "" || check.label == httpCheckPending {
		return base
	}
	color := "#FF7373"
	switch {
	case check.ok && check.milliseconds < 90:
		color = "#8DDD72"
	case check.ok && check.milliseconds < 150:
		color = "#F6D65C"
	case check.ok && check.milliseconds < 300:
		color = "#FFAA61"
	}
	return base.Foreground(lipgloss.Color(color))
}

func grotLine(style lipgloss.Style, width int, label string) string {
	label = ansi.Truncate(label, max(0, width), "…")
	return style.Render(label + strings.Repeat(" ", max(0, width-ansi.StringWidth(label))))
}

func grotCenter(text string, width int) string {
	return strings.Repeat(" ", max(0, (width-ansi.StringWidth(text))/2)) + text
}

func (g grotTheme) frame(lines []string, width int, face lipgloss.Style, focused bool) []string {
	width = max(3, width)
	inside := width - 2
	edge := face
	if g.color {
		color := "#494847"
		if focused {
			color = "#C4C4C4"
		}
		edge = edge.Foreground(lipgloss.Color(color))
	}
	rows := make([]string, 0, len(lines)+2)
	line := strings.Repeat("─", inside)
	rows = append(rows, edge.Render("┌"+line+"┐"))
	side := edge.Render("│")
	for _, line := range lines {
		rows = append(rows, side+line+side)
	}
	return append(rows, edge.Render("└"+line+"┘"))
}

func (g grotTheme) buttons(labels []string, width int, raised bool, bodyRow int) []string {
	if !raised {
		return []string{grotLine(g.panelDim, width, strings.Join(labels, "  "))}
	}
	rows := make([]string, 3)
	gaps := len(labels) - 1
	remaining := width - 2*gaps
	left := 0
	for i, label := range labels {
		buttonWidth := remaining / (len(labels) - i)
		remaining -= buttonWidth
		g.placeButton(left, bodyRow+1, buttonWidth, i == 0)
		left += buttonWidth + 2
		box := g.menuButton(label, buttonWidth, i == 0)
		for y, line := range box {
			if i != 0 {
				rows[y] += grotLine(g.panel, 2, "")
			}
			rows[y] += line
		}
	}
	return rows
}

func (g grotTheme) placeButton(x, y, width int, focused bool) {
	if g.native == nil {
		return
	}
	g.native.buttons[g.native.buttonCount] = grotMenuButton{x: x, y: y, width: width, focused: focused}
	g.native.buttonCount++
}

func (g grotTheme) menuButton(label string, width int, primary bool) []string {
	inside := width - 2
	if g.native != nil {
		caption := lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF"))
		return []string{grotLine(g.panel, width, ""), grotLine(caption, width, grotCenter(label, width)), grotLine(g.panel, width, "")}
	}
	face := g.panel
	if g.color {
		face = face.Background(lipgloss.Color("#666666"))
	}
	return g.frame([]string{grotLine(face, inside, grotCenter(label, inside))}, width, face, primary)
}

func (g grotTheme) screen(title, header string, notes, content, footer []string, width, height, panelWidth int) tea.View {
	inside := panelWidth - 2
	rowWidth := inside - 4
	// Reserve the header, title, separator and footer before adding padding.
	padding := height - 3 - len(footer) - len(notes) - len(content)
	rows := make([]string, 0, len(content)+len(notes)+2)
	if padding > 0 {
		rows = append(rows, grotLine(g.panel, rowWidth, ""))
	}
	for _, note := range notes {
		rows = append(rows, grotLine(g.panelDim, rowWidth, note))
	}
	bodyStart := len(rows)
	rows = append(rows, content...)
	if padding > 1 {
		rows = append(rows, grotLine(g.panel, rowWidth, ""))
	}
	// Keep the large ANSI rows intact until the final join. Wrapping a row
	// in multiple layers of padding otherwise copies the entire portal each time.
	parts := make([]string, 0, 4*len(rows)+len(footer)+6)
	parts = append(parts, grotLine(g.bar, width, header))
	blank := "\n" + strings.Repeat(" ", width)
	extra := max(0, height-1-len(footer)-len(rows)-2)
	for range extra / 2 {
		parts = append(parts, blank)
	}
	title = ansi.Truncate(title, width-4, "…")
	titleWidth := ansi.StringWidth(title) + 2
	titleX := (width - titleWidth) / 2
	titleStyle := g.panel
	if g.native != nil {
		titleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF"))
	}
	parts = append(parts, "\n", strings.Repeat(" ", titleX), titleStyle.Render(" "+title+" "), strings.Repeat(" ", width-titleX-titleWidth), blank)
	top := 3 + extra/2
	left := (width - panelWidth) / 2
	if g.native != nil {
		g.native.width, g.native.height = width, height
		for i := range g.native.buttonCount {
			g.native.buttons[i].x += left + 3
			g.native.buttons[i].y += top + bodyStart
		}
	}
	rim, inset := grotLine(g.panel, 1, ""), grotLine(g.panel, 2, "")
	prefix := "\n" + strings.Repeat(" ", left) + rim + inset
	suffix := inset + rim + strings.Repeat(" ", width-panelWidth-left)
	for _, row := range rows {
		parts = append(parts, prefix, row, suffix)
	}
	for range height - top - len(rows) - len(footer) {
		parts = append(parts, blank)
	}
	for _, keys := range footer {
		parts = append(parts, "\n", grotLine(g.bar, width, "  "+keys))
	}
	view := tea.NewView(strings.Join(parts, ""))
	view.AltScreen = true
	view.WindowTitle = "Oretrace / " + title
	return view
}
