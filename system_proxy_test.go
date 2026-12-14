package main

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"
	"time"
)

func TestSystemProxyKeepsPublicRelayAndJournalThroughRetry(t *testing.T) {
	testCtx, stopTest := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopTest()
	ctx, cancel := context.WithCancel(testCtx)
	defer cancel()
	listener := simulationListener(t)
	address := listener.Addr().String()
	restoreStarted, finishRestore := make(chan struct{}), make(chan struct{})
	var commands []string
	proxy := proxySession{
		owner: "fixture",
		command: func(_ context.Context, args ...string) (proxyResult, error) {
			commands = append(commands, args[0])
			switch args[0] {
			case "apply":
				return proxyResult{Status: "applied", Pending: true, Port: listener.Addr().(*net.TCPAddr).Port}, nil
			case "restore":
				close(restoreStarted)
				select {
				case <-finishRestore:
					return proxyResult{Status: "restored"}, nil
				case <-testCtx.Done():
					return proxyResult{}, testCtx.Err()
				}
			default:
				return proxyResult{}, errors.New("unexpected proxy operation")
			}
		},
	}
	restart, replacement := make(chan struct{}), make(chan struct{})
	events := make(chan sessionEvent, 8)
	stopped := make(chan error, 1)
	go func() {
		stopped <- serveSystemProxy(ctx, &proxy, listener.Addr().(*net.TCPAddr).Port,
			func(e sessionEvent) { events <- e },
			func(ctx context.Context, update func(socksSwitchEvent), restore func() error) error {
				options := socksHandoffOptions{
					beforeClose: restore,
					launch: func(ctx context.Context, _ runOptions, p profile, emit func(sessionEvent, *socksRoute)) error {
						return simulateBackend(ctx, p, nil, func(status sessionEvent, route *socksRoute) {
							if status.State != online {
								return
							}
							emit(status, route)
							select {
							case <-ctx.Done():
								return
							case <-restart:
							}
							emit(sessionEvent{State: recovering}, nil)
							select {
							case <-ctx.Done():
								return
							case <-replacement:
							}
							stale := *route
							stale.verifyConnection = func(uint64) bool { return false }
							emit(status, &stale)
							emit(sessionEvent{checking, "fixture fresh verification pending"}, nil)
							emit(status, route)
						})
					},
				}
				return serveSOCKSHandoff(ctx, runOptions{systemProxy: true}, profile{ID: "de", Name: "DE"}, nil, listener, options, update)
			})
	}()
	if e := awaitSimulation(t, testCtx, events); e.State != online {
		t.Fatalf("expected initial traffic verification: %+v", e)
	}
	close(restart)
	if e := awaitSimulation(t, testCtx, events); e.State != recovering {
		t.Fatalf("expected recovering status: %+v", e)
	}
	// The listener still owns the public port with no backend to forward to.
	conn, err := net.DialTimeout("tcp4", address, localSOCKSTimeout)
	if err != nil {
		t.Fatalf("lost the public SOCKS listener during recovery: %v", err)
	}
	conn.Close()
	close(replacement)
	if e := awaitSimulation(t, testCtx, events); e.State != checking {
		t.Fatalf("accepted obsolete traffic verification: %+v", e)
	}
	if e := awaitSimulation(t, testCtx, events); e.State != online {
		t.Fatalf("expected traffic verification after restart: %+v", e)
	}

	cancel()
	awaitSimulation(t, testCtx, restoreStarted)
	client := simulationSOCKSClient(t, address)
	simulationExchange(t, client, "DE")
	client.Close()
	close(finishRestore)
	if err := awaitSimulation(t, testCtx, stopped); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(commands, []string{"apply", "restore"}) {
		t.Fatalf("unexpected proxy calls: %v", commands)
	}
	if conn, err := net.DialTimeout("tcp4", address, localSOCKSTimeout); err == nil {
		conn.Close()
		t.Fatal("public SOCKS listener is still open after shutdown")
	}
}

func TestSystemProxyRejectsUnconfirmedEndpoint(t *testing.T) {
	var restored bool
	proxy := proxySession{owner: "owner", command: func(_ context.Context, args ...string) (proxyResult, error) {
		switch args[0] {
		case "apply":
			return proxyResult{Status: "applied", Pending: true, Port: 9999}, nil
		case "restore":
			restored = true
			return proxyResult{Status: "restored"}, nil
		default:
			t.Fatal("unexpected proxy operation")
		}
		return proxyResult{}, nil
	}}
	err := serveSystemProxy(t.Context(), &proxy, 11080, func(sessionEvent) { t.Fatal("unconfirmed proxy reported online") },
		func(ctx context.Context, update func(socksSwitchEvent), restore func() error) error {
			update(socksSwitchEvent{status: sessionEvent{State: online}})
			if ctx.Err() == nil {
				t.Fatal("unconfirmed proxy was left running")
			}
			return restore()
		})
	if err == nil || !restored {
		t.Fatal("unconfirmed endpoint must report an error and restore")
	}
}
