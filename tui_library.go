package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"oretrace/internal/library"
)

type subscriptionInput struct {
	address string
	name    string
	hwid    string
	field   int
	manual  bool
}

const (
	subscriptionAddressField = iota
	subscriptionNameField
	subscriptionHWIDField
	subscriptionFieldCount
)

func (form *subscriptionInput) focusedValue() (*string, int) {
	switch form.field {
	case subscriptionNameField:
		return &form.name, 80
	case subscriptionHWIDField:
		return &form.hwid, 64
	default:
		return &form.address, library.MaxLinkLength
	}
}

type libraryResult struct {
	profiles        []profile
	focusCollection string
	focusProfile    string
	note            string
	err             error
}

func appendInput(value, text string, limit int) string {
	left := limit - utf8.RuneCountInString(value)
	var extra strings.Builder
	for _, r := range text {
		if left <= 0 {
			break
		}
		if unicode.IsPrint(r) {
			extra.WriteRune(r)
			left--
		}
	}
	return value + extra.String()
}

func (m *tuiLibrary) openImport(manual bool) {
	if !m.libraryBusy {
		m.serverDetails = false
		m.subscription = &subscriptionInput{manual: manual}
		m.libraryNote = ""
	}
}

func (m *tuiLibrary) handleLibraryPaste(text string) {
	link := strings.TrimSpace(text)
	manual := strings.HasPrefix(link, "vless://")
	if manual || strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://") {
		if m.libraryBusy {
			return
		}
		if m.subscription == nil || m.subscription.manual != manual {
			m.openImport(manual)
		} else {
			form := *m.subscription
			form.field, form.address = subscriptionAddressField, ""
			m.subscription = &form
		}
		m.editSubscriptionPaste(link)
	} else if m.subscription != nil {
		m.editSubscriptionPaste(text)
	} else if m.search {
		m.setProfileFilter(appendInput(m.filter, text, 160))
	}
}

func (m *tuiLibrary) editSubscriptionPaste(text string) {
	if m.libraryBusy {
		return
	}
	form := *m.subscription
	field, limit := form.focusedValue()
	if form.field == subscriptionAddressField {
		text = strings.TrimSpace(text)
		if strings.ContainsAny(text, "\r\n") || utf8.RuneCountInString(*field)+utf8.RuneCountInString(text) > limit {
			m.libraryNote = "Paste one complete link at a time"
			return
		}
	} else if form.field == subscriptionHWIDField {
		text = strings.TrimSpace(text)
	}
	*field = appendInput(*field, text, limit)
	m.subscription = &form
	m.libraryNote = ""
}

func (m *tuiModel) handleSubscriptionKey(key tea.KeyPressMsg) tea.Cmd {
	if m.libraryBusy {
		return nil
	}
	if key.String() == "esc" {
		m.subscription = nil
		return nil
	}
	form := *m.subscription
	switch key.String() {
	case "tab":
		if !form.manual {
			form.field = (form.field + 1) % subscriptionFieldCount
		}
	case "shift+tab":
		if !form.manual {
			form.field = (form.field + subscriptionFieldCount - 1) % subscriptionFieldCount
		}
	case "ctrl+u", "backspace":
		field, _ := form.focusedValue()
		if key.String() == "ctrl+u" {
			*field = ""
		} else {
			_, size := utf8.DecodeLastRuneInString(*field)
			*field = (*field)[:len(*field)-size]
		}
	case "enter":
		return m.submitImport(form)
	default:
		m.editSubscriptionPaste(key.Key().Text)
		return nil
	}
	m.subscription = &form
	return nil
}

func (m *tuiModel) submitImport(form subscriptionInput) tea.Cmd {
	address := strings.TrimSpace(form.address)
	if address == "" {
		m.libraryNote = "Paste a link first"
		return nil
	}
	ctx, cfg, directory := m.ctx, m.config, m.directory
	if form.manual {
		return m.libraryTask("Adding VLESS profile…", func() libraryResult {
			p, err := library.ImportManualVLESS(ctx, directory, address)
			if err != nil {
				return libraryResult{err: err}
			}
			result := readLibraryResult(directory, library.ImportResult{Group: p.Group, Profiles: 1, CollectionID: p.CollectionID})
			result.focusProfile = p.ID
			result.note = p.Group + " · " + p.Name
			return result
		})
	}
	group := library.CleanLabel(form.name)
	hwid := strings.TrimSpace(form.hwid)
	if hwid != "" && !library.ValidDeviceID(hwid) {
		m.libraryNote = "Enter a valid Remnawave device ID or leave it empty"
		return nil
	}
	return m.libraryTask("Importing subscription…", func() libraryResult {
		result, err := library.ImportSubscription(ctx, directory, address, library.ImportOptions{
			Group: group, HWID: hwid, UserAgent: cfg.UserAgent, Named: group != "", AddOnly: true,
		})
		if err != nil {
			return libraryResult{err: err}
		}
		return readLibraryResult(directory, result)
	})
}

