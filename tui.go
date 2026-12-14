package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"oretrace/internal/library"
)

type tuiModel struct {
	tray                *trayView
	ctx                 context.Context
	workers             *sync.WaitGroup
	config              settings
	directory           string
	profiles            []profile
	visibleProfiles     []profile
	profileSearch       []string
	cursor              int
	width               int
	height              int
	home                bool
	portalFrame         int
	portalPending       bool
	blurred             bool
	search              bool
	filter              string
	collection          string
	collections         []serverCollection
	collectionsFocused  bool
	collectionFocus     map[string]string
	serverDetails       bool
	detailOffset        int
	httpChecks          map[string]profileHTTPCheck
	sortByHTTP          bool
	httpBatch           *httpCheckBatch
	httpNote            string
	subscription        *subscriptionInput
	libraryBusy         bool
	libraryNote         string
	current             *profile
	pending             *profile
	cancel              context.CancelFunc
	state               sessionEvent
	sessionStream       <-chan socksSwitchEvent
	switchRequests      chan profile
	switchNote          string
	tunCanSwitch        bool
	reportShutdownError func(error)
	menuAssets          *grotMenuAssets
	menuPlacement       grotMenuPlacement
	menuDesired         grotMenuPlacement
	menuInFlight        bool
	menuResizeUntil     time.Time
	cellWidth           int
	cellHeight          int
	monochrome          bool
	menuView            *tea.View
}

func runTUI(ctx context.Context, cfg settings, directory string, profiles []profile, in io.Reader, out io.Writer) error {
	return runTUIView(ctx, cfg, directory, profiles, in, out, nil, traySnapshot{})
}

func runTUIView(ctx context.Context, cfg settings, directory string, profiles []profile, in io.Reader, out io.Writer, tray *trayView, initial traySnapshot) error {
	appCtx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer cancel()
	var shutdownErr error
	var shutdownMu sync.Mutex
	reportShutdownError := func(err error) {
		shutdownMu.Lock()
		defer shutdownMu.Unlock()
		shutdownErr = errors.Join(shutdownErr, err)
	}
	m := tuiModel{
		ctx: appCtx, workers: &workers, config: cfg, directory: directory, profiles: profiles, width: 80, height: 24,
		home: true, state: sessionEvent{State: offline}, reportShutdownError: reportShutdownError,
	}
	assets, err := openGrotMenu(cfg.MinecraftJar, cfg.Accent)
	if err != nil {
		return err
	}
	m.menuAssets = assets
	if index, err := library.RecentProfile(directory, profiles); err == nil {
		m.cursor = index
	}
	if tray != nil {
		m.tray = tray
		m.applyTray(initial)
		if i := slices.IndexFunc(profiles, func(p profile) bool { return p.ID == initial.Active.ID }); i >= 0 {
			m.cursor = i
		}
	}
	m.rebuildCollections()
	final, err := tea.NewProgram(m, tea.WithContext(appCtx), tea.WithInput(in), tea.WithOutput(out)).Run()
	if stopped, ok := final.(tuiModel); ok && stopped.menuPlacement.width > 0 {
		_, _ = io.WriteString(out, deleteGrotMenu())
	}
	cancel()
	workers.Wait()
	if shutdownErr != nil {
		return shutdownErr
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (m tuiModel) Init() tea.Cmd {
	var menu tea.Cmd
	if m.menuAssets != nil {
		menu = tea.Raw(ansi.WindowOp(16))
	}
	if m.tray != nil {
		return tea.Batch(menu, m.tray.receive)
	}
	return menu
}

type tuiSessionEvent struct {
	event  socksSwitchEvent
	events <-chan socksSwitchEvent
}

func readSessionEvent(ctx context.Context, events <-chan socksSwitchEvent) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case event, open := <-events:
			if !open {
				event.status = sessionEvent{State: offline}
			}
			return tuiSessionEvent{event, events}
		}
	}
}

