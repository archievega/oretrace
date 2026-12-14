package main

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/url"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"oretrace/internal/library"
	"oretrace/internal/netwatch"
)

// Stage only changes the private SOCKS inbound. Commit atomically changes
// new flows. Keep the old handlers until a fresh GET through utun succeeds.
func switchTUN(ctx context.Context, monitor netwatch.Monitor, control coreControl,
	build func(context.Context) (coreChange, error), test func(context.Context) error,
	verify func(context.Context) sessionEvent) (sessionEvent, error) {
	before := monitor.Sample()
	if !before.Valid || !before.PathReadable || !before.PathAvailable {
		return sessionEvent{}, nil
	}
	valid := func() bool { return ctx.Err() == nil && monitor.Verify(before.Generation) }
	plan, err := build(ctx)
	if err != nil || !valid() || !control(plan) {
		return sessionEvent{}, nil
	}
	if test(ctx) == nil && valid() && control(coreChange{Action: "commit"}) {
		event := verify(ctx)
		if event.State == online && valid() && control(coreChange{Action: "confirm"}) {
			return event, nil
		}
	}
	if !control(coreChange{Action: "rollback"}) {
		return sessionEvent{}, errors.New("could not restore TUN routing")
	}
	return sessionEvent{}, nil
}

// Port 53 is owned by the active resolver. Check DoH through the isolated
// candidate SOCKS path instead of accepting an answer cached by the old VPN.
func checkCandidateDNS(ctx context.Context, proxy *url.URL) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	transport := probeTransport(ctx, proxy)
	defer transport.CloseIdleConnections()
	if _, err := lookupNode(ctx, transport, "www.gstatic.com", dnsmessage.TypeA); err != nil {
		return errUTUNDNS
	}
	return nil
}

func (r *sessionRecovery) bindSwitch(cfg runOptions, proxy *url.URL, control coreControl, emit func(sessionEvent), guardIP net.IP) {
	r.switchProfile = func(ctx context.Context, request profile) (sessionEvent, error) {
		timing := &tunStartup{started: time.Now()}
		outcome := "kept current"
		defer func() {
			timing.Total = time.Since(timing.started).Milliseconds()
			r.metrics.Switch(outcome == "verified", time.Since(timing.started))
			saveTunRecord(r.journal.dir, "switch", outcome, timing)
		}()
		var candidate, pinned profile
		build := func(ctx context.Context) (coreChange, error) {
			p, err := library.LoadProfileByID(cfg.profileDir, request.ID)
			if err != nil || p.ID != request.ID {
				return coreChange{}, errors.New("profile changed")
			}
			candidate = p
			pinned, err = prepareUTUNProfile(ctx, p, resolveTunnelEndpoint)
			timing.Resolve = time.Since(timing.started).Milliseconds()
			if err != nil {
				return coreChange{}, err
			}
			timing.pool = pinned.Pool != nil && len(pinned.Pool.Members) > 1
			config, err := tunPlan(pinned, cfg.ProbeURL, "", 0, nil, rand.Text(), cfg.split)
			return coreChange{Action: "stage", Config: config}, err
		}
		test := func(ctx context.Context) error {
			timing.Core = time.Since(timing.started).Milliseconds() - timing.Resolve
			return parallelPreflight(ctx, func(c context.Context) httpProbeResult { return probeHTTP(c, proxy, cfg.ProbeURL) },
				func(c context.Context) error { return checkCandidateDNS(c, proxy) }, func(sessionEvent) {}, timing)
		}
		verify := func(ctx context.Context) sessionEvent {
			start := time.Now()
			e := probeUTUN(ctx, cfg.ProbeURL, nil, guardIP)
			timing.Verify = time.Since(start).Milliseconds()
			return e
		}
		event, err := switchTUN(ctx, r.monitor, control, build, test, verify)
		if event.State == online {
			r.activate(candidate, pinned)
			outcome = "verified"
			emit(sessionEvent{tunSwitched, request.ID})
		} else {
			emit(sessionEvent{tunSwitchFailed, request.ID})
		}
		return event, err
	}
}