func (m *tuiModel) refreshSelectedCollection() tea.Cmd {
	if m.libraryBusy {
		return nil
	}
	candidates := m.filtered()
	if len(candidates) == 0 && m.collection != "" {
		for _, p := range m.profiles {
			if p.CollectionID == m.collection {
				candidates = []profile{p}
				m.cursor = 0
				break
			}
		}
	}
	if len(candidates) == 0 {
		m.libraryNote = "Select a subscription profile to refresh"
		return nil
	}
	p := candidates[m.cursor]
	if !p.Refreshable {
		m.libraryNote = "Choose a profile from a URL subscription to refresh"
		return nil
	}
	ctx, directory := m.ctx, m.directory
	return m.libraryTask("Refreshing "+p.Group+"…", func() libraryResult {
		result, err := library.RefreshSubscription(ctx, directory, p.CollectionID)
		if err != nil {
			return libraryResult{err: err}
		}
		return readLibraryResult(directory, result)
	})
}

func readLibraryResult(directory string, result library.ImportResult) libraryResult {
	profiles, err := library.LoadProfiles(directory)
	if err != nil {
		return libraryResult{err: fmt.Errorf("Saved %s but could not reload profiles: %w", result.Group, err)}
	}
	note := fmt.Sprintf("%s · %d saved", result.Group, result.Profiles)
	if result.Unchanged {
		note = fmt.Sprintf("%s unchanged · %d saved", result.Group, result.Profiles)
	} else if result.Skipped > 0 {
		note += fmt.Sprintf(" · %d unsupported entries skipped", result.Skipped)
	}
	return libraryResult{profiles: profiles, focusCollection: result.CollectionID, note: note}
}

func (m *tuiModel) libraryTask(note string, run func() libraryResult) tea.Cmd {
	m.libraryBusy, m.libraryNote = true, note
	ctx := m.ctx
	results := make(chan libraryResult, 1)
	m.workers.Go(func() { results <- run() })
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case result := <-results:
			return result
		}
	}
}

func (m *tuiLibrary) finishLibraryChange(result libraryResult) {
	m.libraryBusy = false
	if result.err != nil {
		if !errors.Is(result.err, context.Canceled) {
			m.libraryNote = library.CleanLabel(result.err.Error())
		}
		return
	}
	m.subscription, m.libraryNote = nil, result.note
	var selected profile
	if filtered := m.filtered(); len(filtered) > 0 {
		selected = filtered[m.cursor]
	}
	if result.focusCollection != "" {
		m.rememberCollectionFocus()
	}
	m.profiles = result.profiles
	m.rebuildCollections()
	if result.focusCollection != "" {
		m.home, m.serverDetails = true, false
		m.collectionsFocused = false
		m.search = false
		m.filter = ""
		m.collection, m.cursor = result.focusCollection, 0
		m.rebuildProfileFilter()
		if result.focusProfile != "" {
			if i := slices.IndexFunc(m.filtered(), func(p profile) bool { return p.ID == result.focusProfile }); i >= 0 {
				m.cursor = i
			}
		}
		return
	}
	if m.collection != "" && !slices.ContainsFunc(m.profiles, func(p profile) bool { return p.CollectionID == m.collection }) {
		m.collection = ""
	}
	m.rebuildProfileFilter()
	filtered := m.filtered()
	index := -1
	if match := library.MatchProfile(m.profiles, selected); match >= 0 {
		id := m.profiles[match].ID
		index = slices.IndexFunc(filtered, func(p profile) bool { return p.ID == id })
	}
	if index >= 0 {
		m.cursor = index
	} else {
		m.serverDetails = false
		m.cursor = min(m.cursor, max(0, len(filtered)-1))
	}
}