func (m *tuiModel) start(p profile) tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	m.cancel = cancel
	m.current = &p
	m.state = sessionEvent{State: starting}
	events := make(chan socksSwitchEvent, 4)
	m.sessionStream = events
	m.switchNote = ""
	m.tunCanSwitch = false
	if !m.config.systemProxy {
		m.switchRequests = make(chan profile, 1)
	}
	cfg, requests := m.config, m.switchRequests
	if cfg.tun {
		cfg.tunSwitch = requests
		cfg.profileDir = m.directory
	}
	appCtx, directory, reportShutdownError := m.ctx, m.directory, m.reportShutdownError
	m.workers.Add(1)
	go func() {
		defer m.workers.Done()
		defer cancel()
		defer close(events)
		active := p
		remembered := false
		emit := func(event socksSwitchEvent) {
			// A canceled session must still deliver its final event while the TUI is open.
			select {
			case events <- event:
			case <-appCtx.Done():
			}
			if event.activated != nil {
				active, remembered = *event.activated, false
			}
			if event.status.State == online && !remembered && ctx.Err() == nil {
				remembered = true
				_ = library.RememberProfile(directory, active)
			}
		}
		if requests != nil && !cfg.tun {
			err := runSOCKSHandoff(ctx, cfg, p, requests, emit, nil)
			if err == nil || ctx.Err() != nil {
				emit(socksSwitchEvent{status: sessionEvent{State: offline}})
			} else {
				emit(socksSwitchEvent{status: sessionEvent{failed, err.Error()}})
			}
			return
		}
		err := runSession(ctx, cfg, p, func(event sessionEvent) {
			if event.State == tunSwitched {
				next, err := library.LoadProfileByID(directory, event.Detail)
				if err == nil {
					active, remembered = next, false
				}
			}
			emit(socksSwitchEvent{status: event})
		})
		var recovery *proxyRestoreError
		if appCtx.Err() != nil && reportShutdownError != nil && errors.As(err, &recovery) {
			reportShutdownError(recovery)
		}
	}()
	return readSessionEvent(m.ctx, events)
}

func (m tuiModel) filtered() []profile {
	if m.filter == "" && m.collection == "" && !m.sortByHTTP {
		return m.profiles
	}
	return m.visibleProfiles
}

func (m *tuiModel) rebuildProfileFilter() {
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

func (m *tuiModel) setProfileFilter(query string) {
	if m.filter == query {
		return
	}
	m.filter = query
	m.rebuildProfileFilter()
	m.cursor = 0
}

func (m *tuiModel) clearProfileFilter() {
	if m.filter != "" {
		m.rebuildKeepingSelection("", m.sortByHTTP)
	}
}

func (m *tuiModel) rebuildKeepingSelection(filter string, sortByHTTP bool) {
	var selected string
	if visible := m.filtered(); len(visible) > 0 {
		selected = visible[m.cursor].ID
	}
	m.filter, m.sortByHTTP = filter, sortByHTTP
	m.rebuildProfileFilter()
	m.cursor = max(0, slices.IndexFunc(m.filtered(), func(p profile) bool { return p.ID == selected }))
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case grotMenuPrepared:
		frame := grotMenuFrame(msg)
		if frame.placement == m.menuDesired {
			// Raw prints the graphics before sending the acknowledgement to Update.
			return m, tea.Raw(frame)
		}
		m.menuInFlight = false
		return m.scheduleGrotMenu(nil)
	case tea.RawMsg:
		if frame, ok := msg.Msg.(grotMenuFrame); ok {
			m.menuPlacement, m.menuInFlight = frame.placement, false
			return m.withGrotMenu(nil)
		}
	}
	m, cmd := m.update(msg)
	cmd = m.schedulePortal(cmd)
	return m.withGrotMenu(cmd)
}

func (m tuiModel) update(msg tea.Msg) (tuiModel, tea.Cmd) {
	switch msg := msg.(type) {
	case traySnapshot:
		m.applyTray(msg)
		return m, m.tray.receive
	case trayClosed:
		return m, tea.Quit
	case tea.BlurMsg:
		m.blurred = true
	case tea.FocusMsg:
		m.blurred = false
	case portalTick:
		m.portalPending = false
		if m.animatePortal() {
			m.portalFrame = (m.portalFrame + 1) % portalFrames
		}
	case tea.WindowSizeMsg:
		resized := m.width != msg.Width || m.height != msg.Height
		m.width, m.height = msg.Width, msg.Height
		if resized && m.menuAssets != nil {
			first := m.menuResizeUntil.IsZero()
			m.menuResizeUntil = time.Now().Add(grotResizeQuietPeriod)
			if first {
				return m, waitForGrotResize(grotResizeQuietPeriod)
			}
		}
	case grotResizeSettled:
		if delay := time.Until(m.menuResizeUntil); delay > 0 {
			return m, waitForGrotResize(delay)
		}
		m.menuResizeUntil = time.Time{}
		return m, tea.Raw(ansi.WindowOp(16))
	case uv.CellSizeEvent:
		m.cellWidth, m.cellHeight = msg.Width, msg.Height
	case tea.ColorProfileMsg:
		m.monochrome = msg.Profile <= colorprofile.Ascii
	case tuiSessionEvent:
		cmd := m.handleSessionEvent(msg)
		return m, cmd
	case libraryResult:
		m.finishLibraryChange(msg)
	case httpCheckEvent:
		cmd := m.handleHTTPCheck(msg)
		return m, cmd
	case tea.PasteMsg:
		m.handleLibraryPaste(msg.Content)
	case tea.KeyPressMsg:
		cmd := m.handleKey(msg)
		return m, cmd
	}
	return m, nil
}

