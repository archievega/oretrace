package main

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Only expose the display fields. Profiles can contain credentials and entire
// Xray documents, which neither the menu nor the control channel needs.
type trayProfile struct{ ID, Name string }
type traySnapshot struct {
	Active, Next, Paused trayProfile
	Since, ResumeAt      int64
	Event                sessionEvent
}

type trayUpdate struct {
	event          sessionEvent
	exited, failed bool
}

type trayNetwork struct {
	signals <-chan struct{}
	read    func() (networkPath, bool)
	helper  func() (bool, error)
}

type traySession struct {
	traySnapshot
	directory, client       string
	process                 *os.Process
	control                 io.WriteCloser
	canSwitch               bool
	updates                 chan trayUpdate
	sleeping                bool
	signingIn, checkingWiFi bool
	interruptedStart        trayProfile
	retry                   <-chan time.Time
	retries                 int
	nextAttempt             time.Time
	lastPath                networkPath
	network                 trayNetwork
	library                 *trayLibrary
}

func (s *traySession) target(id string) (trayProfile, bool) {
	if s.library != nil && s.library.current(s.directory) {
		target, ok := s.library.targets[id]
		return target, ok
	}
	p, err := loadProfileByID(s.directory, id)
	if err != nil || p.ID != id {
		return trayProfile{}, false
	}
	return trayProfile{p.ID, profileDisplayName(p)}, true
}

// Use the installed CLI so terminal windows can come and go independently.
func (s *traySession) connect(id string) {
	if id == "" || (s.process != nil && s.Active.ID == id && s.Event.State != stopping) {
		return
	}
	if s.retries > 0 && id == s.Active.ID {
		s.nextAttempt = time.Time{}
		s.checkReconnect()
		return
	}
	target, ok := s.target(id)
	if !ok {
		s.Event.Detail = "Profile unavailable · reopen the server list"
		return
	}
	if s.process != nil && s.Event.State != stopping {
		if s.Next.ID != "" {
			return
		}
		if !s.canSwitch || s.control == nil {
			s.Event.Detail = "Switch unavailable · check helper upgrade"
			return
		}
		if s.Event.State != online {
			s.Event.Detail = "Wait for VPN verification"
			return
		}
		if _, err := io.WriteString(s.control, target.ID+"\n"); err != nil {
			s.Event.Detail = "Switch unavailable"
			return
		}
		s.Next = target
		return
	}
	s.stop()
	if s.process != nil {
		s.Next = target
		return
	}
	s.launch(target)
}

