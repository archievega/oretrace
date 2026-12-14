package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type serverCollection struct {
	id, name, suffix string
	count            int
}

func (m *tuiModel) rebuildCollections() {
	m.profileSearch, m.visibleProfiles = nil, nil
	m.collections = serverCollections(m.profiles)
}

func serverCollections(profiles []profile) []serverCollection {
	groups := []serverCollection{{name: "All servers", count: len(profiles)}}
	positions := make(map[string]int)
	names := make(map[string]int)
	for _, p := range profiles {
		if i, ok := positions[p.CollectionID]; ok {
			groups[i].count++
			continue
		}
		positions[p.CollectionID] = len(groups)
		name := p.Group
		if name == "" {
			name = "Imported"
		}
		names[name]++
		groups = append(groups, serverCollection{id: p.CollectionID, name: name, count: 1})
	}
	slices.SortFunc(groups[1:], func(a, b serverCollection) int {
		if order := cmp.Compare(a.name, b.name); order != 0 {
			return order
		}
		return cmp.Compare(a.id, b.id)
	})
	ordinal := 0
	for i := 1; i < len(groups); i++ {
		group := &groups[i]
		if i == 1 || group.name != groups[i-1].name {
			ordinal = 0
		}
		ordinal++
		if names[group.name] > 1 {
			group.suffix = fmt.Sprintf(" · %d", ordinal)
		}
	}
	return groups
}

func (m tuiModel) collectionIndex() int {
	return max(0, slices.IndexFunc(m.collections, func(group serverCollection) bool { return group.id == m.collection }))
}

func (m *tuiModel) rememberCollectionFocus() {
	visible := m.filtered()
	if m.filter != "" || m.cursor >= len(visible) {
		return
	}
	if m.collectionFocus == nil {
		m.collectionFocus = make(map[string]string)
	}
	m.collectionFocus[m.collection] = visible[m.cursor].ID
}

func (m *tuiModel) selectCollection(id string) {
	if id != m.collection {
		m.rememberCollectionFocus()
	}
	m.collection, m.cursor = id, 0
	m.rebuildProfileFilter()
	if m.filter == "" {
		if previous := m.collectionFocus[id]; previous != "" {
			m.cursor = max(0, slices.IndexFunc(m.filtered(), func(p profile) bool { return p.ID == previous }))
		}
	}
}

func (m *tuiModel) cycleCollection(backward bool) {
	if len(m.collections) < 2 {
		return
	}
	step := 1
	if backward {
		step = -1
	}
	count := len(m.collections)
	next := (m.collectionIndex() + step + count) % count
	m.selectCollection(m.collections[next].id)
}

func (m *tuiModel) moveCollection(key string) {
	if len(m.collections) == 0 {
		return
	}
	current := m.collectionIndex()
	last := len(m.collections) - 1
	next := current
	switch key {
	case "home":
		next = 0
	case "end":
		next = last
	case "up", "k":
		next = max(0, current-1)
	case "down", "j":
		next = min(last, current+1)
	case "pgup":
		rows, _ := m.serverRows(len(m.sessionNotes()))
		next = max(0, current-rows)
	case "pgdown":
		rows, _ := m.serverRows(len(m.sessionNotes()))
		next = min(last, current+rows)
	}
	if next != current {
		m.selectCollection(m.collections[next].id)
	}
}

func (m *tuiModel) toggleHTTPSort() {
	if batch := m.httpBatch; batch != nil {
		batch.sortByHTTP = !batch.sortByHTTP
		return
	}
	m.applyHTTPSort(!m.sortByHTTP)
}

func (m *tuiModel) applyHTTPSort(enabled bool) {
	if !enabled && !m.sortByHTTP {
		return
	}
	m.rebuildKeepingSelection(m.filter, enabled)
}

