package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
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
	maxSubscriptionInput = 8192
)

func (form *subscriptionInput) focusedValue() (*string, int) {
	switch form.field {
	case subscriptionNameField:
		return &form.name, 80
	case subscriptionHWIDField:
		return &form.hwid, 64
	default:
		return &form.address, maxSubscriptionInput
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

func (m *tuiModel) openImport(manual bool) {
	if !m.libraryBusy {
		m.serverDetails = false
		m.subscription = &subscriptionInput{manual: manual}
		m.libraryNote = ""
	}
}

func (m *tuiModel) handleLibraryPaste(text string) {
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

func (m *tuiModel) editSubscriptionPaste(text string) {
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
		address := strings.TrimSpace(form.address)
		if address == "" {
			m.libraryNote = "Paste a link first"
			return nil
		}
		ctx, cfg, directory := m.ctx, m.config, m.directory
		if form.manual {
			return m.libraryTask("Adding VLESS profile…", func() libraryResult {
				p, err := importManualVLESS(ctx, directory, address)
				if err != nil {
					return libraryResult{err: err}
				}
				id := shortHash(manualVLESSKey)
				result := readLibraryResult(directory, importResult{group: manualVLESSGroup, imported: 1, collectionID: id})
				result.focusProfile = shortHash(id + "\x00" + p.ID)
				result.note = manualVLESSGroup + " · " + p.Name
				return result
			})
		}
		group := cleanLabel(form.name)
		hwid := strings.TrimSpace(form.hwid)
		if hwid != "" && !deviceID.MatchString(hwid) {
			m.libraryNote = "Enter a valid Remnawave device ID or leave it empty"
			return nil
		}
		return m.libraryTask("Importing subscription…", func() libraryResult {
			result, err := importSubscription(ctx, cfg, directory, address, group, hwid, group != "", true)
			if err != nil {
				return libraryResult{err: err}
			}
			return readLibraryResult(directory, result)
		})
	default:
		m.editSubscriptionPaste(key.Key().Text)
		return nil
	}
	m.subscription = &form
	return nil
}

func importManualVLESS(ctx context.Context, directory, address string) (profile, error) {
	address = strings.TrimSpace(address)
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "vless" || u.User == nil || u.User.Username() == "" || u.Hostname() == "" ||
		strings.ContainsAny(address, "\r\n\t ") || utf8.RuneCountInString(address) > maxSubscriptionInput {
		return profile{}, errors.New("Paste a single valid vless:// link")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return profile{}, errors.New("VLESS link must have a port between 1 and 65535")
	}
	profiles, _, err := parseProfiles([]byte(address), manualVLESSGroup)
	if err != nil || len(profiles) != 1 || profiles[0].Protocol != "vless" || profiles[0].Endpoint == "" {
		return profile{}, errors.New("Could not read the VLESS profile. Check the link and port")
	}
	return profiles[0], saveManualVLESS(ctx, directory, profiles[0])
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
		result, err := refreshSubscription(ctx, directory, p.CollectionID)
		if err != nil {
			return libraryResult{err: err}
		}
		return readLibraryResult(directory, importResult{
			group: result.group, imported: result.profiles, skipped: result.skipped, unchanged: result.unchanged,
		})
	})
}

func readLibraryResult(directory string, result importResult) libraryResult {
	profiles, err := loadProfiles(directory)
	if err != nil {
		return libraryResult{err: fmt.Errorf("Saved %s but could not reload profiles: %w", result.group, err)}
	}
	note := fmt.Sprintf("%s · %d saved", result.group, result.imported)
	if result.unchanged {
		note = fmt.Sprintf("%s unchanged · %d saved", result.group, result.imported)
	} else if result.skipped > 0 {
		note += fmt.Sprintf(" · %d unsupported entries skipped", result.skipped)
	}
	return libraryResult{profiles: profiles, focusCollection: result.collectionID, note: note}
}

func (m *tuiModel) libraryTask(note string, run func() libraryResult) tea.Cmd {
	m.libraryBusy, m.libraryNote = true, note
	workers, ctx := m.workers, m.ctx
	results := make(chan libraryResult, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		results <- run()
	}()
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case result := <-results:
			return result
		}
	}
}

func (m *tuiModel) finishLibraryChange(result libraryResult) {
	m.libraryBusy = false
	if result.err != nil {
		if !errors.Is(result.err, context.Canceled) {
			m.libraryNote = cleanLabel(result.err.Error())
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
	if match := refreshedFocus(m.profiles, selected); match >= 0 {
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

// A profile can retain focus after a rename or a change to its configuration.
// Require a unique match in the library before considering the visible rows.
func refreshedFocus(profiles []profile, selected profile) int {
	if selected.ID == "" {
		return -1
	}
	if index := slices.IndexFunc(profiles, func(p profile) bool { return p.ID == selected.ID }); index >= 0 {
		return index
	}
	previous, _ := outboundFingerprint(selected)
	sameConfig, sameEndpoint := -1, -1
	configMatches, endpointMatches := 0, 0
	for i, p := range profiles {
		if p.CollectionID != selected.CollectionID || p.Protocol != selected.Protocol || p.Endpoint != selected.Endpoint {
			continue
		}
		if fingerprint, err := outboundFingerprint(p); err == nil && fingerprint == previous {
			configMatches++
			sameConfig = i
		}
		if p.Name == selected.Name && p.Endpoint != "" && p.Transport == selected.Transport && p.Security == selected.Security {
			endpointMatches++
			sameEndpoint = i
		}
	}
	if configMatches == 1 {
		return sameConfig
	}
	if endpointMatches == 1 {
		return sameEndpoint
	}
	return -1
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
			provider, scheme = cleanLabel(link.Hostname()), strings.ToUpper(link.Scheme)
			if !form.manual {
				if _, err := subscriptionURL(form.address); err == nil {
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
