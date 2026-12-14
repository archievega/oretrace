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

// Update is the sole producer. Reserve the last slot for Disconnect so a
// burst of Connect requests can never prevent the user from stopping.
const trayQueueSize = 8

func (v *trayView) startSender() func() {
	v.requests = make(chan trayRequest, trayQueueSize+1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for req := range v.requests {
			if err := v.send(req); err != nil {
				// Unblock receive, which delivers trayClosed to the program.
				_ = v.Close()
				return
			}
		}
	}()
	return func() {
		close(v.requests)
		// Each send has its own deadline. A shorter aggregate deadline
		// could drop the last disconnect after a slow connect.
		<-done
	}
}

func (m *tuiModel) request(req trayRequest) {
	q := m.tray.requests
	if req.Action != "disconnect" && len(q) >= trayQueueSize {
		m.switchNote = "Menu bar busy · try again"
		return
	}
	select {
	case q <- req:
		m.switchNote = ""
	default:
		// The only request that can fill the reserved slot is a disconnect.
		// A repeated disconnect has the same effect.
	}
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