func (m *tuiModel) sortHTTPProfiles() {
	check := func(id string) profileHTTPCheck {
		if batch := m.httpBatch; batch != nil {
			// A filter or collection change can rebuild the list mid-check.
			if previous, ok := batch.previous[id]; ok {
				return previous
			}
		}
		return m.httpChecks[id]
	}
	slices.SortStableFunc(m.visibleProfiles, func(a, b profile) int {
		first, second := check(a.ID), check(b.ID)
		if order := cmp.Compare(httpSortRank(first), httpSortRank(second)); order != 0 {
			return order
		}
		if first.ok {
			return cmp.Compare(first.milliseconds, second.milliseconds)
		}
		return 0
	})
}

func httpSortRank(check profileHTTPCheck) int {
	if check.ok {
		return 0
	}
	if check.label == "" || check.label == httpCheckPending {
		return 1
	}
	return 2
}

func (m tuiModel) serverRows(notes int) (rows int, raised bool) {
	raised = m.width >= 72 && m.height >= max(23, notes+19)
	rows = m.height - notes - 16
	if raised {
		rows -= 2
	}
	return max(1, rows), raised
}

func (m tuiModel) viewServers(header string, notes []string, width int, theme grotTheme) tea.View {
	groups := m.collections
	if len(groups) == 0 {
		groups = []serverCollection{{name: "All servers", count: len(m.profiles)}}
	}
	index := m.collectionIndex()
	filtered := m.filtered()
	panelWidth := min(98, width-2)
	contentWidth := panelWidth - 6
	wide := contentWidth >= 64
	filterLine := "[/] Find a server"
	if m.filter != "" || m.search {
		filterLine = "[/] " + m.filter
		if m.search {
			filterLine += "▏"
		}
	}
	group := groups[index]
	count := fmt.Sprintf("%d servers", len(filtered))
	if len(filtered) != group.count {
		count = fmt.Sprintf("%d / %d servers", len(filtered), group.count)
	}
	title := group.name + group.suffix + "  ·  " + count
	action := "[Enter] Connect"
	keys := "H Portal   Tab/C Collections   ↑↓ Move   P HTTP ping   S Sort   I Details   R Refresh   D Stop   Q Quit"
	if m.tray != nil {
		keys = "Q Hide   D Stop   H Portal   Tab Collections   P HTTP ping   S Sort   I Details   R Refresh"
	}
	switch {
	case m.search:
		action, keys = "[Enter] Apply filter", "Type to filter   Enter Done   Esc Clear"
	case m.collectionsFocused:
		action, keys = "[Enter] Open collection", "H Portal   ↑↓ Choose collection   Esc Back to servers   P HTTP ping   S Sort"
	case m.current != nil && m.hasSession():
		action = "[Enter] Switch server"
	}
	if !wide && !m.search && !m.collectionsFocused {
		keys = "H Portal  Tab Group  P HTTP ping  S Sort  I Info"
	}
	if !wide && m.collectionsFocused {
		keys = "H Portal  ↑↓ Choose  Esc Back  P HTTP ping"
	}
	rows, raised := m.serverRows(len(notes))
	body := []string{grotLine(theme.field, contentWidth, "  "+filterLine)}
	switch {
	case wide:
		leftWidth := min(26, contentWidth/3)
		rightWidth := contentWidth - leftWidth - 2
		left := m.drawCollectionWell(groups, index, leftWidth, rows, theme)
		right := m.drawServerWell(filtered, title, rightWidth, rows, theme)
		for y, line := range right {
			body = append(body, left[y]+grotLine(theme.panel, 2, "")+line)
		}
	case m.collectionsFocused:
		body = append(body, m.drawCollectionWell(groups, index, contentWidth, rows, theme)...)
	default:
		body = append(body, m.drawServerWell(filtered, title, contentWidth, rows, theme)...)
	}
	if !m.collectionsFocused && len(filtered) > 0 {
		p := filtered[min(m.cursor, len(filtered)-1)]
		stack := strings.ToUpper(strings.Join([]string{p.Protocol, p.Transport, p.Security}, " / "))
		position := fmt.Sprintf("%d / %d", m.cursor+1, len(filtered))
		endpoint := p.Endpoint
		if p.Pool != nil {
			endpoint = fmt.Sprintf("Auto · %d routes", len(p.Pool.Members))
		}
		info := position + "  ·  " + stack + "  ·  " + endpoint
		if !wide {
			info = endpoint + "  ·  " + position
		}
		body = append(body, grotLine(theme.panelDim, contentWidth, "  "+info))
	}
	buttons := []string{action, "[N] Add subscription", "[V] Add VLESS"}
	if !wide {
		buttons = []string{"Enter Use", "N URL", "V VLESS"}
	}
	if m.search {
		buttons = []string{action, "[Esc] Clear"}
		if !wide {
			buttons = []string{"Enter Done", "Esc Clear"}
		}
	}
	body = append(body, theme.buttons(buttons, contentWidth, raised, len(body))...)
	return theme.screen("Select server", header, notes, body, []string{keys}, width, m.height, panelWidth)
}

