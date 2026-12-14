package main

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"oretrace/internal/ipc"
)

// Wire names stay stable when CLI labels or translations change.
var eventKinds = map[sessionState]ipc.Kind{
	tunStarting: ipc.Preparing, tunChecking: ipc.Checking, online: ipc.Online,
	recovering: ipc.Recovering, degraded: ipc.Degraded, unreachable: ipc.Unreachable, failed: ipc.Failed,
	tunSwitchReady: ipc.SwitchReady, tunSwitched: ipc.Switched, tunSwitchFailed: ipc.SwitchFailed,
}

// Only messages already exposed by the tray are allowed across this boundary.
var reasonText = map[string]string{
	"resolve": tunResolve, "helper": tunService, "approval": tunPrompt, "preflight": tunPreflight,
	"dns": tunDNSCheck, "activate": tunActivate, "bypass": tunBypass, "dns_failure": tunDNSFailure,
	"reset": tunReset, "timeout": tunTimeout,
}

func wireEvent(e sessionEvent) (ipc.Event, bool) {
	switch e.State {
	case starting:
		e.State = tunStarting
	case checking:
		e.State = tunChecking
	}
	kind, ok := eventKinds[e.State]
	if !ok {
		return ipc.Event{}, false
	}
	msg := ipc.Event{Kind: kind}
	switch kind {
	case ipc.Switched, ipc.SwitchFailed:
		msg.ProfileID = e.Detail
	case ipc.Online:
		msg.LatencyMS = probeMilliseconds(e.Detail)
	case ipc.SwitchReady:
	default:
		for code, label := range reasonText {
			if label == e.Detail {
				msg.Reason = code
				break
			}
		}
	}
	return msg, msg.Valid()
}

func displayEvent(msg ipc.Event) sessionEvent {
	var state sessionState
	for s, k := range eventKinds {
		if k == msg.Kind {
			state = s
			break
		}
	}
	detail := reasonText[msg.Reason]
	if msg.ProfileID != "" {
		detail = msg.ProfileID
	}
	if msg.LatencyMS != nil {
		detail = fmt.Sprintf("%d ms", *msg.LatencyMS)
	}
	return sessionEvent{state, detail}
}

// A new tray opts in to v1. Older installed clients ignore the environment
// flag and send their profile banner followed by display text on stderr.
// Select the decoder once. A diagnostic can never become a v1 event.
func readTrayEvents(input io.Reader, updates chan<- trayUpdate) {
	scan := bufio.NewScanner(input)
	if !scan.Scan() {
		_, _ = io.Copy(io.Discard, input)
		return
	}
	header := scan.Text()
	structured := header == ipc.Header
	if !structured && strings.HasPrefix(header, "oretrace-events/") && !strings.Contains(header, " · ") {
		_, _ = io.Copy(io.Discard, input)
		return
	}
	for scan.Scan() {
		var ev ipc.Event
		var ok bool
		if structured {
			ev, ok = ipc.Decode(scan.Bytes())
		} else {
			label, detail, _ := strings.Cut(scan.Text(), " — ")
			state := sessionState(label)
			if state == tunReady {
				state = online
			}
			ev, ok = wireEvent(sessionEvent{state, detail})
		}
		if ok {
			updates <- trayUpdate{event: displayEvent(ev)}
		}
	}
	if scan.Err() != nil {
		_, _ = io.Copy(io.Discard, input)
	}
}

// The ordinary CLI still prints the same messages on stderr. A tray-owned
// child uses stdout for events instead, with no profile banner.
func connectReporter(cfg settings, p profile, stdout, stderr io.Writer, structured bool) (func(sessionEvent) error, error) {
	if structured {
		enc, err := ipc.Start(stdout)
		if err != nil {
			return nil, err
		}
		return func(e sessionEvent) error {
			msg, ok := wireEvent(e)
			if !ok {
				return nil
			}
			return enc.Encode(msg)
		}, nil
	}
	fmt.Fprintf(stderr, "%s · %s\n", p.Name, p.Endpoint)
	return func(e sessionEvent) error {
		if e.Detail == "" {
			fmt.Fprintln(stderr, cfg.sessionLabel(e.State))
		} else {
			fmt.Fprintf(stderr, "%s — %s\n", cfg.sessionLabel(e.State), e.Detail)
		}
		return nil
	}, nil
}
