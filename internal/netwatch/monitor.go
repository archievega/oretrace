// Package netwatch observes changes in sleep time and network routes.
package netwatch

import (
	"context"
	"sync"
	"time"
)

const PollInterval = time.Second

type WakeKind string

const (
	WakeUnknown    WakeKind = "unknown"
	WakeDark       WakeKind = "dark"
	WakeForeground WakeKind = "foreground"
	WakeLid        WakeKind = "lid"
)

type Path struct {
	Key        string
	Available  bool
	IPv4, IPv6 int
}

type Snapshot struct {
	Generation, Wakes, Paths uint64
	WakeKind                 WakeKind
	PathAvailable            bool
	PathReadable             bool
	Valid                    bool
	Path                     Path
}

type Monitor struct {
	Events <-chan struct{}
	Hints  <-chan time.Time
	Sample func() Snapshot
	Verify func(uint64) bool
}

func Watch(ctx context.Context, sleepTime func() (time.Duration, bool), readPath func() (Path, bool)) Monitor {
	return WatchSignals(ctx, sleepTime, readPath, nil)
}

func WatchSignals(ctx context.Context, sleepTime func() (time.Duration, bool), readPath func() (Path, bool), signals <-chan struct{}) Monitor {
	return watch(ctx, sleepTime, readPath, signals, nil)
}

// WatchSystem samples native power state only on wake and while waiting
// for a background wake to become interactive.
func WatchSystem(ctx context.Context, signals <-chan struct{}) Monitor {
	return watch(ctx, SleepClock(), NewPathReader(), signals, systemWake)
}

func watch(ctx context.Context, sleepTime func() (time.Duration, bool), readPath func() (Path, bool), signals <-chan struct{}, classify func() WakeKind) Monitor {
	changes := make(chan struct{}, 1)
	hints := make(chan time.Time, 1)
	var mu sync.Mutex
	var state Snapshot
	var retryPowerUntil time.Time
	var previousSleep time.Duration
	var previousPath Path
	var sleepKnown, pathKnown bool
	notify := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	sample := func() Snapshot {
		mu.Lock()
		defer mu.Unlock()
		path, pathValid := readPath()
		asleep, sleepValid := sleepTime()
		woke := sleepValid && sleepKnown && asleep-previousSleep >= minDetectedSleep
		pathChanged := pathValid && pathKnown && path != previousPath
		if sleepValid {
			previousSleep, sleepKnown = asleep, true
		}
		if pathValid {
			previousPath, pathKnown = path, true
		}
		if woke {
			state.WakeKind = WakeUnknown
			if classify != nil {
				state.WakeKind = classify()
				retryPowerUntil = time.Now().Add(3 * time.Second)
			}
		} else if classify != nil && (state.WakeKind == WakeDark || state.WakeKind == WakeUnknown && time.Now().Before(retryPowerUntil)) {
			// SystemWillPowerOn may arrive before the capability flags settle.
			// Verify must resample even within a poll interval, before committing.
			if kind := classify(); kind == WakeDark {
				state.WakeKind = kind
			} else if kind == WakeForeground || kind == WakeLid {
				// Promotion invalidates any GET started in the background.
				woke, state.WakeKind = true, kind
			}
		}
		if woke {
			state.Wakes++
		}
		if pathChanged {
			state.Paths++
		}
		if woke || pathChanged {
			state.Generation++
			notify()
		}
		// If route inspection fails, continue using actual traffic checks.
		state.PathAvailable = !pathValid || path.Available
		state.PathReadable = pathValid
		state.Path = path
		state.Valid = sleepValid
		return state
	}

	sample()
	go func() {
		ticker := time.NewTicker(PollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-signals:
				// A burst of OS notifications may describe the same change.
				// Only observed power and path changes invalidate a GET.
				sample()
				select {
				case hints <- time.Now():
				default:
				}
			case <-ticker.C:
				sample()
			}
		}
	}()
	return Monitor{Events: changes, Hints: hints, Sample: sample, Verify: func(verifiedAt uint64) bool {
		current := sample()
		if !current.Valid || !current.PathReadable {
			// A later successful probe can still resolve the pending switch.
			notify()
		}
		return current.Valid && current.PathReadable && current.Generation == verifiedAt
	}}
}