func (m tuiModel) drawCollectionWell(groups []serverCollection, selectedIndex, width, rows int, theme grotTheme) []string {
	inside := width - 2
	heading := "  Collections"
	if m.collectionsFocused {
		heading = "› Collections"
	}
	lines := []string{grotLine(theme.slot.Bold(true), inside, heading)}
	offset := selectedIndex / rows * rows
	for i := offset; i < offset+rows; i++ {
		if i >= len(groups) {
			lines = append(lines, grotLine(theme.slot, inside, ""))
			continue
		}
		group := groups[i]
		count := fmt.Sprint(group.count)
		name := ansi.Truncate(group.name, max(0, inside-4-len(count)-len(group.suffix)), "…") + group.suffix
		marker, style := "  ", theme.slot
		if i == selectedIndex {
			marker, style = "› ", theme.focus
		}
		line := marker + name + strings.Repeat(" ", max(1, inside-3-len(count)-ansi.StringWidth(name))) + count
		lines = append(lines, grotLine(style, inside, line))
	}
	page := ""
	if len(groups) > rows {
		page = fmt.Sprintf("  %d / %d collections", selectedIndex+1, len(groups))
	}
	lines = append(lines, grotLine(theme.slot, inside, page))
	return theme.frame(lines, width, theme.slot, m.collectionsFocused)
}

func (m tuiModel) drawServerWell(profiles []profile, title string, width, rows int, theme grotTheme) []string {
	inside := width - 2
	prefix := "› "
	if m.collectionsFocused {
		prefix = "  "
	}
	cursor := min(m.cursor, max(0, len(profiles)-1))
	offset := cursor / rows * rows
	httpWidth := 0
	for _, p := range profiles[offset:min(len(profiles), offset+rows)] {
		if m.httpChecks[p.ID].label != "" {
			httpWidth = 11
			break
		}
	}
	httpHeading := "  HTTP ping"
	if m.sortByHTTP {
		httpHeading = " HTTP ping ↑"
		httpWidth = 12
	}
	nameWidth := inside - httpWidth
	heading := grotLine(theme.wellDim.Bold(true), nameWidth, prefix+title)
	if httpWidth > 0 {
		heading += grotLine(theme.wellDim.Bold(true), httpWidth, httpHeading)
	}
	lines := []string{heading}
	for i := offset; i < offset+rows; i++ {
		if i >= len(profiles) {
			message := ""
			if i == 0 {
				message = "  No matching servers"
				if len(m.profiles) == 0 {
					message = "  Add a subscription or a VLESS link."
				}
			}
			lines = append(lines, grotLine(theme.wellDim, inside, message))
			continue
		}
		p := profiles[i]
		style, metricStyle, marker := theme.well, theme.wellDim, "  "
		if i == cursor {
			marker = "› "
			if !m.collectionsFocused {
				style, metricStyle = theme.focus, theme.focus
			}
		}
		label := profileDisplayName(p)
		if m.current != nil && m.hasSession() && m.current.ID == p.ID {
			state := "● IN USE  "
			if m.state.State == online {
				state = "● LIVE  "
				if i != cursor || m.collectionsFocused {
					style = theme.live
				}
			}
			label = state + label
		}
		line := grotLine(style, nameWidth, marker+label)
		if httpWidth > 0 {
			check := m.httpChecks[p.ID]
			line += grotLine(theme.httpPingStyle(metricStyle, check), httpWidth, "  "+check.label)
		}
		lines = append(lines, line)
	}
	lines = append(lines, grotLine(theme.well, inside, ""))
	return theme.frame(lines, width, theme.well, false)
}

