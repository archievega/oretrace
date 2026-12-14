package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"oretrace/internal/config"
	"oretrace/internal/netwatch"
)

func TestSOCKSHandoffKeepsDEUntilFIVerifies(t *testing.T) {
	listener := simulationListener(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	requests := make(chan profile)
	results := make(chan socksSwitchEvent, 16)
	checks := make(chan chan bool)
	de, fi := profile{ID: "de", Name: "DE"}, profile{ID: "fi", Name: "FI"}
	launch := func(ctx context.Context, _ runOptions, p profile, emit func(sessionEvent, *socksRoute)) error {
		if p.ID == fi.ID {
			emit(sessionEvent{unreachable, "fixture DNS delay"}, nil)
		}
		return simulateBackend(ctx, p, checks, emit)
	}
	stopped := make(chan error, 1)
	go func() {
		stopped <- serveSOCKSHandoff(ctx, runOptions{Settings: config.Settings{ProbeURL: "http://probe.invalid"}}, de, requests, listener, socksHandoffOptions{launch: launch, candidateTimeout: profileSwitchTimeout}, func(event socksSwitchEvent) {
			results <- event
		})
	}()
	await := func() socksSwitchEvent {
		t.Helper()
		return awaitSimulation(t, ctx, results)
	}
	address := listener.Addr().String()
	if event := await(); event.status.State != online {
		t.Fatalf("DE did not become ready: %+v", event)
	}
	old := simulationSOCKSClient(t, address)
	defer old.Close()
	simulationExchange(t, old, "DE")

	for _, accept := range []bool{false, true} {
		select {
		case requests <- fi:
		case <-ctx.Done():
			t.Fatal("switch request timed out")
		}
		decision := awaitSimulation(t, ctx, checks)
		simulationExchange(t, old, "DE")
		fresh := simulationSOCKSClient(t, address)
		simulationExchange(t, fresh, "DE")
		fresh.Close()
		decision <- accept

		event := await()
		if !event.switchDone {
			t.Fatalf("expected switch result, got %+v", event)
		}
		if !accept {
			if event.activated != nil || !strings.Contains(event.note, "Could not switch to FI") {
				t.Fatalf("FI failure changed the active route: %+v", event)
			}
			simulationExchange(t, old, "DE")
			fresh = simulationSOCKSClient(t, address)
			simulationExchange(t, fresh, "DE")
			fresh.Close()
			continue
		}
		if event.activated == nil || event.activated.ID != fi.ID || event.status.State != online {
			t.Fatalf("verified FI was not activated: %+v", event)
		}
		fresh = simulationSOCKSClient(t, address)
		simulationExchange(t, fresh, "FI")
		fresh.Close()
		if err := old.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("expected prior DE stream to close on promotion, got %v", err)
		}
	}
	cancel()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("relay did not stop with the session")
	}
	if conn, err := net.DialTimeout("tcp4", address, 200*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("public port still accepts connections after shutdown")
	}
}

func TestTUICandidateFailureKeepsActiveProfile(t *testing.T) {
	de, fi := profile{ID: "de", Name: "DE"}, profile{ID: "fi", Name: "FI"}
	events := make(chan socksSwitchEvent)
	m := tuiModel{
		tuiSession: tuiSession{
			current:        &de,
			pending:        &fi,
			sessionStream:  events,
			switchRequests: make(chan profile, 1),
			state:          sessionEvent{State: online},
		},
		tuiViewport: tuiViewport{width: 80, height: 24},
	}
	if !strings.Contains(m.View().Content, "Checking candidate: FI") {
		t.Fatal("candidate is missing from the view")
	}
	next, _ := m.Update(tuiSessionEvent{event: socksSwitchEvent{switchDone: true, note: "Could not switch to FI"}, events: events})
	m = next.(tuiModel)
	if m.pending != nil || m.current.ID != de.ID || m.state.State != online || !strings.Contains(m.View().Content, "Could not switch to FI") {
		t.Fatalf("candidate failure changed the DE session or lost the outcome: %+v", m)
	}
	next, _ = m.Update(tuiSessionEvent{event: socksSwitchEvent{status: sessionEvent{State: online}, activated: &fi, switchDone: true}, events: events})
	if m = next.(tuiModel); m.current.ID != fi.ID || m.switchNote != "" {
		t.Fatal("successful switch did not update the active profile")
	}
}

func awaitSimulation[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case event := <-ch:
		return event
	case <-ctx.Done():
		t.Fatal("simulation timed out")
		var zero T
		return zero
	}
}

