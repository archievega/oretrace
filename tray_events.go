package main

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"sync/atomic"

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

// Read each stream until EOF before Wait. A long diagnostic must never
// truncate the event stream, even when an older client writes to stderr.
func scanEventLines(input io.Reader, consume func([]byte)) {
	r := bufio.NewReaderSize(input, 64<<10)
	for {
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			for err == bufio.ErrBufferFull {
				_, err = r.ReadSlice('\n')
			}
		} else if len(line) > 0 {
			if line[len(line)-1] == '\n' {
				line = line[:len(line)-1]
			}
			consume(line)
		}
		if err != nil {
			return
		}
	}
}

// Only pre-v1 clients write events to stderr. Keep it separate so a
// diagnostic at process startup cannot obscure the protocol header.
func readTrayEvents(stdout, stderr io.Reader, updates chan<- trayUpdate) {
	var typed atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		banner := true
		scanEventLines(stderr, func(line []byte) {
			if typed.Load() {
				return
			}
			if banner {
				banner = false
				return
			}
			label, detail, _ := strings.Cut(string(line), " — ")
			state := sessionState(label)
			switch state {
			case tunReady:
				state = online
			case tunStarting, tunChecking, recovering, degraded, unreachable, failed, tunSwitchReady, tunSwitched, tunSwitchFailed:
			default:
				return
			}
			if ev, ok := wireEvent(sessionEvent{state, detail}); ok {
				updates <- trayUpdate{event: displayEvent(ev)}
			}
		})
	}()
	supported := false
	scanEventLines(stdout, func(line []byte) {
		if !typed.Load() {
			if strings.HasPrefix(string(line), ipc.Prefix) {
				typed.Store(true)
				supported = string(line) == ipc.Header
			}
			return
		}
		if !supported {
			return
		}
		if ev, ok := ipc.Decode(line); ok {
			updates <- trayUpdate{event: displayEvent(ev)}
		}
	})
	<-done
}

// The ordinary CLI still prints the same messages on stderr. A tray-owned
// child uses stdout for events instead, with no profile banner.
func connectReporter(cfg runOptions, p profile, stdout, stderr io.Writer, structured bool) (func(sessionEvent) error, error) {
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
