package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"oretrace/internal/netwatch"
	"oretrace/internal/telemetry"
)

var restartDelays = [...]time.Duration{time.Second, 3 * time.Second, 8 * time.Second}

var errReconnectTransport = errors.New("traffic did not recover after wake or network change")

const (
	networkSettleInterval = 15 * time.Second
	fastProbeWindow       = 6 * time.Second
	fastProbeTimeout      = 2500 * time.Millisecond
)

// One recovery episode belongs to the profile session and survives replacement cores.
type sessionRecovery struct {
	metrics          *telemetry.Recorder
	fastReplacement  bool
	requests         <-chan profile
	switchProfile    func(context.Context, profile) (sessionEvent, error)
	activate         func(profile, profile)
	monitor          netwatch.Monitor
	wakes            uint64
	paths            uint64
	inRecovery       bool
	routeTries       int
	settleUntil      time.Time
	fastUntil        time.Time
	retryDelay       time.Duration
	verified         bool
	afterWake        bool
	timing           resumeStep
	stalls           int
	journal          *resumeJournal
	refreshEndpoints func(context.Context, netwatch.Path) (apply func())
	nextRefresh      time.Time
	endpointChanged  bool
}

// Keep the current core alive during lookup. Once ordinary retries are spent,
// only an actual address change can justify another replacement.
func (r *sessionRecovery) shouldRestart(ctx context.Context, generation uint64) bool {
	if !r.inRecovery {
		return false
	}
	latest := r.monitor.Sample()
	if !latest.PathReadable || !latest.PathAvailable || latest.Generation != generation {
		return false
	}
	if r.refreshEndpoints != nil && (r.routeTries > 0 || !time.Now().Before(r.nextRefresh)) {
		apply := r.refreshEndpoints(ctx, latest.Path)
		if ctx.Err() != nil || !r.monitor.Verify(generation) {
			return false
		}
		r.nextRefresh = time.Now().Add(time.Minute)
		if apply != nil {
			apply()
			r.journal.record("new endpoint")
			r.endpointChanged = true
			r.routeTries = max(1, r.routeTries)
		}
	}
	return r.routeTries > 0
}

func (r *sessionRecovery) onChange(current netwatch.Snapshot) string {
	woke, pathChanged := current.Wakes != r.wakes, current.Paths != r.paths
	r.wakes, r.paths = current.Wakes, current.Paths
	r.stalls = 0
	if woke {
		r.afterWake = r.verified
	}
	if (woke || pathChanged) && !r.inRecovery {
		r.inRecovery = true
		r.routeTries = len(restartDelays)
	}
	if woke || pathChanged {
		now := time.Now()
		r.fastUntil = now.Add(fastProbeWindow)
		r.settleUntil = now.Add(networkSettleInterval)
		r.retryDelay = 250 * time.Millisecond
		r.journal.change(now, woke, current)
		r.metrics.Change(now, woke, current)
	}
	switch {
	case !current.PathAvailable:
		return "Waiting for a network route"
	case pathChanged:
		return "Verifying traffic on the new network"
	case woke:
		return "Verifying traffic after wake"
	default:
		return "Verifying traffic"
	}
}

func (r *sessionRecovery) recovered() {
	r.inRecovery, r.afterWake = false, false
	r.routeTries, r.stalls = 0, 0
	r.settleUntil, r.fastUntil = time.Time{}, time.Time{}
}

func (r *sessionRecovery) retryInterval() time.Duration {
	if !time.Now().Before(r.settleUntil) {
		return degradedProbeInterval
	}
	delay := r.retryDelay
	r.retryDelay = min(delay*2, time.Second)
	return delay
}

// Cancel a pending switch on wake or path change, including the DNS lookup.
// The health loop remains the only writer and resumes after rollback.
func (r *sessionRecovery) switchOnCurrentPath(ctx context.Context, target profile) (sessionEvent, bool, error) {
	check, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		select {
		case <-r.monitor.Events:
			cancel()
			done <- true
		case <-check.Done():
			done <- false
		}
	}()
	event, err := r.switchProfile(check, target)
	cancel()
	return event, <-done, err
}

