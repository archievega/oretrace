package main

import (
	"encoding/json"
	"net"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
)

func TestTraySlowControlPeer(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	v := &trayView{Conn: a}
	stop := v.startSender()
	defer stop()
	var m tuiModel
	m.tray = v
	connect := trayRequest{Action: "connect", ID: "fi"}
	disconnect := trayRequest{Action: "disconnect"}
	start := time.Now()
	m.request(connect)
	m.request(disconnect)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 95, Height: 32})
	if time.Since(start) > 500*time.Millisecond || next.(tuiModel).width != 95 {
		t.Fatal("stalled peer blocked resize")
	}
	_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
	dec := json.NewDecoder(b)
	for _, want := range []trayRequest{connect, disconnect} {
		var got trayRequest
		if err := dec.Decode(&got); err != nil || got != want {
			t.Fatalf("got %+v (%v), want %+v", got, err, want)
		}
	}
}
func TestTrayDisconnectReserved(t *testing.T) {
	var m tuiModel
	q := make(chan trayRequest, trayQueueSize+1)
	m.tray = &trayView{requests: q}
	for range trayQueueSize + 1 {
		m.request(trayRequest{Action: "connect"})
	}
	if m.switchNote == "" || len(q) != trayQueueSize {
		t.Fatal("missing backpressure")
	}
	m.request(trayRequest{Action: "disconnect"})
	m.request(trayRequest{Action: "disconnect"})
	for range trayQueueSize {
		if (<-q).Action != "connect" {
			t.Fatal("reordered connect")
		}
	}
	if len(q) != 1 || (<-q).Action != "disconnect" {
		t.Fatal("lost disconnect")
	}
}

func TestTrayDetachDrainsDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		var m tuiModel
		m.tray = &trayView{Conn: a}
		stop := m.tray.startSender()
		m.request(trayRequest{Action: "connect", ID: "fi"})
		m.request(trayRequest{Action: "disconnect"})
		go func() {
			dec := json.NewDecoder(b)
			for _, want := range []string{"connect", "disconnect"} {
				time.Sleep(650 * time.Millisecond)
				var r trayRequest
				if err := dec.Decode(&r); err != nil || r.Action != want {
					t.Errorf("want %s, got %+v: %v", want, r, err)
					return
				}
			}
		}()
		stop()
		synctest.Wait()
	})
}