func (m *tuiModel) handleSessionEvent(msg tuiSessionEvent) tea.Cmd {
	if msg.events != m.sessionStream {
		return nil
	}
	event := msg.event
	switch event.status.State {
	case tunSwitchReady:
		m.tunCanSwitch = true
		event.status = sessionEvent{}
	case tunSwitched, tunSwitchFailed:
		if m.pending != nil && m.pending.ID == event.status.Detail {
			event.switchDone = true
			if event.status.State == tunSwitched {
				event.activated = m.pending
			} else {
				event.note = "Switch failed · previous server kept"
			}
		}
		event.status = sessionEvent{}
	}
	if m.state.State != stopping {
		if event.activated != nil {
			m.current = event.activated
		}
		if event.switchDone {
			m.pending, m.switchNote = nil, event.note
		}
	}
	if event.status.terminal() || (m.state.State != stopping && event.status.State != "") {
		m.state = event.status
	}
	if !event.status.terminal() {
		return readSessionEvent(m.ctx, msg.events)
	}
	m.cancel = nil
	m.sessionStream = nil
	if m.switchRequests != nil || event.status.State == failed {
		m.switchRequests, m.pending = nil, nil
	}
	if m.pending != nil {
		next := *m.pending
		m.pending = nil
		if slices.ContainsFunc(m.profiles, func(p profile) bool { return p.ID == next.ID }) {
			return m.start(next)
		}
		m.libraryNote = "The queued profile changed. Select the saved profile again."
	}
	if event.status.State == offline {
		m.current = nil
	}
	return nil
}

func (m *tuiModel) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if key == "ctrl+c" || key == "ctrl+с" {
		return tea.Quit
	}
	if m.subscription != nil {
		return m.handleSubscriptionKey(msg)
	}
	if key == "f1" || key == "f2" || (!m.search && tuiShortcut(key) == "h") {
		m.home = key != "f2"
		m.search, m.serverDetails, m.collectionsFocused = false, false, false
		if m.home {
			m.clearProfileFilter()
		}
		return nil
	}
	if m.serverDetails {
		m.moveServerDetails(tuiShortcut(key))
		return nil
	}
	if m.search {
		switch key {
		case "esc":
			m.search = false
			m.clearProfileFilter()
		case "enter":
			m.search = false
		case "up", "down":
			m.moveCursor(key)
		case "backspace":
			_, size := utf8.DecodeLastRuneInString(m.filter)
			m.setProfileFilter(m.filter[:len(m.filter)-size])
		default:
			m.setProfileFilter(appendInput(m.filter, msg.Key().Text, 160))
		}
		return nil
	}
	key = tuiShortcut(key)
	switch key {
	case "q":
		return tea.Quit
	case "b":
		m.home = false
	case "m", "t":
		if m.tray != nil {
			m.libraryNote = "Menu bar · TUN only"
			return nil
		}
		if runtime.GOOS != "darwin" {
			return nil
		}
		m.home = true
		m.collectionsFocused = false
		if m.cancel != nil {
			m.libraryNote = "Press D to disconnect before changing network mode"
			return nil
		}
		m.config.tun, m.config.systemProxy = key == "t" && !m.config.tun, key == "m" && !m.config.systemProxy
		m.libraryNote = ""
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
	case "p":
		m.home = false
		return m.toggleHTTPCheck()
	case "s":
		m.toggleHTTPSort()
	case "i":
		if len(m.filtered()) > 0 {
			m.serverDetails, m.detailOffset = true, 0
		}
	case "r":
		return m.refreshSelectedCollection()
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
		if m.collectionsFocused {
			m.moveCollection(key)
		} else {
			m.moveCursor(key)
		}
	case "d":
		if m.tray != nil {
			return m.request(trayRequest{Action: "disconnect"})
		}
		if m.cancel != nil {
			m.pending = nil
			m.switchNote = ""
			m.cancel()
			m.state = sessionEvent{State: stopping}
		}
	case "enter":
		return m.connectSelection()
	}
	return nil
}

func (m *tuiModel) connectSelection() tea.Cmd {
	if m.collectionsFocused {
		m.collectionsFocused = false
		return nil
	}
	profiles := m.filtered()
	if len(profiles) == 0 {
		if len(m.profiles) == 0 {
			m.openImport(false)
		}
		return nil
	}
	target := profiles[m.cursor]
	m.home = true
	m.clearProfileFilter()
	if m.tray != nil {
		return m.request(trayRequest{Action: "connect", ID: target.ID})
	}
	if m.cancel == nil {
		return m.start(target)
	}
	if m.switchRequests != nil {
		if m.config.tun && (!m.tunCanSwitch || m.state.State != online) {
			m.switchNote = "Wait for TUN verification"
			if m.state.State == online {
				m.switchNote = "Switch unavailable · check helper upgrade"
			}
			return nil
		}
		if m.state.State != stopping && m.pending == nil && m.current.ID != target.ID {
			m.pending, m.switchNote = &target, ""
			m.switchRequests <- target
		}
		return nil
	}
	if m.current.ID != target.ID || m.state.State == stopping {
		m.pending = &target
		m.cancel()
		m.state = sessionEvent{State: stopping}
	}
	return nil
}