func simulationListener(t *testing.T) *net.TCPListener {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

func simulateBackend(parent context.Context, p profile, checks chan<- chan bool, emit func(sessionEvent, *socksRoute)) error {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	var server sync.WaitGroup
	server.Go(func() {
		var clients sync.WaitGroup
		defer clients.Wait()
		for {
			conn, err := listener.AcceptTCP()
			if err != nil {
				return
			}
			clients.Go(func() {
				defer conn.Close()
				stop := context.AfterFunc(ctx, func() { conn.Close() })
				defer stop()
				simulateSOCKSReply(conn, p.Name)
			})
		}
	})
	defer func() {
		cancel()
		listener.Close()
		server.Wait()
	}()
	if p.ID == "fi" {
		decision := make(chan bool, 1)
		select {
		case checks <- decision:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case pass := <-decision:
			if !pass {
				emit(sessionEvent{degraded, "simulated probe failure"}, nil)
				<-ctx.Done()
				return nil
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	proxy := &url.URL{Host: listener.Addr().String(), User: url.UserPassword("oretrace", "simulated")}
	emit(sessionEvent{State: online}, &socksRoute{ctx: ctx, proxy: proxy, verifyConnection: func(uint64) bool { return true }})
	<-ctx.Done()
	return nil
}

var simulationConnectReply = [10]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80}

func simulateSOCKSReply(conn net.Conn, label string) {
	var greeting [3]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil || greeting != [3]byte{5, 1, 2} {
		return
	}
	if _, err := conn.Write([]byte{5, 2}); err != nil {
		return
	}
	// Match the exact RFC 1929 authentication packet before accepting CONNECT.
	wantAuth := "\x01\x08oretrace\x09simulated"
	auth := make([]byte, len(wantAuth))
	if _, err := io.ReadFull(conn, auth); err != nil || string(auth) != wantAuth {
		return
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return
	}
	var request [10]byte
	if _, err := io.ReadFull(conn, request[:]); err != nil || request[0] != 5 || request[1] != 1 {
		return
	}
	if _, err := conn.Write(simulationConnectReply[:]); err != nil {
		return
	}
	var ping [1]byte
	for {
		if _, err := io.ReadFull(conn, ping[:]); err != nil {
			return
		}
		if _, err := io.WriteString(conn, label); err != nil {
			return
		}
	}
}

func simulationSOCKSClient(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := conn.Write([]byte{5, 1, 0}); err != nil {
		t.Fatal(err)
	}
	var method [2]byte
	if _, err := io.ReadFull(conn, method[:]); err != nil || method != [2]byte{5, 0} {
		t.Fatalf("client greeting: %v, %v", method, err)
	}
	request := simulationConnectReply
	request[1] = 1
	if _, err := conn.Write(request[:]); err != nil {
		t.Fatal(err)
	}
	var reply [10]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil || reply != simulationConnectReply {
		t.Fatalf("client CONNECT: %v, %v", reply, err)
	}
	return conn
}

func simulationExchange(t *testing.T, conn net.Conn, want string) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := conn.Write([]byte{'?'}); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != want {
		t.Fatalf("traffic went via %q, want %q (%v)", got, want, err)
	}
}

func TestSOCKSHandoffRejectsQueuedPreWakeVerification(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listener := simulationListener(t)
	de, fi := profile{ID: "de", Name: "DE"}, profile{ID: "fi", Name: "FI"}
	requests := make(chan profile)
	type backend struct {
		ctx  context.Context
		emit func(sessionEvent, *socksRoute)
	}
	backends := make(chan backend, 2)
	events := make(chan socksSwitchEvent, 8)
	paused, resume := make(chan struct{}), make(chan struct{})
	var sleep atomic.Int64
	monitor := netwatch.Watch(ctx, func() (time.Duration, bool) { return time.Duration(sleep.Load()), true }, simulatedAvailablePath)
	stopped := make(chan error, 1)
	go func() {
		stopped <- serveSOCKSHandoff(ctx, runOptions{Settings: config.Settings{ProbeURL: "http://probe.invalid"}}, de, requests, listener, socksHandoffOptions{
			candidateTimeout: profileSwitchTimeout,
			launch: func(ctx context.Context, _ runOptions, _ profile, emit func(sessionEvent, *socksRoute)) error {
				backends <- backend{ctx, emit}
				<-ctx.Done()
				return nil
			}}, func(event socksSwitchEvent) {
			if event.status.Detail == "pause controller" {
				close(paused)
				select {
				case <-resume:
				case <-ctx.Done():
				}
				return
			}
			events <- event
		})
	}()
	active := awaitSimulation(t, ctx, backends)
	active.emit(sessionEvent{State: online}, &socksRoute{ctx: active.ctx})
	awaitSimulation(t, ctx, events)
	select {
	case requests <- fi:
	case <-ctx.Done():
		t.Fatal("switch request timed out")
	}
	candidate := awaitSimulation(t, ctx, backends)

	active.emit(sessionEvent{checking, "pause controller"}, nil)
	awaitSimulation(t, ctx, paused)
	beforeWake := monitor.Sample().Generation
	candidate.emit(sessionEvent{State: online}, &socksRoute{
		ctx: candidate.ctx, verifyConnection: monitor.Verify, verifiedAt: beforeWake,
	})
	sleep.Store(int64(time.Hour))
	active.emit(sessionEvent{checking, "queue drained"}, nil)
	close(resume)

	if got := awaitSimulation(t, ctx, events); got.status.Detail != "queue drained" || got.activated != nil {
		t.Fatalf("queued pre-wake verification switched to FI: %+v", got)
	}
	if active.ctx.Err() != nil {
		t.Fatal("DE stopped before a fresh GET")
	}

	afterWake := monitor.Sample().Generation
	candidate.emit(sessionEvent{online, "fresh HTTP 204"}, &socksRoute{
		ctx: candidate.ctx, verifyConnection: monitor.Verify, verifiedAt: afterWake,
	})
	if got := awaitSimulation(t, ctx, events); got.activated == nil || got.activated.ID != fi.ID {
		t.Fatalf("post-wake verification did not activate FI: %+v", got)
	}
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestSOCKSHandoffTimesOutCandidateWithoutCurrentProof(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listener := simulationListener(t)
	de, fi := profile{ID: "de", Name: "DE"}, profile{ID: "fi", Name: "FI"}
	requests := make(chan profile)
	events := make(chan socksSwitchEvent, 8)
	checks := make(chan chan bool)
	stopped := make(chan error, 1)
	options := socksHandoffOptions{
		candidateTimeout: 250 * time.Millisecond,
		launch: func(ctx context.Context, _ runOptions, p profile, emit func(sessionEvent, *socksRoute)) error {
			return simulateBackend(ctx, p, checks, func(event sessionEvent, route *socksRoute) {
				if p.ID == fi.ID && event.State == online {
					route.verifyConnection = func(uint64) bool { return false }
				}
				emit(event, route)
			})
		},
	}
	go func() {
		stopped <- serveSOCKSHandoff(ctx, runOptions{Settings: config.Settings{ProbeURL: "http://probe.invalid"}}, de, requests, listener, options,
			func(event socksSwitchEvent) { events <- event })
	}()
	awaitSimulation(t, ctx, events)
	select {
	case requests <- fi:
	case <-ctx.Done():
		t.Fatal("switch request timed out")
	}
	awaitSimulation(t, ctx, checks) <- true
	if got := awaitSimulation(t, ctx, events); !got.switchDone || got.activated != nil || !strings.Contains(got.note, "timed out") {
		t.Fatalf("unverifiable FI did not time out cleanly: %+v", got)
	}

	client := simulationSOCKSClient(t, listener.Addr().String())
	defer client.Close()
	simulationExchange(t, client, "DE")
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestTUIStopsQueuedSwitchOnProxyRollbackFailure(t *testing.T) {
	de, fi := profile{ID: "de"}, profile{ID: "fi"}
	events := make(chan socksSwitchEvent)
	m := tuiModel{
		ctx:        t.Context(),
		workers:    new(sync.WaitGroup),
		config:     runOptions{Settings: config.Settings{ProxyHelper: "/nonexistent/oretrace-test"}, systemProxy: true},
		tuiLibrary: tuiLibrary{profiles: []profile{de, fi}},
		tuiSession: tuiSession{current: &de, pending: &fi, sessionStream: events, cancel: func() {}, state: sessionEvent{State: stopping}},
	}
	const failure = "system proxy rollback needs attention"
	next, cmd := m.Update(tuiSessionEvent{event: socksSwitchEvent{status: sessionEvent{failed, failure}}, events: events})
	m = next.(tuiModel)
	if m.cancel != nil {
		m.cancel()
		m.workers.Wait()
	}
	if cmd != nil || m.pending != nil || m.state.State != failed || m.state.Detail != failure {
		t.Fatal("a queued switch hid a failed rollback")
	}
}
