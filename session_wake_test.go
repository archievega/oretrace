package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestWakeRecoveryWaitsForLateWiFiAndSurvivesFirstRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var sleep atomic.Int64
		var pathReady atomic.Bool
		pathReady.Store(true)
		var starts atomic.Int32
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return time.Duration(sleep.Load()), true }, func() (networkPath, bool) {
			return networkPath{available: pathReady.Load()}, true
		})
		recovery := &sessionRecovery{monitor: monitor}
		events := make(chan sessionEvent, 16)
		emit := func(event sessionEvent) { events <- event }
		done := make(chan error, 1)
		go func() {
			done <- retrySession(ctx, recovery, emit, func(state *sessionRecovery, stable func()) (bool, error) {
				attempt := starts.Add(1)
				return true, watchSOCKSHealth(ctx, state, func(e sessionEvent, _ uint64) { emit(e) }, stable,
					func(context.Context) error { return nil }, func(context.Context) sessionEvent {
						if attempt == 1 && sleep.Load() == 0 || attempt == 3 {
							return sessionEvent{online, "HTTP 204"}
						}
						return sessionEvent{unreachable, "fixture route stopped responding"}
					})
			})
		}()
		expectHealthState(t, events, online)
		started := time.Now()
		pathReady.Store(false)
		sleep.Store(int64(time.Hour))
		if event := expectHealthState(t, events, checking); event.Detail != "Waiting for a network route" {
			t.Fatalf("unexpected wake status: %+v", event)
		}
		if waited := time.Since(started); waited > connectionPollInterval {
			t.Fatalf("first wake probe took %s", waited)
		}

		time.Sleep(time.Minute)
		if got := starts.Load(); got != 1 {
			t.Fatalf("spent restarts before Wi-Fi had a route: %d attempts", got)
		}
		restoredAt := time.Now()
		pathReady.Store(true)
		expectHealthState(t, events, checking)
		expectHealthState(t, events, checking)
		expectHealthState(t, events, unreachable)
		expectHealthState(t, events, recovering)
		if waited := time.Since(restoredAt); waited < networkSettleInterval+(probeFailureLimit-1)*degradedProbeInterval {
			t.Fatalf("restarted before a new post-route failure streak after %s", waited)
		}
		expectHealthState(t, events, unreachable)
		expectHealthState(t, events, recovering)
		expectHealthState(t, events, online)
		if got := starts.Load(); got != 3 {
			t.Fatalf("expected the second replacement to restore traffic, got %d attempts", got)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestWakeRecoverySurvivesTransientHTTPError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var sleep atomic.Int64
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return time.Duration(sleep.Load()), true }, simulatedAvailablePath)
		recovery := &sessionRecovery{monitor: monitor}
		events := make(chan sessionEvent, 16)
		done := make(chan error, 1)
		go func() {
			probes := 0
			done <- watchSOCKSHealth(ctx, recovery, func(e sessionEvent, _ uint64) { events <- e }, func() {},
				func(context.Context) error { return nil }, func(context.Context) sessionEvent {
					probes++
					switch probes {
					case 1:
						return sessionEvent{online, "HTTP 204"}
					case 2:
						return sessionEvent{degraded, "HTTP 503"}
					default:
						return sessionEvent{unreachable, "fixture transport failure"}
					}
				})
		}()
		expectHealthState(t, events, online)
		sleep.Store(int64(time.Hour))
		expectHealthState(t, events, checking)
		if event := expectHealthState(t, events, degraded); event.Detail != "HTTP 503" {
			t.Fatalf("unexpected probe result: %+v", event)
		}
		expectHealthState(t, events, checking)
		expectHealthState(t, events, unreachable)
		select {
		case err := <-done:
			if !errors.Is(err, errReconnectTransport) {
				t.Fatalf("expected transport-based wake restart, got %v", err)
			}
		case <-time.After(time.Minute):
			t.Fatal("temporary HTTP 503 suppressed wake recovery")
		}
	})
}

func TestWakeRecoveryDiscardsInFlightProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		wakes := make(chan struct{}, 1)
		events := make(chan sessionEvent, 8)
		probeStarted := make(chan struct{})
		var probes int
		done := make(chan error, 1)
		go func() {
			done <- watchSOCKSHealth(ctx, &sessionRecovery{monitor: connectionMonitor{events: wakes, sample: func() connectionSnapshot {
				return connectionSnapshot{pathAvailable: true, pathReadable: true, valid: true}
			}}}, func(event sessionEvent, _ uint64) { events <- event }, func() {},
				func(context.Context) error { return nil }, func(ctx context.Context) sessionEvent {
					probes++
					if probes == 2 {
						close(probeStarted)
						<-ctx.Done()
						return sessionEvent{unreachable, "discard this result"}
					}
					return sessionEvent{online, "HTTP 204"}
				})
		}()
		expectHealthState(t, events, online)
		<-probeStarted
		wakes <- struct{}{}
		expectHealthState(t, events, checking)
		expectHealthState(t, events, online)
		cancel()
		<-done
	})
}

