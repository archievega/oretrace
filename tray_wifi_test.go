package main

import (
	"testing"

	"oretrace/internal/netwatch"
)

func TestWiFiLoginRetry(t *testing.T) {
	s := traySession{signingIn: true}
	s.Active = trayProfile{ID: "test"}
	s.Since = 1
	s.update(trayUpdate{exited: true, failed: true})
	s.checkReconnect()
	if s.retries != 1 || s.retry == nil || s.process != nil {
		t.Fatal("lost target or retried during login")
	}
	s.stop()
	s.wifiResult("online")
	if s.retries != 0 || s.Active.ID != "" {
		t.Fatal("manual stop failed")
	}
}

func TestWiFiInterruptedStartRequiresPortal(t *testing.T) {
	s := traySession{network: trayNetwork{read: func() (netwatch.Path, bool) { return netwatch.Path{}, true }}}
	s.Active = trayProfile{ID: "test"}
	s.wifiResult("checking")
	s.update(trayUpdate{exited: true, failed: true})
	s.wifiResult("online")
	if s.retries != 0 || s.retry != nil {
		t.Fatal("ordinary check retried a failed cold start")
	}
	s.Active = trayProfile{ID: "test"}
	s.wifiResult("checking")
	s.update(trayUpdate{exited: true, failed: true})
	s.wifiResult("login")
	s.wifiResult("online")
	if s.Active.ID != "test" || s.retries != 1 || s.Event.State != recovering {
		t.Fatal("did not preserve the interrupted profile")
	}
}
