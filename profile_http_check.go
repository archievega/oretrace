package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"oretrace/internal/library"
)

type profile = library.Profile

const (
	httpCheckWorkers   = 8
	httpCheckChunkSize = 48
	httpCheckPending   = "…"
)

var errCheckListener = errors.New("could not reserve a private HTTP-check listener")

type profileHTTPCheck struct {
	id, label, detail string
	ok                bool
	milliseconds      int64
}

type httpCheckRoute struct {
	id    string
	proxy *url.URL
}

func runProfileHTTPChecks(ctx context.Context, cfg settings, profiles []profile, emit func(profileHTTPCheck)) {
	batch := httpProbeBatch{slots: make(chan struct{}, httpCheckWorkers), probe: probeHTTP}
	runCheckChunks(ctx, profiles, func(chunk []profile) {
		batch.checkProfileChunk(ctx, cfg, chunk, emit)
	})
}

// Overlap the tail of a slow chunk with the next core, while limiting both
// the number of Xray processes and the total concurrent GETs.
func runCheckChunks(ctx context.Context, profiles []profile, check func([]profile)) {
	cores := make(chan struct{}, 2)
	var workers sync.WaitGroup
	defer workers.Wait()
	for chunk := range slices.Chunk(profiles, httpCheckChunkSize) {
		select {
		case <-ctx.Done():
			return
		case cores <- struct{}{}:
		}
		workers.Go(func() {
			defer func() { <-cores }()
			check(chunk)
		})
	}
}

type httpProbeBatch struct {
	start sync.Mutex
	slots chan struct{}
	probe func(context.Context, *url.URL, string) httpProbeResult
}

func (b *httpProbeBatch) checkProfileChunk(ctx context.Context, cfg settings, profiles []profile, emit func(profileHTTPCheck)) {
	// Listener reservations are released just before Xray binds. Avoid
	// handing the same ports to the second core during that window.
	b.start.Lock()
	unlock := sync.OnceFunc(b.start.Unlock)
	if ctx.Err() != nil {
		unlock()
		return
	}
	config, routes, err := httpCheckConfig(profiles)
	if err == nil {
		_, err = runCoreAttempt(ctx, cfg, config, func(coreCtx context.Context) (bool, error) {
			unlock()
			b.probeHTTPRoutes(ctx, coreCtx, cfg.ProbeURL, routes, emit)
			return false, nil
		})
	}
	unlock()
	if err == nil || ctx.Err() != nil {
		return
	}
	// Xray loads a chunk atomically. Isolate a profile that broke startup
	// so it cannot hide the timings of the other profiles.
	sharedFailure := errors.Is(err, errCoreStart) || errors.Is(err, errCoreTimeout) || errors.Is(err, errCheckListener)
	if len(profiles) > 1 && !sharedFailure {
		middle := len(profiles) / 2
		b.checkProfileChunk(ctx, cfg, profiles[:middle], emit)
		b.checkProfileChunk(ctx, cfg, profiles[middle:], emit)
		return
	}
	for _, p := range profiles {
		emit(coreCheckFailure(p.ID, err))
	}
}

func (b *httpProbeBatch) probeHTTPRoutes(ctx, coreCtx context.Context, target string, routes []httpCheckRoute, emit func(profileHTTPCheck)) {
	jobs := make(chan httpCheckRoute, len(routes))
	for _, route := range routes {
		jobs <- route
	}
	close(jobs)

	var workers sync.WaitGroup
	for range min(httpCheckWorkers, len(routes)) {
		workers.Go(func() {
			for route := range jobs {
				select {
				case <-ctx.Done():
					return
				case b.slots <- struct{}{}:
				}
				result := b.probe(coreCtx, route.proxy, target)
				<-b.slots
				if ctx.Err() != nil {
					return
				}
				outcome := httpCheckOutcome(route.id, result)
				if result.status == 0 && !outcome.ok && coreCtx.Err() != nil {
					outcome = coreCheckFailure(route.id, errors.New("Xray stopped during the HTTP check"))
				}
				emit(outcome)
			}
		})
	}
	workers.Wait()
}