var russianShortcuts = map[string]string{
	"е": "t", "ь": "m", "р": "h", "й": "q", "к": "r", "ш": "i", "з": "p",
	"ы": "s", "в": "d", "о": "j", "л": "k",
	"с": "c", "м": "v", "и": "b", "т": "n", ".": "/",
}

func tuiShortcut(key string) string {
	// Terminals may send a printable letter or an explicit Shift modifier.
	letter := strings.TrimPrefix(key, "shift+")
	if utf8.RuneCountInString(letter) != 1 {
		return key
	}
	key = strings.ToLower(letter)
	if shortcut, ok := russianShortcuts[key]; ok {
		return shortcut
	}
	return key
}

func (m *tuiModel) moveCursor(key string) {
	last := max(0, len(m.filtered())-1)
	switch key {
	case "home":
		m.cursor = 0
	case "end":
		m.cursor = last
	case "up", "k":
		m.cursor = max(0, m.cursor-1)
	case "down", "j":
		m.cursor = min(last, m.cursor+1)
	case "pgup":
		rows, _ := m.serverRows(len(m.sessionNotes()))
		m.cursor = max(0, m.cursor-rows)
	case "pgdown":
		rows, _ := m.serverRows(len(m.sessionNotes()))
		m.cursor = min(last, m.cursor+rows)
	}
}

func (m tuiModel) View() tea.View {
	var view tea.View
	if m.menuView != nil {
		view = *m.menuView
	} else {
		view = m.grotView(nil)
	}
	view.ReportFocus = true
	return view
}

func (m tuiModel) grotView(placement *grotMenuPlacement) tea.View {
	width := m.width
	if width < 38 || m.height < 18 {
		view := tea.NewView("Oretrace · Resize to 38 × 18")
		view.AltScreen = true
		return view
	}
	theme := newGrotTheme(m.config.Accent, !m.monochrome && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb")
	theme.native = placement
	header := "  ▪ ORETRACE / GROT"
	mode := "Local SOCKS5"
	if m.config.tun {
		mode = "TUN"
	} else if m.config.systemProxy {
		mode = "macOS proxy"
	}
	header += "  ·  " + mode
	if m.tray != nil {
		header += " · Tray"
	}
	if width >= 55 && !m.config.tun {
		header += fmt.Sprintf("  127.0.0.1:%d", m.config.SOCKSPort)
	}
	notes := m.sessionNotes()
	if m.subscription != nil {
		return m.viewSubscription(header, notes, width, theme)
	}
	if m.serverDetails && len(m.filtered()) > 0 {
		return m.viewServerDetails(header, notes, width, theme)
	}
	if m.home {
		return m.viewHome(header, notes, theme)
	}
	return m.viewServers(header, notes, width, theme)
}

func (m tuiModel) sessionNotes() []string {
	status := "♡ " + m.config.sessionLabel(m.state.State)
	if m.state.State == online {
		status = "♥ " + m.config.sessionLabel(m.state.State)
	}
	if m.current != nil {
		status += " · " + m.current.Name
	}
	notes := []string{status}
	// The first row is the status. Keep the action or failure visible when
	// the terminal can only fit one additional line.
	limit := max(1, m.height-16)
	if m.subscription != nil {
		limit = max(1, m.height-14)
	}
	reportFailure := m.state.State == failed || m.state.State == unreachable || m.state.State == degraded
	if reportFailure && m.state.Detail != "" {
		notes = append(notes, m.state.Detail)
	}
	if m.pending != nil {
		label := "Next profile: "
		if m.switchRequests != nil {
			label = "Checking candidate: "
		}
		notes = append(notes, label+m.pending.Name)
	} else if m.switchNote != "" {
		notes = append(notes, m.switchNote)
	}
	if m.libraryNote != "" {
		notes = append(notes, m.libraryNote)
	}
	if m.hasSession() && m.current != nil &&
		!slices.ContainsFunc(m.profiles, func(p profile) bool { return p.ID == m.current.ID }) {
		notes = append(notes, "In use: previous configuration · Enter a saved profile to switch")
	}
	if m.subscription == nil && !m.serverDetails {
		if ping := m.httpCheckStatus(); ping != "" {
			notes = append(notes, ping)
		}
	}
	if !reportFailure && m.state.Detail != "" {
		notes = append(notes, m.state.Detail)
	}
	return notes[:min(limit, len(notes))]
}
