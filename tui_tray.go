package main

import tea "charm.land/bubbletea/v2"

type trayClosed struct{}

func (v *trayView) receive() tea.Msg {
	var state traySnapshot
	if err := v.reader.Decode(&state); err != nil {
		return trayClosed{}
	}
	return state
}

// Write small local commands in key order. All slow work and state changes
// run in the background owner, including during a terminal hangup.
func (v *trayView) request(req trayRequest) tea.Cmd {
	if v.send(req) != nil {
		return tea.Quit
	}
	return nil
}

func (m tuiModel) hasSession() bool {
	return m.cancel != nil || m.tray != nil && m.current != nil
}

func (m *tuiModel) applyTray(s traySnapshot) {
	m.state = s.Event
	m.current = s.Active.profile()
	m.pending = s.Next.profile()
}

func (p trayProfile) profile() *profile {
	if p.ID == "" {
		return nil
	}
	return &profile{ID: p.ID, Name: p.Name}
}
