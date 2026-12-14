package main

import (
	"context"
	"errors"
	"slices"

	tea "charm.land/bubbletea/v2"

	"oretrace/internal/library"
)

type tuiSession struct {
	current        *profile
	pending        *profile
	cancel         context.CancelFunc
	state          sessionEvent
	sessionStream  <-chan socksSwitchEvent
	switchRequests chan profile
	switchNote     string
	tunCanSwitch   bool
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
	m.workers.Go(func() {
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
	})
	return readSessionEvent(m.ctx, events)
}

func (m *tuiSession) applySessionEvent(event socksSwitchEvent) {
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
	if !event.status.terminal() {
		if m.state.State != stopping && event.status.State != "" {
			m.state = event.status
		}
		return
	}
	m.state = event.status
	m.cancel = nil
	m.sessionStream = nil
	if m.switchRequests != nil || event.status.State == failed {
		m.switchRequests, m.pending = nil, nil
	}
}

func (m *tuiModel) handleSessionEvent(msg tuiSessionEvent) tea.Cmd {
	if msg.events != m.sessionStream {
		return nil
	}

	m.applySessionEvent(msg.event)
	if !msg.event.status.terminal() {
		return readSessionEvent(m.ctx, msg.events)
	}
	if m.pending != nil {
		next := *m.pending
		m.pending = nil
		if slices.ContainsFunc(m.profiles, func(p profile) bool { return p.ID == next.ID }) {
			return m.start(next)
		}
		m.libraryNote = "The queued profile changed. Select the saved profile again."
	}
	if m.state.State == offline {
		m.current = nil
	}
	return nil
}

func (m *tuiSession) disconnect() {
	if m.cancel != nil {
		m.pending = nil
		m.switchNote = ""
		m.cancel()
		m.state = sessionEvent{State: stopping}
	}
}

func (m *tuiSession) switchTo(target profile, tun bool) {
	if m.switchRequests != nil {
		if tun && (!m.tunCanSwitch || m.state.State != online) {
			m.switchNote = "Wait for TUN verification"
			if m.state.State == online {
				m.switchNote = "Switch unavailable · check helper upgrade"
			}
			return
		}
		if m.state.State != stopping && m.pending == nil && m.current.ID != target.ID {
			select {
			case m.switchRequests <- target:
				m.pending, m.switchNote = &target, ""
			default:
				m.switchNote = "Switch unavailable"
			}
		}
		return
	}
	if m.current.ID != target.ID || m.state.State == stopping {
		m.pending = &target
		m.cancel()
		m.state = sessionEvent{State: stopping}
	}
}