func TestWakeRecoveryChecksLocalWhenHTTPDisabled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wakes := make(chan struct{}, 1)
		wakes <- struct{}{}
		broken := errors.New("fixture SOCKS listener is unresponsive")
		start := time.Now()
		err := watchSOCKSHealth(t.Context(), &sessionRecovery{monitor: connectionMonitor{events: wakes, sample: func() connectionSnapshot {
			return connectionSnapshot{pathAvailable: true, pathReadable: true, valid: true}
		}}}, func(event sessionEvent, _ uint64) {
			t.Fatalf("unexpected HTTP status: %+v", event)
		}, func() {}, func(context.Context) error { return broken }, nil)
		if !errors.Is(err, broken) || time.Since(start) != 0 {
			t.Fatalf("wake did not trigger an immediate local check: %v after %v", err, time.Since(start))
		}
	})
}

func expectHealthState(t *testing.T, events <-chan sessionEvent, expected sessionState) sessionEvent {
	t.Helper()
	select {
	case event := <-events:
		if event.State != expected {
			t.Fatalf("got %+v, expected %s", event, expected)
		}
		return event
	case <-time.After(2 * healthyProbeInterval):
		t.Fatalf("timed out waiting for %s", expected)
		return sessionEvent{}
	}
}

func TestWakeRecoverySamplesBeforeAcceptingProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var sleep atomic.Int64
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return time.Duration(sleep.Load()), true }, simulatedAvailablePath)
		result := runTrafficProbe(ctx, monitor, monitor.sample(), func(context.Context) sessionEvent {
			sleep.Store(int64(time.Minute))
			return sessionEvent{online, "stale HTTP 204"}
		})
		if !result.interrupted {
			t.Fatal("accepted a response from before wake")
		}
	})
}

func TestWakeRecoveryKeepsCheckingAfterRestartBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var sleep atomic.Int64
		var trafficRestored atomic.Bool
		var starts atomic.Int32
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return time.Duration(sleep.Load()), true }, simulatedAvailablePath)
		state := &sessionRecovery{monitor: monitor}
		events := make(chan sessionEvent, 16)
		emit := func(event sessionEvent) { events <- event }
		done := make(chan error, 1)
		go func() {
			done <- retrySession(ctx, state, emit, func(state *sessionRecovery, stable func()) (bool, error) {
				starts.Add(1)
				return true, watchSOCKSHealth(ctx, state, func(e sessionEvent, _ uint64) { emit(e) }, stable,
					func(context.Context) error { return nil }, func(context.Context) sessionEvent {
						if sleep.Load() == 0 || trafficRestored.Load() {
							return sessionEvent{online, "HTTP 204"}
						}
						return sessionEvent{unreachable, "fixture transport failure"}
					})
			})
		}()
		expectHealthState(t, events, online)
		sleep.Store(int64(time.Hour))
		expectHealthState(t, events, checking)
		expectHealthState(t, events, checking)
		expectHealthState(t, events, unreachable)
		for range restartDelays {
			expectHealthState(t, events, recovering)
			expectHealthState(t, events, unreachable)
		}
		time.Sleep(time.Minute)
		if got := starts.Load(); int(got) != 1+len(restartDelays) {
			t.Fatalf("exceeded restart budget: %d attempts", got)
		}
		trafficRestored.Store(true)
		expectHealthState(t, events, online)
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func simulatedAvailablePath() (networkPath, bool) {
	return networkPath{available: true}, true
}

