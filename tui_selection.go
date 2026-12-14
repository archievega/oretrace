package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type tuiLibrary struct {
	profiles        []profile
	visibleProfiles []profile
	profileSearch   []string
	cursor          int

	home               bool
	search             bool
	filter             string
	collection         string
	collections        []serverCollection
	collectionsFocused bool
	collectionFocus    map[string]string
	serverDetails      bool
	detailOffset       int

	httpChecks map[string]profileHTTPCheck
	sortByHTTP bool
	httpBatch  *httpCheckBatch
	httpNote   string

	subscription *subscriptionInput
	libraryBusy  bool
	libraryNote  string
}

func (m tuiLibrary) filtered() []profile {
	if m.filter == "" && m.collection == "" && !m.sortByHTTP {
		return m.profiles
	}
	return m.visibleProfiles
}

func (m *tuiLibrary) rebuildProfileFilter() {
	m.visibleProfiles = m.visibleProfiles[:0]
	if m.filter == "" && m.collection == "" && !m.sortByHTTP {
		return
	}
	terms := strings.Fields(strings.ToLower(m.filter))
	if len(terms) > 0 && m.profileSearch == nil {
		m.profileSearch = make([]string, len(m.profiles))
		for i, p := range m.profiles {
			m.profileSearch[i] = strings.ToLower(profileDisplayName(p) + " " + p.Group + " " + p.Endpoint +
				" " + p.Protocol + " " + p.Transport + " " + p.Security + " #" + p.ID)
		}
	}
	for i, p := range m.profiles {
		if m.collection != "" && p.CollectionID != m.collection {
			continue
		}
		if len(terms) > 0 {
			haystack := m.profileSearch[i]
			if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(haystack, term) }) {
				continue
			}
		}
		m.visibleProfiles = append(m.visibleProfiles, p)
	}
	if m.sortByHTTP {
		m.sortHTTPProfiles()
	}
}

func (m *tuiLibrary) setProfileFilter(query string) {
	if m.filter == query {
		return
	}
	m.filter = query
	m.rebuildProfileFilter()
	m.cursor = 0
}

func (m *tuiLibrary) clearProfileFilter() {
	if m.filter != "" {
		m.rebuildKeepingSelection("", m.sortByHTTP)
	}
}

func (m *tuiLibrary) rebuildKeepingSelection(filter string, sortByHTTP bool) {
	var selected string
	if visible := m.filtered(); len(visible) > 0 {
		selected = visible[m.cursor].ID
	}
	m.filter, m.sortByHTTP = filter, sortByHTTP
	m.rebuildProfileFilter()
	m.cursor = max(0, slices.IndexFunc(m.filtered(), func(p profile) bool { return p.ID == selected }))
}

type serverCollection struct {
	id, name, suffix string
	count            int
}

func (m *tuiLibrary) rebuildCollections() {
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

func (m tuiLibrary) collectionIndex() int {
	return max(0, slices.IndexFunc(m.collections, func(group serverCollection) bool { return group.id == m.collection }))
}

func (m *tuiLibrary) rememberCollectionFocus() {
	visible := m.filtered()
	if m.filter != "" || m.cursor >= len(visible) {
		return
	}
	if m.collectionFocus == nil {
		m.collectionFocus = make(map[string]string)
	}
	m.collectionFocus[m.collection] = visible[m.cursor].ID
}

func (m *tuiLibrary) selectCollection(id string) {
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

func (m *tuiLibrary) cycleCollection(backward bool) {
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

func (m *tuiLibrary) toggleHTTPSort() {
	if batch := m.httpBatch; batch != nil {
		batch.sortByHTTP = !batch.sortByHTTP
		return
	}
	m.applyHTTPSort(!m.sortByHTTP)
}

func (m *tuiLibrary) applyHTTPSort(enabled bool) {
	if !enabled && !m.sortByHTTP {
		return
	}
	m.rebuildKeepingSelection(m.filter, enabled)
}

func (m *tuiLibrary) sortHTTPProfiles() {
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

func (m *tuiLibrary) handleNavigation(key string, rows int) {
	switch key {
	case "b":
		m.home = false
	case "/":
		m.home = false
		m.search = true
		m.collectionsFocused = false
	case "tab", "shift+tab":
		if m.home {
			m.home = false
		} else {
			m.cycleCollection(key == "shift+tab")
		}
	case "c":
		m.home = false
		m.collectionsFocused = !m.collectionsFocused
	case "left":
		m.home = false
		m.collectionsFocused = true
	case "right":
		m.collectionsFocused = false
	case "n":
		m.openImport(false)
	case "v":
		m.openImport(true)
	case "s":
		m.toggleHTTPSort()
	case "i":
		if len(m.filtered()) > 0 {
			m.serverDetails, m.detailOffset = true, 0
		}
	case "esc":
		switch {
		case m.collectionsFocused:
			m.collectionsFocused = false
		case m.filter != "":
			m.clearProfileFilter()
		default:
			m.home = true
		}
	case "up", "k", "down", "j", "home", "end", "pgup", "pgdown":
		m.moveSelection(key, rows)
	}
}

func (m *tuiLibrary) moveSelection(key string, rows int) {
	if m.collectionsFocused && !m.search {
		if len(m.collections) == 0 {
			return
		}
		current := m.collectionIndex()
		if next := nextRow(key, current, len(m.collections)-1, rows); next != current {
			m.selectCollection(m.collections[next].id)
		}
		return
	}
	m.cursor = nextRow(key, m.cursor, max(0, len(m.filtered())-1), rows)
}

func nextRow(key string, current, last, rows int) int {
	switch key {
	case "home":
		return 0
	case "end":
		return last
	case "up", "k":
		return max(0, current-1)
	case "down", "j":
		return min(last, current+1)
	case "pgup":
		return max(0, current-rows)
	case "pgdown":
		return min(last, current+rows)
	}
	return current
}

func (m *tuiLibrary) handleSearchKey(key, text string) {
	switch key {
	case "esc":
		m.search = false
		m.clearProfileFilter()
	case "enter":
		m.search = false
	case "up", "down":
		m.moveSelection(key, 0)
	case "backspace":
		_, size := utf8.DecodeLastRuneInString(m.filter)
		m.setProfileFilter(m.filter[:len(m.filter)-size])
	default:
		m.setProfileFilter(appendInput(m.filter, text, 160))
	}
}
