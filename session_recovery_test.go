package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"oretrace/internal/netwatch"
)

type recoverySimulation struct {
	path         atomic.Value
	pathReadable atomic.Bool
	dnsReady     atomic.Bool
	starts       atomic.Int32
	events       chan sessionEvent
}

func startRecoverySimulation(t *testing.T, ctx context.Context) *recoverySimulation {
	t.Helper()
	s := &recoverySimulation{events: make(chan sessionEvent, 64)}
	s.path.Store(netwatch.Path{Key: "wifi", Available: true})
	s.dnsReady.Store(true)
	s.pathReadable.Store(true)
	monitor := netwatch.Watch(ctx, func() (time.Duration, bool) { return 0, true }, func() (netwatch.Path, bool) {
		return s.path.Load().(netwatch.Path), s.pathReadable.Load()
	})
	emit := func(e sessionEvent) { s.events <- e }
	go func() {
		_ = retrySession(ctx, &sessionRecovery{monitor: monitor}, emit,
			func(state *sessionRecovery, stable func()) (bool, error) {
				s.starts.Add(1)
				return true, watchSOCKSHealth(ctx, state, func(e sessionEvent, _ uint64) { emit(e) }, stable,
					func(context.Context) error { return nil }, func(context.Context) sessionEvent {
						if s.dnsReady.Load() {
							return sessionEvent{online, "fixture HTTP 204"}
						}
						return sessionEvent{unreachable, "fixture DNS unavailable"}
					})
			})
	}()
	s.waitFor(t, online)
	return s
}

func (s *recoverySimulation) waitFor(t *testing.T, state sessionState) sessionEvent {
	t.Helper()
	timeout := time.NewTimer(time.Minute)
	defer timeout.Stop()
	for {
		select {
		case event := <-s.events:
			if event.State == state {
				return event
			}
		case <-timeout.C:
			t.Fatalf("no %s status", state)
			return sessionEvent{}
		}
	}
}

func TestRecoveryFlapsKeepOneRestartBudgetUntilHTTPRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := startRecoverySimulation(t, ctx)
		s.dnsReady.Store(false)
		for _, path := range []string{"hotspot", "wifi", "hotspot", "wifi", "hotspot"} {
			s.path.Store(netwatch.Path{})
			time.Sleep(2 * netwatch.PollInterval)
			s.path.Store(netwatch.Path{Key: path, Available: true})
			time.Sleep(networkSettleInterval + 3*degradedProbeInterval + netwatch.PollInterval)
		}
		if got := s.starts.Load() - 1; int(got) != len(restartDelays) {
			t.Fatalf("restarted %d times without a successful GET", got)
		}
		s.dnsReady.Store(true)
		recoveredAt := time.Now()
		s.waitFor(t, online)
		if delay := time.Since(recoveredAt); delay > degradedProbeInterval {
			t.Fatalf("took %s to notice DNS recovery after the restart budget ran out", delay)
		}

		s.dnsReady.Store(false)
		s.path.Store(netwatch.Path{Key: "wifi", Available: true})
		event := s.waitFor(t, recovering)
		if !strings.Contains(event.Detail, "retry 1/3") {
			t.Fatalf("a successful GET did not rearm the next recovery: %+v", event)
		}
	})
}

func TestRecoveryDefersReplacementWhenRouteDisappearsDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s := startRecoverySimulation(t, ctx)
		s.dnsReady.Store(false)
		s.path.Store(netwatch.Path{Key: "hotspot", Available: true})
		s.waitFor(t, recovering)
		s.path.Store(netwatch.Path{})
		time.Sleep(2 * time.Second)
		s.pathReadable.Store(false)
		time.Sleep(20 * time.Second)
		if got := s.starts.Load(); got != 1 {
			t.Fatalf("started the replacement while the route was absent or unreadable: %d attempts", got)
		}
		s.dnsReady.Store(true)
		s.path.Store(netwatch.Path{Key: "hotspot", Available: true})
		s.pathReadable.Store(true)
		s.waitFor(t, online)
		if got := s.starts.Load(); got != 2 {
			t.Fatalf("expected one replacement after the route returned, got %d attempts", got)
		}
	})
}

func TestRecoveryCanVerifyHTTPWithoutADefaultRoute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		monitor := netwatch.Watch(ctx, func() (time.Duration, bool) { return 0, true }, func() (netwatch.Path, bool) {
			return netwatch.Path{}, true
		})
		events := make(chan sessionEvent, 4)
		go func() {
			_ = watchSOCKSHealth(ctx, &sessionRecovery{monitor: monitor}, func(e sessionEvent, _ uint64) { events <- e },
				func() {}, func(context.Context) error { return nil },
				func(context.Context) sessionEvent { return sessionEvent{online, "fixture on-link HTTP 204"} })
		}()
		expectHealthState(t, events, online)
	})
}
