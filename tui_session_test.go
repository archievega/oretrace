package main

import "testing"

func TestTUIIgnoresLateSessionEvents(t *testing.T) {
	de, fi := profile{ID: "de"}, profile{ID: "fi"}
	events := make(chan socksSwitchEvent)
	m := tuiModel{tuiSession: tuiSession{
		current: &de, pending: &fi, sessionStream: events, cancel: func() {},
		switchRequests: make(chan profile, 1), state: sessionEvent{State: online},
	}}
	send := func(stream <-chan socksSwitchEvent, status sessionEvent) {
		next, _ := m.Update(tuiSessionEvent{events: stream, event: socksSwitchEvent{status: status}})
		m = next.(tuiModel)
	}
	send(make(chan socksSwitchEvent), sessionEvent{State: offline})
	send(events, sessionEvent{tunSwitched, "other"})
	if m.current != &de || m.pending != &fi || m.state.State != online || m.sessionStream != events {
		t.Fatal("unrelated connection or switch changed the session")
	}
	m.disconnect()
	send(events, sessionEvent{tunSwitched, "fi"})
	send(events, sessionEvent{State: online})
	if m.current != &de || m.pending != nil || m.state.State != stopping {
		t.Fatal("late connection events undid disconnect")
	}
	send(events, sessionEvent{State: offline})
	if m.current != nil || m.cancel != nil || m.sessionStream != nil || m.switchRequests != nil || m.state.State != offline {
		t.Fatal("terminal event did not finish disconnect")
	}
}

func TestTUIBusySwitchPreservesActive(t *testing.T) {
	m := tuiSession{current: &profile{ID: "de"}, switchRequests: make(chan profile, 1), state: sessionEvent{State: online}, tunCanSwitch: true}
	m.switchRequests <- profile{ID: "first"}
	m.switchTo(profile{ID: "fi"}, true)
	if m.pending != nil || m.current.ID != "de" || m.switchNote == "" || (<-m.switchRequests).ID != "first" {
		t.Fatal("replaced a queued switch or active profile")
	}
}
