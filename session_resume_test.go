package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"oretrace/internal/netwatch"
)

func TestFastResumeWakeAndLateWiFi(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var sleep atomic.Int64
		var offline, dnsDelayed atomic.Bool
		hints := make(chan struct{}, 1)
		monitor := netwatch.WatchSignals(ctx, func() (time.Duration, bool) {
			return time.Duration(sleep.Load()), true
		}, func() (netwatch.Path, bool) {
			return netwatch.Path{Available: !offline.Load()}, true
		}, hints)
		events := make(chan sessionEvent, 16)
		journal := &resumeJournal{}
		recovery := &sessionRecovery{monitor: monitor, journal: journal}
		go func() {
			_ = watchSOCKSHealth(ctx, recovery, func(e sessionEvent, _ uint64) { events <- e },
				func() {}, func(context.Context) error { return nil }, func(ctx context.Context) sessionEvent {
					if offline.Load() {
						return sessionEvent{unreachable, "offline"}
					}
					if dnsDelayed.Load() {
						return sessionEvent{unreachable, tunDNSFailure}
					}
					time.Sleep(400 * time.Millisecond)
					return sessionEvent{online, "HTTP 204"}
				})
		}()
		expectHealthState(t, events, online)
		start := time.Now()
		offline.Store(true)
		sleep.Store(int64(time.Minute))
		hints <- struct{}{}
		expectHealthState(t, events, checking)
		if time.Since(start) != 0 {
			t.Fatal("wake hint waited for polling")
		}
		time.Sleep(6900 * time.Millisecond)
		dnsDelayed.Store(true)
		offline.Store(false)
		hints <- struct{}{}
		expectHealthState(t, events, checking)
		expectHealthState(t, events, checking)
		time.Sleep(320 * time.Millisecond)
		dnsDelayed.Store(false)
		hints <- struct{}{} // duplicate notification for the same path
		expectHealthState(t, events, online)
		synctest.Wait()
		if got := time.Since(start); got != 8050*time.Millisecond {
			t.Fatalf("unexpected recovery duration %s", got)
		}
		if len(journal.episodes) != 1 || !journal.episodes[0].Wake || journal.lastEvent() != "verified" {
			t.Fatalf("wrong wake journal: %+v", journal.episodes)
		}
		t.Logf("route +6900 ms, DNS ready +7220 ms, verified +%d ms", time.Since(start).Milliseconds())
	})
}

func TestFastResumeLateDNSOnSameRoute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		hints := make(chan struct{}, 1)
		monitor := netwatch.WatchSignals(ctx, func() (time.Duration, bool) { return 0, true }, simulatedAvailablePath, hints)
		recovery := &sessionRecovery{monitor: monitor, inRecovery: true}
		var ready atomic.Bool
		var checks atomic.Int32
		events := make(chan sessionEvent, 8)
		go func() {
			_ = watchSOCKSHealth(ctx, recovery, func(e sessionEvent, _ uint64) { events <- e },
				func() {}, func(context.Context) error { return nil }, func(context.Context) sessionEvent {
					checks.Add(1)
					if ready.Load() {
						return sessionEvent{online, "HTTP 204"}
					}
					return sessionEvent{unreachable, tunDNSFailure}
				})
		}()
		expectHealthState(t, events, unreachable)
		time.Sleep(21 * time.Second)
		ready.Store(true)
		start := time.Now()
		hints <- struct{}{}
		expectHealthState(t, events, online)
		if time.Since(start) != 0 || checks.Load() != 6 {
			t.Fatal("late DNS did not wake the pending GET", time.Since(start), checks.Load())
		}
		for range 10 {
			hints <- struct{}{}
		}
		synctest.Wait()
		if checks.Load() != 6 {
			t.Fatal("duplicate notifications restarted a healthy connection")
		}
	})
}

func TestFastResumeStalledGET(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var sleep atomic.Int64
		hints := make(chan struct{}, 1)
		monitor := netwatch.WatchSignals(ctx, func() (time.Duration, bool) {
			return time.Duration(sleep.Load()), true
		}, simulatedAvailablePath, hints)
		events := make(chan sessionEvent, 16)
		go func() {
			probes := 0
			_ = watchSOCKSHealth(ctx, &sessionRecovery{monitor: monitor}, func(e sessionEvent, _ uint64) { events <- e },
				func() {}, func(context.Context) error { return nil }, func(check context.Context) sessionEvent {
					probes++
					if probes == 2 {
						<-check.Done()
						return sessionEvent{unreachable, tunTimeout}
					}
					return sessionEvent{online, "HTTP 204"}
				})
		}()
		expectHealthState(t, events, online)
		sleep.Store(int64(time.Minute))
		start := time.Now()
		hints <- struct{}{}
		expectHealthState(t, events, checking)
		expectHealthState(t, events, checking)
		expectHealthState(t, events, online)
		if got := time.Since(start); got != fastProbeTimeout+250*time.Millisecond {
			t.Fatalf("stalled GET blocked the next check for %s", got)
		}
	})
}

func TestFastResumeRequiresFullTimeoutBeforeReplacingStuckCore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wake := make(chan struct{}, 1)
		wake <- struct{}{}
		monitor := netwatch.Monitor{Events: wake, Sample: func() netwatch.Snapshot {
			return netwatch.Snapshot{Valid: true, PathAvailable: true, PathReadable: true, Wakes: 1}
		}}
		start := time.Now()
		fullChecks := 0
		err := watchSOCKSHealth(t.Context(), &sessionRecovery{monitor: monitor},
			func(sessionEvent, uint64) {}, func() {}, func(context.Context) error { return nil },
			func(ctx context.Context) sessionEvent {
				check, cancel := context.WithTimeout(ctx, probeTimeout)
				defer cancel()
				since := time.Now()
				<-check.Done()
				if time.Since(since) == probeTimeout {
					fullChecks++
				}
				return sessionEvent{unreachable, tunTimeout}
			})
		if err != errReconnectTransport || fullChecks != 1 || time.Since(start) > 18*time.Second {
			t.Fatalf("after %s and %d full checks: %v", time.Since(start), fullChecks, err)
		}
	})
}

func TestResumeJournalKeepsBoundedPrivateTimings(t *testing.T) {
	j := &resumeJournal{dir: t.TempDir()}
	for range 10 {
		j.change(time.Now(), true, netwatch.Snapshot{PathReadable: true})
		for range 60 {
			j.probed(time.Now(), probedTraffic{event: sessionEvent{unreachable, "private-profile-url"}})
		}
		j.pending.Status = 204
		j.probed(time.Now(), probedTraffic{event: sessionEvent{online, "private-profile-url"}})
	}
	path := filepath.Join(j.dir, resumeFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-profile-url") || len(j.episodes) != 8 || len(j.episodes[0].Steps) != 48 {
		t.Fatal("unbounded or unfiltered recovery journal")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("journal must be private")
	}
	var report strings.Builder
	printLastResume(&report, j.dir)
	if !strings.Contains(report.String(), "HTTP 204") || !strings.Contains(report.String(), "wake") {
		t.Fatal(report.String())
	}
}