func TestNetworkRecoveryWiFiToHotspotWithDelayedDNS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var path atomic.Value
		path.Store(networkPath{key: "wifi", available: true})
		var dnsReady atomic.Bool
		var starts, probes atomic.Int32
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return 0, true }, func() (networkPath, bool) {
			return path.Load().(networkPath), true
		})
		recovery := &sessionRecovery{monitor: monitor}
		events := make(chan sessionEvent, 16)
		emit := func(event sessionEvent) { events <- event }
		done := make(chan error, 1)
		go func() {
			done <- retrySession(ctx, recovery, emit, func(state *sessionRecovery, stable func()) (bool, error) {
				starts.Add(1)
				return true, watchSOCKSHealth(ctx, state, func(e sessionEvent, _ uint64) { emit(e) }, stable,
					func(context.Context) error { return nil }, func(context.Context) sessionEvent {
						probes.Add(1)
						if path.Load().(networkPath).key == "wifi" || dnsReady.Load() {
							return sessionEvent{online, "HTTP 204"}
						}
						return sessionEvent{unreachable, "fixture DNS timeout"}
					})
			})
		}()
		expectHealthState(t, events, online)
		path.Store(networkPath{})
		if event := expectHealthState(t, events, checking); event.Detail != "Waiting for a network route" {
			t.Fatalf("unexpected offline status: %+v", event)
		}
		time.Sleep(healthyProbeInterval)
		if got := probes.Load(); got < 2 || got > 4 {
			t.Fatalf("expected low-cadence fallback checks without a default route, got %d probes", got)
		}
		if got := starts.Load(); got != 1 {
			t.Fatalf("started %d cores while no default route existed", got)
		}

		hotspotAt := time.Now()
		path.Store(networkPath{key: "hotspot", available: true})
		expectHealthState(t, events, checking)
		if event := expectHealthState(t, events, checking); event.Detail != "Waiting for traffic on the new network" {
			t.Fatalf("DNS delay was handled as a permanent failure: %+v", event)
		}
		if waited := time.Since(hotspotAt); waited > connectionPollInterval {
			t.Fatalf("first hotspot probe took %s", waited)
		}
		time.Sleep(2 * degradedProbeInterval)
		if got := starts.Load(); got != 1 {
			t.Fatalf("restarted before hotspot DNS recovered: %d attempts", got)
		}
		if got := probes.Load(); got < 3 {
			t.Fatalf("expected probes while hotspot DNS was unavailable: %d", got)
		}

		dnsReady.Store(true)
		readyAt := time.Now()
		expectHealthState(t, events, online)
		if waited := time.Since(readyAt); waited > degradedProbeInterval {
			t.Fatalf("healthy DNS took %s to be reflected in the session", waited)
		}
		if got := starts.Load(); got != 1 {
			t.Fatalf("did not preserve the original core: %d attempts", got)
		}
		if monitor.sample().wakes != 0 {
			t.Fatal("the test must recover without a sleep event")
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestConnectionMonitorRejectsVerificationFromPreviousPath(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var path atomic.Value
		path.Store(networkPath{key: "wifi", available: true})
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return 0, true }, func() (networkPath, bool) {
			return path.Load().(networkPath), true
		})
		wifi := monitor.sample()
		path.Store(networkPath{key: "hotspot", available: true})
		if monitor.verify(wifi.generation) {
			t.Fatal("accepted GET from the previous network")
		}
		if !monitor.verify(monitor.sample().generation) {
			t.Fatal("rejected verification from the current network")
		}
	})
}

func TestNetworkRecoveryRestartsCoreAfterSettling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var hotspot atomic.Bool
		var starts atomic.Int32
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return 0, true }, func() (networkPath, bool) {
			if hotspot.Load() {
				return networkPath{key: "hotspot", available: true}, true
			}
			return networkPath{key: "wifi", available: true}, true
		})
		events := make(chan sessionEvent, 16)
		emit := func(event sessionEvent) { events <- event }
		done := make(chan error, 1)
		go func() {
			done <- retrySession(ctx, &sessionRecovery{monitor: monitor}, emit,
				func(recovery *sessionRecovery, stable func()) (bool, error) {
					attempt := starts.Add(1)
					return true, watchSOCKSHealth(ctx, recovery, func(e sessionEvent, _ uint64) { emit(e) }, stable,
						func(context.Context) error { return nil }, func(context.Context) sessionEvent {
							if !hotspot.Load() || attempt > 1 {
								return sessionEvent{online, "HTTP 204"}
							}
							return sessionEvent{unreachable, "fixture stale transport"}
						})
				})
		}()
		expectHealthState(t, events, online)
		changedAt := time.Now()
		hotspot.Store(true)
		expectHealthState(t, events, checking)
		expectHealthState(t, events, checking)
		expectHealthState(t, events, unreachable)
		expectHealthState(t, events, recovering)
		if waited := time.Since(changedAt); waited < networkSettleInterval+(probeFailureLimit-1)*degradedProbeInterval {
			t.Fatalf("restarted before a new post-settling failure streak after %s", waited)
		}
		expectHealthState(t, events, online)
		if got := starts.Load(); got != 2 {
			t.Fatalf("wanted one core replacement, got %d attempts", got)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestConnectionMonitorKeepsHTTPHealthWhenPathReadFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var readable atomic.Bool
		readable.Store(true)
		monitor := watchConnection(ctx, func() (time.Duration, bool) { return 0, true }, func() (networkPath, bool) {
			return networkPath{key: "wifi", available: true}, readable.Load()
		})
		readable.Store(false)
		result := runTrafficProbe(ctx, monitor, monitor.sample(), func(context.Context) sessionEvent {
			return sessionEvent{online, "HTTP 204"}
		})
		if result.event.State != online {
			t.Fatalf("route read failure hid a healthy HTTP result: %+v", result)
		}
		if monitor.verify(result.generation) {
			t.Fatal("promoted a candidate without a readable current path")
		}
	})
}