func (m tuiModel) viewSubscription(header string, notes []string, width int, theme grotTheme) tea.View {
	form := m.subscription
	panelWidth := min(78, width-4)
	contentWidth := panelWidth - 6
	previewWidth := 0
	if contentWidth >= 64 {
		previewWidth = 23
	}
	formWidth := contentWidth - previewWidth
	title, label, action := "Add subscription", "Subscription URL", "Import subscription"
	address, hint := form.address, "Paste the link from your provider"
	if form.manual {
		title, label, action = "Add VLESS profile", "VLESS link", "Add profile"
		address, hint = "vless://…", "Paste a single VLESS link"
	}
	provider, scheme := "—", "—"
	hintStyle := theme.panelDim
	if form.address != "" {
		if form.manual {
			address = fmt.Sprintf("••••  (%d characters)", utf8.RuneCountInString(form.address))
		}
		link, err := url.Parse(strings.TrimSpace(form.address))
		if err == nil && link.Hostname() != "" && (link.Scheme == "vless" && form.manual || !form.manual && (link.Scheme == "https" || link.Scheme == "http")) {
			provider, scheme = library.CleanLabel(link.Hostname()), strings.ToUpper(link.Scheme)
			if !form.manual {
				if _, err := library.SubscriptionURL(form.address); err == nil {
					hint, hintStyle = "Subscription URL format accepted", theme.accepted
				}
			}
		}
	}
	if !form.manual && form.field == subscriptionAddressField && !m.libraryBusy {
		address += "▏"
	}
	if overflow := ansi.StringWidth(address) - (formWidth - 3); overflow > 0 {
		address = ansi.TruncateLeft(address, overflow+1, "…")
	}
	body := []string{grotLine(theme.panel, formWidth, label)}
	body = append(body, theme.frame([]string{grotLine(theme.field, formWidth-2, " "+address)}, formWidth, theme.field,
		form.field == subscriptionAddressField)...)
	body = append(body, grotLine(hintStyle, formWidth, hint))

	field := func(i int, label, value string) string {
		mark, style := "  ", theme.panelDim
		if form.field == i {
			mark, style = "› ", theme.panel
		}
		return grotLine(style, formWidth, fmt.Sprintf("%s%-12s%s", mark, label, value))
	}
	if form.manual {
		body = append(body, grotLine(theme.panelDim, formWidth, "  Collection   Manual"))
	} else {
		name, hwid := form.name, "Optional device ID"
		if name == "" {
			name = "Provider hostname"
		}
		if form.hwid != "" {
			hwid = "••••"
		}
		body = append(body, field(subscriptionNameField, "Collection", name), field(subscriptionHWIDField, "HWID", hwid))
	}

	keys := "Esc Back   Tab Field   Enter Import   Ctrl+U Clear"
	if form.manual {
		keys = "Esc Back   Enter Add   Ctrl+U Clear"
	}
	if m.libraryBusy {
		keys = "Import in progress · Ctrl+C exits Oretrace"
	} else if m.height >= 25 && formWidth >= 32 {
		buttonWidth := min(32, formWidth-2)
		buttonLeft := (formWidth - buttonWidth) / 2
		for i, button := range []string{action, "Cancel"} {
			body = append(body, grotLine(theme.panel, formWidth, ""))
			theme.placeButton(buttonLeft, len(body)+1, buttonWidth, i == 0)
			for _, row := range theme.menuButton(button, buttonWidth, i == 0) {
				body = append(body, grotLine(theme.panel, buttonLeft, "")+row+
					grotLine(theme.panel, formWidth-buttonWidth-buttonLeft, ""))
			}
		}
	} else {
		body = append(body, grotLine(theme.panel, formWidth, "[Enter] "+action+"   [Esc] Back"))
	}
	if previewWidth > 0 {
		preview := []string{"Link preview", "", "Provider", provider, "", "Protocol", scheme, "", notes[0]}
		for y, row := range body {
			text := ""
			style := theme.panelDim
			if y < len(preview) {
				text = preview[y]
				if y == 0 || y == 3 || y == 6 {
					style = theme.panel
				}
			}
			body[y] = row + theme.panelDim.Render(" │ ") + grotLine(style, previewWidth-3, text)
		}
		notes = notes[1:]
	}
	header = strings.Replace(header, "/ GROT", "/ SUBSCRIPTIONS", 1)
	return theme.screen(title, header, notes, body, []string{keys}, width, m.height, panelWidth)
}