func (r *sessionRecovery) probe(ctx context.Context, before netwatch.Snapshot, check healthProbe, start time.Time) probedTraffic {
	// Do not lose the third short check to a small scheduling or disk delay.
	confirming := r.stalls == probeFailureLimit-1 && start.Before(r.fastUntil.Add(time.Second))
	short := start.Before(r.fastUntil) || confirming
	if short {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, fastProbeTimeout)
		defer cancel()
	}
	r.timing = resumeStep{}
	sample := runTrafficProbe(ctx, r.monitor, before, check)
	sample.short = short
	// Only accelerate the first replacement of a previously working TUN.
	// A single short timeout cannot tell a stuck transport from slow Wi-Fi.
	if r.afterWake && r.routeTries == len(restartDelays) && before.Valid &&
		before.PathReadable && before.PathAvailable && !sample.interrupted &&
		sample.event.State == unreachable && sample.event.Detail == tunTimeout &&
		ctx.Err() == context.DeadlineExceeded && r.timing.fastDNS && !r.timing.connectionReady {
		r.stalls++
	} else {
		r.stalls = 0
	}
	if ctx.Err() != context.Canceled {
		r.metrics.Probe(probeOutcome(sample), time.Since(start))
	}
	if r.inRecovery && r.journal != nil {
		r.journal.pending = r.timing
		r.journal.probed(start, sample)
	}
	return sample
}

func superviseRecovery(ctx context.Context, emit func(sessionEvent), attempt func(*sessionRecovery, func()) (bool, error)) error {
	monitorCtx, stopMonitor := context.WithCancel(ctx)
	defer stopMonitor()
	signals, unsubscribe := netwatch.Subscribe()
	defer unsubscribe()
	recovery := &sessionRecovery{monitor: netwatch.WatchSystem(monitorCtx, signals)}
	return retrySession(ctx, recovery, emit, attempt)
}

func retrySession(ctx context.Context, state *sessionRecovery, emit func(sessionEvent), attempt func(*sessionRecovery, func()) (bool, error)) error {
	restarts := 0
	for ctx.Err() == nil {
		retry, err := attempt(state, func() { restarts = 0 })
		transportRestart := errors.Is(err, errReconnectTransport)
		state.fastReplacement = transportRestart && state.stalls >= probeFailureLimit
		state.afterWake, state.stalls = false, 0
		if ctx.Err() != nil {
			break
		}
		if !retry {
			return err
		}
		attemptIndex := restarts
		if transportRestart {
			attemptIndex = len(restartDelays) - state.routeTries
		}
		if attemptIndex >= len(restartDelays) {
			return fmt.Errorf("reconnect attempts exhausted: %w", err)
		}

		state.metrics.Retry()
		delay := restartDelays[attemptIndex]
		if transportRestart && state.endpointChanged {
			// A backoff for a previously failing address need not hold up
			// a fresh one. The session restart budget still applies.
			delay = 250 * time.Millisecond
			state.endpointChanged = false
		}
		emit(sessionEvent{recovering, fmt.Sprintf("%s · retry %d/%d in %s", err, attemptIndex+1, len(restartDelays), delay)})
		if !waitForRetry(ctx, delay) {
			break
		}
		if transportRestart {
			if !state.waitForRoute(ctx, emit) {
				break
			}
			state.routeTries--
			state.journal.record("restart")
		} else {
			restarts++
		}
	}
	return nil
}

func waitForRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func (r *sessionRecovery) waitForRoute(ctx context.Context, emit func(sessionEvent)) bool {
	snapshot := r.monitor.Sample()
	if snapshot.PathReadable && snapshot.PathAvailable {
		return ctx.Err() == nil
	}
	emit(sessionEvent{recovering, "Waiting for a network route before restarting Xray"})
	for !snapshot.PathReadable || !snapshot.PathAvailable {
		select {
		case <-ctx.Done():
			return false
		case <-r.monitor.Events:
		case <-time.After(netwatch.PollInterval):
		}
		snapshot = r.monitor.Sample()
		r.onChange(snapshot)
	}
	return ctx.Err() == nil
}
