package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"oretrace/internal/netwatch"
)

func TestWakeReplayStalledTransport(t *testing.T) {
	for _, tc := range []struct {
		name       string
		timing     resumeStep
		jitter     time.Duration
		thirdReady bool
		want       time.Duration
	}{
		{"fast DNS", resumeStep{DNSMS: 3, fastDNS: true}, 0, false, 14280 * time.Millisecond},
		{"scheduling delay", resumeStep{fastDNS: true}, 400 * time.Millisecond, false, 14680 * time.Millisecond},
		{"TLS recovered on delayed third check", resumeStep{fastDNS: true}, 400 * time.Millisecond, true, 23680 * time.Millisecond},
		{"slow DNS", resumeStep{DNSMS: 1237}, 0, false, 23280 * time.Millisecond},
		{"TLS ready", resumeStep{fastDNS: true, connectionReady: true}, 0, false, 23280 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				start := time.Now()
				path := netwatch.Snapshot{Wakes: 1, WakeKind: netwatch.WakeDark, Valid: true, PathReadable: true}
				state := &sessionRecovery{verified: true, journal: &resumeJournal{}, monitor: netwatch.Monitor{Sample: func() netwatch.Snapshot { return path }}}
				state.onChange(path)
				time.Sleep(4749 * time.Millisecond)
				path.Generation, path.Paths, path.PathAvailable = 1, 1, true
				state.onChange(path)
				time.Sleep(tc.jitter)
				attempts, checks := 0, 0
				err := retrySession(ctx, state, func(sessionEvent) {}, func(r *sessionRecovery, stable func()) (bool, error) {
					attempts++
					if attempts > 2 {
						t.Fatal("multiple replacements")
					}
					if attempts == 2 {
						if r.fastReplacement != (tc.want < 20*time.Second) {
							t.Fatalf("incorrect fast restart tag, %v", r.fastReplacement)
						}
						time.Sleep(110 * time.Millisecond)
					}
					return true, watchSOCKSHealth(ctx, r, func(e sessionEvent, _ uint64) {
						if e.State == online {
							stop()
						}
					}, stable, func(context.Context) error { return nil }, func(ctx context.Context) sessionEvent {
						checks++
						if attempts == 2 {
							time.Sleep(171 * time.Millisecond)
							return sessionEvent{online, "171 ms"}
						}
						check, cancel := context.WithTimeout(ctx, probeTimeout)
						defer cancel()
						<-check.Done()
						r.timing = tc.timing
						if tc.thirdReady && checks == 3 {
							r.timing.connectionReady = true
						}
						return sessionEvent{unreachable, tunTimeout}
					})
				})
				t.Logf("verified at %s, %d GETs, %d replacement", time.Since(start), checks, attempts-1)
				if err != nil || attempts != 2 || state.journal.lastEvent() != "verified" || time.Since(start) != tc.want {
					t.Fatalf("replay: %v %+v", err, state.journal.episodes)
				}
			})
		})
	}
}