func profileDisplayName(p profile) string {
	if name := strings.Join(strings.Fields(p.Name), " "); ansi.StringWidth(name) > 0 {
		return name
	}
	if p.Endpoint != "" {
		return p.Endpoint
	}
	return "Unnamed server"
}

func (m tuiModel) serverDetailsLines(width int) []string {
	profiles := m.filtered()
	if len(profiles) == 0 {
		return nil
	}
	p := profiles[m.cursor]
	values := []string{
		"Name      " + profileDisplayName(p),
		"",
		"Endpoint  " + p.Endpoint,
		"Stack     " + strings.ToUpper(strings.Join([]string{p.Protocol, p.Transport, p.Security}, " / ")),
		"Group     " + p.Group,
		"ID        " + p.ID,
	}
	if p.Pool != nil {
		if p.Pool.Skipped > 0 {
			values = append(values, fmt.Sprintf("Skipped   %d unsupported routes", p.Pool.Skipped))
		}
		values[2] = "First     " + p.Endpoint
		values = append(values, fmt.Sprintf("Auto      %d routes · HTTP ping uses fallback", len(p.Pool.Members)))
	}
	if p.CollectionID != "" {
		values = append(values, "Group ID  "+p.CollectionID)
	}
	if check := m.httpChecks[p.ID]; check.label != "" {
		detail := check.detail
		if detail == "" {
			detail = check.label
		}
		values = append(values, "HTTP ping  "+detail)
	}
	return strings.Split(ansi.Wrap(strings.Join(values, "\n"), width, ""), "\n")
}

func (m *tuiModel) moveServerDetails(key string) {
	switch key {
	case "esc", "enter", "i":
		m.serverDetails = false
	case "up", "k":
		m.detailOffset = max(0, m.detailOffset-1)
	case "down", "j", "pgdown", "pgup", "home", "end":
		panelWidth := min(98, m.width-2)
		rows := max(1, m.height-len(m.sessionNotes())-12)
		end := max(0, len(m.serverDetailsLines(max(1, panelWidth-10)))-rows)
		switch key {
		case "home":
			m.detailOffset = 0
		case "end":
			m.detailOffset = end
		case "pgup":
			m.detailOffset = max(0, m.detailOffset-rows)
		case "pgdown":
			m.detailOffset = min(end, m.detailOffset+rows)
		default:
			m.detailOffset = min(end, m.detailOffset+1)
		}
	}
}

func (m tuiModel) viewServerDetails(header string, notes []string, width int, theme grotTheme) tea.View {
	panelWidth := min(98, width-2)
	contentWidth := panelWidth - 6
	lines := m.serverDetailsLines(panelWidth - 10)
	rows := max(1, m.height-len(notes)-12)
	offset := min(m.detailOffset, max(0, len(lines)-rows))
	end := min(len(lines), offset+rows)
	box := make([]string, 0, end-offset)
	for _, line := range lines[offset:end] {
		box = append(box, grotLine(theme.well, contentWidth-2, " "+line))
	}
	body := theme.frame(box, contentWidth, theme.well, false)
	if len(lines) > rows {
		body = append(body, grotLine(theme.panelDim, contentWidth, fmt.Sprintf("  Lines %d–%d / %d", offset+1, end, len(lines))))
	}
	return theme.screen("Server details", header, notes, body,
		[]string{"↑↓ Scroll   Esc Back"}, width, m.height, panelWidth)
}
