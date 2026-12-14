package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

type socksSwitchEvent struct {
	status     sessionEvent
	activated  *profile
	switchDone bool
	note       string
}

type socksBackend struct {
	profile profile
	cancel  context.CancelFunc
}

type socksBackendEvent struct {
	backend *socksBackend
	status  sessionEvent
	route   *socksRoute
}

type runSOCKSBackend func(context.Context, runOptions, profile, func(sessionEvent, *socksRoute)) error

const profileSwitchTimeout = 90 * time.Second

type socksHandoffOptions struct {
	launch           runSOCKSBackend
	candidateTimeout time.Duration
	beforeClose      func() error
}

func runSOCKSHandoff(ctx context.Context, cfg runOptions, p profile, requests <-chan profile, emit func(socksSwitchEvent), beforeClose func() error) error {
	lock, err := lockSOCKSPort(ctx, cfg.SOCKSPort)
	if err != nil {
		return err
	}
	defer lock.Close()
	if !cfg.systemProxy {
		if err := guardPlainSOCKSFromStaleProxy(ctx, cfg); err != nil {
			return err
		}
	}
	address := net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: cfg.SOCKSPort}
	listener, err := net.ListenTCP("tcp4", &address)
	if err != nil {
		return fmt.Errorf("SOCKS5 port unavailable: %s", address.String())
	}
	return serveSOCKSHandoff(ctx, cfg, p, requests, listener, socksHandoffOptions{
		launch: serveXraySOCKSBackend, candidateTimeout: profileSwitchTimeout, beforeClose: beforeClose,
	}, emit)
}

func serveSOCKSHandoff(ctx context.Context, cfg runOptions, p profile, requests <-chan profile, listener *net.TCPListener, options socksHandoffOptions, emit func(socksSwitchEvent)) (err error) {
	workerParent := ctx
	if options.beforeClose != nil {
		// Restore the system proxy before closing the listener or its routes.
		workerParent = context.WithoutCancel(ctx)
	}
	workerCtx, cancel := context.WithCancel(workerParent)
	var workers sync.WaitGroup
	defer func() {
		if options.beforeClose != nil {
			err = errors.Join(err, options.beforeClose())
		}
		cancel()
		_ = listener.Close()
		workers.Wait()
	}()
	var frontend socksFrontend
	frontErr := make(chan error, 1)
	workers.Go(func() { frontend.serve(listener, frontErr) })

	updates := make(chan socksBackendEvent, 8)
	start := func(p profile) *socksBackend {
		backendCtx, stop := context.WithCancel(workerCtx)
		backend := &socksBackend{profile: p, cancel: stop}
		workers.Go(func() {
			defer stop()
			send := func(status sessionEvent, route *socksRoute) {
				select {
				case updates <- socksBackendEvent{backend, status, route}:
				case <-backendCtx.Done():
				}
			}
			err := options.launch(backendCtx, cfg, p, send)
			if backendCtx.Err() == nil {
				if err == nil {
					err = errors.New("SOCKS5 backend stopped")
				}
				send(sessionEvent{failed, err.Error()}, nil)
			}
		})
		return backend
	}

	active := start(p)
	var candidate *socksBackend
	var switchTimer *time.Timer
	var switchDeadline <-chan time.Time
	var switchExpires time.Time
	var activeFailure error
	stopSwitchTimer := func() {
		switchTimer.Stop()
		switchDeadline = nil
	}
	defer func() {
		if switchTimer != nil {
			switchTimer.Stop()
		}
	}()
	rejectCandidate := func(reason string) error {
		note := "Could not switch to " + candidate.profile.Name + " · " + reason
		candidate.cancel()
		candidate = nil
		stopSwitchTimer()
		if activeFailure != nil {
			return fmt.Errorf("%s · %w", note, activeFailure)
		}
		emit(socksSwitchEvent{switchDone: true, note: note})
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-frontErr:
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("local SOCKS5 listener stopped: %w", err)
		case <-switchDeadline:
			if err := rejectCandidate("traffic verification timed out"); err != nil {
				return err
			}
		case next, open := <-requests:
			if !open {
				requests = nil
				continue
			}
			if cfg.ProbeURL == "" {
				emit(socksSwitchEvent{switchDone: true, note: "Live switching requires a traffic check. Press D, then Enter to reconnect."})
				continue
			}
			if candidate != nil {
				continue
			}
			if next.ID == active.profile.ID {
				emit(socksSwitchEvent{switchDone: true})
			} else {
				candidate = start(next)
				switchExpires = time.Now().Add(options.candidateTimeout)
				switchTimer = time.NewTimer(options.candidateTimeout)
				switchDeadline = switchTimer.C
			}
		case event := <-updates:
			switch event.backend {
			case active:
				if event.status.terminal() {
					activeFailure = errors.New(event.status.Detail)
					frontend.route.Store(nil)
					if candidate == nil {
						return activeFailure
					}
					emit(socksSwitchEvent{status: sessionEvent{recovering, "Active backend stopped · waiting for the candidate"}})
					continue
				}
				if event.route != nil && event.route.ctx.Err() != nil {
					continue
				}
				if cfg.systemProxy && event.status.State == online && !event.route.readyForHandoff() {
					continue
				}
				if event.status.State == recovering {
					frontend.route.Store(nil)
				} else if event.route != nil {
					frontend.route.Store(event.route)
				}
				emit(socksSwitchEvent{status: event.status})
			case candidate:
				switch event.status.State {
				case online:
					if !event.route.readyForHandoff() || !time.Now().Before(switchExpires) {
						continue
					}
					stopSwitchTimer()
					previous := active
					active, candidate = candidate, nil
					activeFailure = nil
					frontend.route.Store(event.route)
					previous.cancel()
					emit(socksSwitchEvent{status: event.status, activated: &active.profile, switchDone: true})
				case degraded, failed, offline:
					if err := rejectCandidate(event.status.Detail); err != nil {
						return err
					}
				}
			}
		}
	}
}

