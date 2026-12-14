package main

import (
	"context"
	"sync"
	"time"
)

const connectionPollInterval = time.Second
const minDetectedSleep = 500 * time.Millisecond

type networkPath struct {
	key        string
	available  bool
	ipv4, ipv6 int
}

type connectionSnapshot struct {
	generation, wakes, paths uint64
	pathAvailable            bool
	pathReadable             bool
	valid                    bool
	path                     networkPath
}

type connectionMonitor struct {
	events <-chan struct{}
	hints  <-chan time.Time
	sample func() connectionSnapshot
	verify func(uint64) bool
}

func watchConnection(ctx context.Context, sleepTime func() (time.Duration, bool), readPath func() (networkPath, bool)) connectionMonitor {
	return watchConnectionSignals(ctx, sleepTime, readPath, nil)
}

func watchConnectionSignals(ctx context.Context, sleepTime func() (time.Duration, bool), readPath func() (networkPath, bool), signals <-chan struct{}) connectionMonitor {
	changes := make(chan struct{}, 1)
	hints := make(chan time.Time, 1)
	var mu sync.Mutex
	var state connectionSnapshot
	var previousSleep time.Duration
	var previousPath networkPath
	var sleepKnown, pathKnown bool
	notify := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	sample := func() connectionSnapshot {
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
			state.wakes++
		}
		if pathChanged {
			state.paths++
		}
		if woke || pathChanged {
			state.generation++
			notify()
		}
		// If route inspection fails, continue using actual traffic checks.
		state.pathAvailable = !pathValid || path.available
		state.pathReadable = pathValid
		state.path = path
		state.valid = sleepValid
		return state
	}

	sample()
	go func() {
		ticker := time.NewTicker(connectionPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-signals:
				// A burst of OS notifications may describe the same change.
				// Only the sampled clock and path can invalidate a GET.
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
	return connectionMonitor{events: changes, hints: hints, sample: sample, verify: func(verifiedAt uint64) bool {
		current := sample()
		if !current.valid || !current.pathReadable {
			// A later successful probe can still resolve the pending switch.
			notify()
		}
		return current.valid && current.pathReadable && current.generation == verifiedAt
	}}
}