func coreCheckFailure(id string, err error) profileHTTPCheck {
	return profileHTTPCheck{id: id, label: "Core", detail: err.Error()}
}

type httpCheckRule struct {
	Type        string    `json:"type"`
	InboundTags [1]string `json:"inboundTag"`
	OutboundTag string    `json:"outboundTag"`
}

func httpCheckConfig(profiles []profile) ([]byte, []httpCheckRoute, error) {
	var config struct {
		Log       map[string]string            `json:"log"`
		Inbounds  []xraySOCKSInbound           `json:"inbounds"`
		Outbounds []map[string]json.RawMessage `json:"outbounds"`
		Routing   struct {
			Rules []httpCheckRule `json:"rules"`
		} `json:"routing"`
	}
	config.Log = map[string]string{"loglevel": "warning"}
	config.Inbounds = make([]xraySOCKSInbound, 0, len(profiles))
	config.Outbounds = make([]map[string]json.RawMessage, 0, len(profiles)+1)
	config.Routing.Rules = make([]httpCheckRule, 0, len(profiles))
	// An unmatched connection must never be measured through another profile.
	config.Outbounds = append(config.Outbounds, map[string]json.RawMessage{
		"protocol": json.RawMessage(`"blackhole"`), "tag": json.RawMessage(`"check-deny"`),
	})
	leases := make([]net.Listener, 0, len(profiles))
	defer func() {
		for _, listener := range leases {
			_ = listener.Close()
		}
	}()
	routes := make([]httpCheckRoute, 0, len(profiles))
	for i, p := range profiles {
		var outbound map[string]json.RawMessage
		if json.Unmarshal(p.CheckOutbound(), &outbound) != nil || len(outbound["protocol"]) == 0 {
			return nil, nil, errors.New("invalid Xray outbound")
		}
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			// A smaller chunk can fit once the deferred cleanup releases these listeners.
			if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) {
				return nil, nil, fmt.Errorf("could not reserve HTTP-check listeners: %w", err)
			}
			return nil, nil, errCheckListener
		}
		leases = append(leases, listener)
		suffix := strconv.Itoa(i)
		inTag, outTag := "check-in-"+suffix, "check-out-"+suffix
		address := listener.Addr().(*net.TCPAddr)
		proxy := privateSOCKSProxy(address)
		inbound := authenticatedSOCKSInbound(address.Port, proxy.User)
		inbound.Tag = inTag
		config.Inbounds = append(config.Inbounds, inbound)
		outbound["tag"] = json.RawMessage(strconv.Quote(outTag))
		config.Outbounds = append(config.Outbounds, outbound)
		config.Routing.Rules = append(config.Routing.Rules, httpCheckRule{
			Type: "field", InboundTags: [1]string{inTag}, OutboundTag: outTag,
		})
		routes = append(routes, httpCheckRoute{id: p.ID, proxy: proxy})
	}
	data, err := json.Marshal(config)
	if err != nil {
		return nil, nil, errors.New("could not build Xray HTTP-check configuration")
	}
	return data, routes, nil
}

func httpCheckOutcome(id string, result httpProbeResult) profileHTTPCheck {
	outcome := profileHTTPCheck{id: id, detail: result.problem}
	switch {
	case result.problem == "":
		outcome.ok = true
		outcome.milliseconds = result.elapsed.Round(time.Millisecond).Milliseconds()
		outcome.label = "<1 ms"
		if result.elapsed >= time.Millisecond {
			outcome.label = fmt.Sprintf("%d ms", outcome.milliseconds)
		}
	case result.status != 0:
		outcome.label = fmt.Sprintf("HTTP %d", result.status)
	case result.timedOut:
		outcome.label = "Timeout"
	default:
		outcome.label = "Failed"
	}
	return outcome
}