func (r *socksRoute) readyForHandoff() bool {
	if r == nil || r.ctx.Err() != nil || r.verifyConnection == nil {
		return false
	}
	// The backend may exit while its connection generation is being sampled.
	return r.verifyConnection(r.verifiedAt) && r.ctx.Err() == nil
}

func serveXraySOCKSBackend(ctx context.Context, cfg runOptions, p profile, emit func(sessionEvent, *socksRoute)) error {
	var address net.TCPAddr
	for range 4 {
		reservation, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			return errors.New("could not reserve a private SOCKS5 port")
		}
		address = *reservation.Addr().(*net.TCPAddr)
		lock, err := lockSOCKSPort(ctx, address.Port)
		reservation.Close()
		if err == nil {
			defer lock.Close()
			return superviseXraySOCKSBackend(ctx, cfg, p, address, emit)
		}
		if !errors.Is(err, errSessionResourceBusy) {
			return err
		}
	}
	return errors.New("could not reserve a private SOCKS5 port")
}

func superviseXraySOCKSBackend(ctx context.Context, cfg runOptions, p profile, address net.TCPAddr, emit func(sessionEvent, *socksRoute)) error {
	proxy := privateSOCKSProxy(&address)
	config, err := marshalXrayConfig(p, cfg.ProbeURL, []xraySOCKSInbound{authenticatedSOCKSInbound(address.Port, proxy.User)})
	if err != nil {
		return errors.New("could not build Xray configuration")
	}
	checkLocal := func(ctx context.Context) error {
		conn, err := dialAuthenticatedSOCKS(ctx, proxy)
		if err != nil {
			return err
		}
		_ = conn.Close()
		return nil
	}
	publicAddress := (&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: cfg.SOCKSPort}).String()
	return superviseRecovery(ctx, func(event sessionEvent) { emit(event, nil) }, func(recovery *sessionRecovery, stable func()) (bool, error) {
		return runCoreAttempt(ctx, cfg, config, func(coreCtx context.Context) (bool, error) {
			route := &socksRoute{ctx: coreCtx, proxy: proxy}
			return observeSOCKS(coreCtx, cfg.ProbeURL, publicAddress, proxy, recovery, func(event sessionEvent, generation uint64) {
				switch event.State {
				case online:
					verified := *route
					verified.verifyConnection, verified.verifiedAt = recovery.monitor.Verify, generation
					emit(event, &verified)
				case localReady:
					emit(event, route)
				case checking:
					if cfg.systemProxy {
						emit(event, nil)
					} else {
						emit(event, route)
					}
				default:
					emit(event, nil)
				}
			}, stable, checkLocal)
		})
	})
}
