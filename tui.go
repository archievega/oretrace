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
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"oretrace/internal/library"
)

type tuiModel struct {
	tuiLibrary
	tuiViewport
	tuiSession
	tray                *trayView
	ctx                 context.Context
	workers             *sync.WaitGroup
	config              runOptions
	directory           string
	reportShutdownError func(error)
}

func runTUI(ctx context.Context, cfg runOptions, directory string, profiles []profile, in io.Reader, out io.Writer) error {
	return runTUIView(ctx, cfg, directory, profiles, in, out, nil, traySnapshot{})
}

func runTUIView(ctx context.Context, cfg runOptions, directory string, profiles []profile, in io.Reader, out io.Writer, tray *trayView, initial traySnapshot) error {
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
		ctx:                 appCtx,
		workers:             &workers,
		config:              cfg,
		directory:           directory,
		reportShutdownError: reportShutdownError,
		tuiLibrary:          tuiLibrary{profiles: profiles, home: true},
		tuiSession:          tuiSession{state: sessionEvent{State: offline}},
		tuiViewport:         tuiViewport{width: 80, height: 24},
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

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// A consecutive run of animation ticks is the only interval in which
	// every field except the portal frame is known to be unchanged.
	_, tick := msg.(portalTick)
	if !tick {
		m.portalViews = [portalFrames]*tea.View{}
	}
	if m.menuAssets == nil {
		m.menuView = nil
	}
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
	cmd := m.update(msg)
	cmd = m.schedulePortal(cmd)
	if tick && m.animatePortal() && !m.menuInFlight && m.menuPlacement == m.menuDesired {
		return m.renderPortalTick(cmd)
	}
	return m.withGrotMenu(cmd)
}

func (m *tuiModel) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case traySnapshot:
		m.applyTray(msg)
		return m.tray.receive
	case trayClosed:
		return tea.Quit
	case portalTick:
		m.portalPending = false
		if m.animatePortal() {
			m.portalFrame = (m.portalFrame + 1) % portalFrames
		}
	case tuiSessionEvent:
		return m.handleSessionEvent(msg)
	case libraryResult:
		m.finishLibraryChange(msg)
	case httpCheckEvent:
		return m.handleHTTPCheck(msg)
	case tea.PasteMsg:
		m.handleLibraryPaste(msg.Content)
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	default:
		return m.updateViewport(msg)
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
		m.handleSearchKey(key, msg.Key().Text)
		return nil
	}
	key = tuiShortcut(key)
	switch key {
	case "q":
		return tea.Quit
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
	case "p":
		m.home = false
		return m.toggleHTTPCheck()
	case "r":
		return m.refreshSelectedCollection()
	case "d":
		if m.tray != nil {
			m.request(trayRequest{Action: "disconnect"})
			return nil
		}
		m.disconnect()
	case "enter":
		return m.connectSelection()
	default:
		rows := 0
		if key == "pgup" || key == "pgdown" {
			rows, _ = m.serverRows(len(m.sessionNotes()))
		}
		m.handleNavigation(key, rows)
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
		m.request(trayRequest{Action: "connect", ID: target.ID})
		return nil
	}
	if m.cancel == nil {
		return m.start(target)
	}
	m.switchTo(target, m.config.tun)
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