func (s *traySession) launch(target trayProfile) {
	s.interruptedStart = trayProfile{}
	cmd := exec.Command(s.client, "--config-dir", s.directory, "--tun", "connect", target.ID)
	cmd.Env = append(os.Environ(), "ORETRACE_TRAY_SWITCH=1")
	if s.retries > 0 {
		cmd.Env = append(cmd.Env, "ORETRACE_REQUIRE_HELPER=1")
	}
	control, err := cmd.StdinPipe()
	if err != nil {
		s.stop()
		s.Event = sessionEvent{failed, "Could not open client control pipe"}
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil || cmd.Start() != nil {
		control.Close()
		if stderr != nil {
			stderr.Close()
		}
		s.stop()
		s.Event = sessionEvent{failed, "Could not start the installed Oretrace client"}
		return
	}
	s.Active, s.process = target, cmd.Process
	s.control, s.canSwitch = control, false
	s.Since = 0
	s.Event = sessionEvent{State: tunStarting}
	go observeTrayCLI(cmd, stderr, s.updates)
}

// Keep the verified target while the CLI is gone. A replacement must pass
// its own GET before it counts as online. All timers belong to trayLoop.
func (s *traySession) scheduleReconnect() {
	delays := [...]time.Duration{time.Second, 3 * time.Second, 8 * time.Second, 20 * time.Second, time.Minute}
	delay := delays[min(s.retries, len(delays)-1)]
	s.retries = min(s.retries+1, len(delays))
	s.Since = 0
	s.Event = sessionEvent{recovering, "VPN off · retry in " + delay.String()}
	s.nextAttempt = time.Now().Add(delay)
	if s.sleeping {
		s.Event.Detail = "VPN off · waiting for wake"
		return
	}
	// A replacement may have failed on the old path while a new one
	// arrived. Keep the path sampled at launch for the next comparison.
	if s.retries == 1 && s.network.read != nil {
		s.lastPath, _ = s.network.read()
	}
	s.retry = time.After(min(delay, connectionPollInterval))
}

func (s *traySession) wake() {
	if !s.sleeping {
		return
	}
	s.sleeping = false
	s.nextAttempt = time.Time{}
	s.checkReconnect()
}

// Only poll while waiting for a replacement CLI. A real route transition
// bypasses backoff. Repeated notifications on the same route do not.
func (s *traySession) checkReconnect() {
	if s.sleeping || s.process != nil || s.retries == 0 {
		return
	}
	if s.signingIn {
		s.Event.Detail = "VPN off · waiting for Wi-Fi sign-in"
		s.retry = time.After(connectionPollInterval)
		return
	}
	path, readable := s.network.read()
	changed := readable && path.available && path != s.lastPath
	if readable {
		s.lastPath = path
	}
	if readable && !path.available {
		s.Event.Detail = "VPN off · waiting for network"
		s.retry = time.After(connectionPollInterval)
		return
	}
	if delay := time.Until(s.nextAttempt); delay > 0 && !changed {
		s.retry = time.After(min(delay, connectionPollInterval))
		return
	}
	s.reconnect(s.network.helper)
}

func (s *traySession) reconnect(checkHelper func() (bool, error)) {
	if s.retries == 0 || s.process != nil || s.sleeping {
		return
	}
	s.retry = nil
	// Never initiate an interactive approval loop from the background.
	installed, err := checkHelper()
	if err != nil || !installed {
		s.stop()
		s.Event = sessionEvent{failed, "VPN off · check oretrace helper status"}
		return
	}
	target, ok := s.target(s.Active.ID)
	if !ok {
		s.stop()
		s.Event = sessionEvent{failed, "VPN off · profile unavailable"}
		return
	}
	s.launch(target)
}

func observeTrayCLI(cmd *exec.Cmd, stderr io.Reader, updates chan<- trayUpdate) {
	scan := bufio.NewScanner(stderr)
	scan.Scan() // profile name and endpoint, never a status
	for scan.Scan() {
		label, detail, _ := strings.Cut(scan.Text(), " — ")
		state := sessionState(label)
		switch state {
		case tunSwitchReady, tunSwitched, tunSwitchFailed:
			updates <- trayUpdate{event: sessionEvent{state, detail}}
			continue
		case tunReady:
			state = online
		case tunStarting, tunChecking, recovering, degraded, unreachable, failed:
		default:
			continue
		}
		switch detail {
		case tunResolve, tunService, tunPrompt, tunPreflight, tunDNSCheck, tunActivate, tunBypass, tunDNSFailure, tunReset, tunTimeout:
		default:
			detail = probeLatency(detail)
			if state != online {
				detail = ""
			}
		}
		updates <- trayUpdate{event: sessionEvent{state, detail}}
	}
	if scan.Err() != nil {
		_, _ = io.Copy(io.Discard, stderr)
	}
	err := cmd.Wait()
	// An immediate D may arrive before the child has registered its signal handler.
	if exit, ok := err.(*exec.ExitError); ok {
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signal() == syscall.SIGINT {
			err = nil
		}
	}
	updates <- trayUpdate{exited: true, failed: err != nil}
}

const trayPaused sessionState = "Paused · VPN off"

func (s *traySession) clearPause() {
	if s.ResumeAt != 0 {
		s.ResumeAt = 0
		s.Paused = trayProfile{}
		if s.process == nil {
			s.Event = sessionEvent{State: offline}
		}
	}
}

func (s *traySession) pause(id string, minutes int, now time.Time) {
	if s.Event.State != online || s.process == nil || id != s.Active.ID || (minutes != 5 && minutes != 15 && minutes != 60) {
		return
	}
	s.stop()
	s.Paused = s.Active
	s.ResumeAt = now.Add(time.Duration(minutes) * time.Minute).Unix()
}

func (s *traySession) resume() {
	if s.process != nil || s.ResumeAt == 0 {
		return
	}
	target := s.Paused
	s.clearPause()
	if _, ok := s.target(target.ID); !ok {
		s.Event = sessionEvent{failed, "Could not resume · VPN off · select a server"}
		return
	}
	s.Active = target
	s.retries = 1
	s.nextAttempt = time.Time{}
	s.Event = sessionEvent{recovering, "VPN off · waiting for network"}
	s.checkReconnect()
}

func (s *traySession) stop() {
	s.interruptedStart = trayProfile{}
	s.retry, s.retries = nil, 0
	s.clearPause()
	s.Next = trayProfile{}
	if s.process == nil {
		s.traySnapshot = traySnapshot{Event: sessionEvent{State: offline}}
		return
	}
	if s.Event.State != stopping {
		s.Event = sessionEvent{State: stopping}
		_ = s.process.Signal(os.Interrupt)
	}
}

func (s *traySession) update(u trayUpdate) {
	if !u.exited {
		if s.Event.State != stopping {
			switch u.event.State {
			case tunSwitchReady:
				s.canSwitch = true
				return
			case tunSwitched, tunSwitchFailed:
				if s.Next.ID != "" && s.Next.ID == u.event.Detail {
					if u.event.State == tunSwitched {
						s.Active = s.Next
						s.Since = time.Now().Unix()
						s.Event = sessionEvent{State: tunChecking}
					} else {
						s.Event.Detail = "Switch failed · previous server kept"
					}
					s.Next = trayProfile{}
				}
				return
			}
			if u.event.State == online && s.Since == 0 {
				s.Since = time.Now().Unix()
				s.retries = 0
			}
			s.Event = u.event
		}
		return
	}
	next, paused, until := s.Next, s.Paused, s.ResumeAt
	stoppingNow := s.Event.State == stopping
	s.process = nil
	if s.control != nil {
		_ = s.control.Close()
		s.control = nil
	}
	s.canSwitch = false
	s.Next = trayProfile{}
	if !stoppingNow && (s.Since != 0 || s.retries > 0) {
		s.scheduleReconnect()
		return
	}
	// A cold start can fail before the Wi-Fi check finishes. Keep only
	// its display identity. Never retry this unverified profile on a timer.
	if !stoppingNow && (s.signingIn || s.checkingWiFi) {
		s.interruptedStart = s.Active
	}
	s.traySnapshot = traySnapshot{Event: sessionEvent{State: offline}}
	if u.failed || !stoppingNow {
		s.Event = sessionEvent{failed, "TUN ended unexpectedly · check oretrace doctor"}
		return
	}
	if until != 0 {
		s.Paused, s.ResumeAt = paused, until
		s.Event = sessionEvent{trayPaused, "Direct traffic · " + paused.Name + " · resumes at " + time.Unix(until, 0).Format("15:04")}
		return
	}
	// Wait for CLI cleanup (including DNS and routes) before starting a switch.
	if next.ID != "" {
		s.connect(next.ID)
	}
}

func (s *traySession) wifiResult(result string) {
	wasSigningIn := s.signingIn
	s.checkingWiFi = result == "checking"
	s.signingIn = result == "login"
	if !s.signingIn && !(wasSigningIn && result == "online") {
		s.interruptedStart = trayProfile{}
	}
	if !wasSigningIn || result != "online" || s.process != nil || s.sleeping {
		return
	}
	if s.retries == 0 && s.Event.State == failed && s.interruptedStart.ID != "" {
		s.Active = s.interruptedStart
		s.interruptedStart = trayProfile{}
		s.Event = sessionEvent{recovering, "Wi-Fi ready · reconnecting"}
		s.retries = 1
	}
	if s.retries > 0 {
		s.nextAttempt = time.Time{}
		s.checkReconnect()
	}
}
