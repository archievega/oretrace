package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"

	"oretrace/internal/config"
	"oretrace/internal/netwatch"
)

const (
	probeCertificateFailure = "Probe endpoint TLS certificate verification failed"
	defaultProbeURL         = config.DefaultProbeURL
	localSOCKSTimeout       = time.Second
	probeTimeout            = 8 * time.Second
	healthyProbeInterval    = 30 * time.Second
	degradedProbeInterval   = 5 * time.Second
	offlineProbeInterval    = 15 * time.Second
	probeFailureLimit       = 3
	stableProbeCount        = 3
)

func checkLocalSOCKS(ctx context.Context, address string) error {
	greetingCtx, cancel := context.WithTimeout(ctx, localSOCKSTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(greetingCtx, "tcp4", address)
	if err != nil {
		return errors.New("could not reach the configured SOCKS5 listener")
	}
	defer conn.Close()
	stopClose := context.AfterFunc(greetingCtx, func() { _ = conn.Close() })
	defer stopClose()

	// SOCKS5, one authentication method, no authentication.
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return errors.New("could not greet the configured SOCKS5 listener")
	}
	var response [2]byte
	if _, err := io.ReadFull(conn, response[:]); err != nil || response != [2]byte{0x05, 0x00} {
		return errors.New("configured SOCKS5 listener did not accept a no-auth greeting")
	}
	return nil
}

type healthProbe func(context.Context) sessionEvent

func watchSOCKSHealth(ctx context.Context, recovery *sessionRecovery, emit func(sessionEvent, uint64), stable func(), checkLocal func(context.Context) error, probe healthProbe) error {
	if probe == nil {
		return watchLocalSOCKS(ctx, recovery, stable, checkLocal)
	}

	last := sessionEvent{State: checking}
	publish := func(event sessionEvent, generation uint64) {
		if event.State != last.State || event.State != online && event.Detail != last.Detail {
			emit(event, generation)
		}
		last = event
	}
	successes, failures := 0, 0
	var lastProbe time.Time
	checkAfterChange := false
	timer := time.NewTimer(0)
	defer timer.Stop()
	handleChange := func() {
		successes, failures = 0, 0
		snapshot := recovery.monitor.Sample()
		checkAfterChange = true
		publish(sessionEvent{checking, recovery.onChange(snapshot)}, 0)
		delay := time.Duration(0)
		if !snapshot.Valid || !snapshot.PathReadable {
			delay = netwatch.PollInterval
		}
		timer.Reset(delay)
	}

	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			break
		case target := <-recovery.requests:
			event, changed, err := recovery.switchOnCurrentPath(ctx, target)
			if err != nil {
				return err
			}
			if changed {
				handleChange()
				continue
			}
			if event.State == online {
				// The post-commit GET is a fresh check of the new route.
				last, lastProbe = event, time.Now()
				failures, successes = 0, 1
				recovery.inRecovery, recovery.routeTries = false, 0
				recovery.settleUntil, recovery.fastUntil = time.Time{}, time.Time{}
				emit(event, 0)
				timer.Reset(healthyProbeInterval)
				continue
			}
			// Recheck the retained route after a normal rejection.
			timer.Reset(0)
			continue
		case <-recovery.monitor.Events:
			handleChange()
			continue
		case hint := <-recovery.monitor.Hints:
			// DNS can become usable without a new gateway. Shorten a long
			// wait without resetting the failure streak or cancelling a GET.
			if recovery.inRecovery && hint.Sub(lastProbe) >= time.Second {
				timer.Reset(0)
			}
			continue
		case <-timer.C:
		}
		if ctx.Err() != nil {
			break
		}
		before := recovery.monitor.Sample()
		if checkAfterChange || !before.PathAvailable {
			if err := checkLocal(ctx); err != nil {
				return err
			}
			checkAfterChange = false
		}

		start := time.Now()
		lastProbe = start
		sample := recovery.probe(ctx, before, probe, start)
		if ctx.Err() != nil {
			break
		}
		if sample.interrupted {
			handleChange()
			continue
		}
		event := sample.event
		// After the fast window, count full-length TUN timeouts and resets
		// earlier than DNS failures. Short deadlines alone never restart Xray.
		transportStalled := event.Detail == tunReset || event.Detail == tunTimeout
		settling := start.Before(recovery.fastUntil) || !transportStalled && start.Before(recovery.settleUntil)
		interval := healthyProbeInterval
		switch {
		case event.State == "":
			interval = netwatch.PollInterval
		case event.State == online:
			recovery.inRecovery, recovery.routeTries = false, 0
			recovery.settleUntil, recovery.fastUntil = time.Time{}, time.Time{}
			failures = 0
			successes++
			if successes == stableProbeCount {
				stable()
			}
		case event.State == unreachable && !before.PathAvailable:
			// A specific route can still work without a default. Probe it
			// periodically, but never restart based on these failures.
			successes, failures = 0, 0
			event = sessionEvent{checking, "Waiting for a network route"}
			interval = offlineProbeInterval
		case event.State == unreachable && settling:
			successes = 0
			if event.Detail == tunTimeout {
				// Require a normal-deadline failure to confirm the stall.
				failures = min(probeFailureLimit-1, failures+1)
			} else {
				failures = 0
			}
			event = sessionEvent{checking, "Waiting for traffic on the new network"}
			interval = recovery.retryInterval()
		case event.State == unreachable:
			successes = 0
			failures = min(probeFailureLimit, failures+1)
			if failures >= probeFailureLimit {
				if err := checkLocal(ctx); err != nil {
					return err
				}
				if recovery.shouldRestart(ctx, sample.generation) {
					publish(event, sample.generation)
					return errReconnectTransport
				}
			}
			if recovery.inRecovery || failures < probeFailureLimit {
				interval = recovery.retryInterval()
			}
		default:
			// An HTTP response or certificate failure is not a transport failure.
			successes, failures = 0, 0
			if recovery.inRecovery {
				interval = recovery.retryInterval()
			}
		}
		if event.State != "" {
			publish(event, sample.generation)
		}
		timer.Reset(interval)
	}
	return errors.New("Xray stopped unexpectedly")
}

func watchLocalSOCKS(ctx context.Context, recovery *sessionRecovery, stable func(), checkLocal func(context.Context) error) error {
	successes := 1 // observeSOCKS already verified the listener.
	timer := time.NewTimer(healthyProbeInterval)
	defer timer.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-recovery.monitor.Events:
			successes = 0
			timer.Reset(0)
			continue
		case <-timer.C:
		}
		if ctx.Err() != nil {
			break
		}
		if err := checkLocal(ctx); err != nil {
			return err
		}
		successes++
		if successes == stableProbeCount {
			stable()
		}
		timer.Reset(healthyProbeInterval)
	}
	return errors.New("Xray stopped unexpectedly")
}

type probedTraffic struct {
	event       sessionEvent
	generation  uint64
	interrupted bool
}

func runTrafficProbe(ctx context.Context, monitor netwatch.Monitor, before netwatch.Snapshot, probe healthProbe) probedTraffic {
	select {
	case <-monitor.Events:
		return probedTraffic{interrupted: true}
	default:
	}
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan probedTraffic, 1)
	go func() {
		done <- probedTraffic{event: probe(probeCtx), generation: before.Generation}
	}()

	var result probedTraffic
	select {
	case <-monitor.Events:
		cancel()
		<-done
		return probedTraffic{interrupted: true}
	case result = <-done:
	}

	// Sample again in case the request beat the next scheduled poll.
	after := monitor.Sample()
	select {
	case <-monitor.Events:
		return probedTraffic{interrupted: true}
	default:
	}
	if after.Generation != before.Generation {
		return probedTraffic{interrupted: true}
	}
	if result.event.State == online && (!before.Valid || !after.Valid) {
		// The watcher retries without publishing a verification time.
		return probedTraffic{}
	}
	return result
}

func (result httpProbeResult) event() sessionEvent {
	switch {
	case result.transportFailure:
		return sessionEvent{unreachable, result.problem}
	case result.problem != "":
		return sessionEvent{degraded, result.problem}
	default:
		return sessionEvent{online, fmt.Sprintf("%d ms", result.elapsed.Milliseconds())}
	}
}

// Older pinned TUN owners and CLI builds include the HTTP status. Only
// forward a canonical latency from either format to the interface.
func probeLatency(detail string) string {
	if ms := probeMilliseconds(detail); ms != nil {
		return fmt.Sprintf("%d ms", *ms)
	}
	return ""
}

func probeMilliseconds(detail string) *int {
	var ms int
	if _, err := fmt.Sscanf(detail, "%d ms", &ms); err != nil || fmt.Sprintf("%d ms", ms) != detail {
		var code int
		if _, err := fmt.Sscanf(detail, "HTTP %d · %d ms", &code, &ms); err != nil ||
			code < 100 || code > 599 || fmt.Sprintf("HTTP %d · %d ms", code, ms) != detail {
			return nil
		}
	}
	if ms < 0 || ms > 600000 {
		return nil
	}
	return &ms
}

type httpProbeResult struct {
	status           int
	elapsed          time.Duration
	problem          string
	transportFailure bool
	timedOut         bool
}

func probeHTTP(ctx context.Context, proxy *url.URL, target string) httpProbeResult {
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return requestProbe(probeCtx, probeTransport(probeCtx, proxy), target, "SOCKS5")
}

func probeTransport(probeCtx context.Context, proxy *url.URL) *http.Transport {
	deadline, _ := probeCtx.Deadline()
	dialer := &net.Dialer{}
	return &http.Transport{
		Proxy:             http.ProxyURL(proxy),
		DisableKeepAlives: true,
		// Each probe sends a GET and reads only the response headers.
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			conn, err := dialer.DialContext(probeCtx, "tcp4", proxy.Host)
			if err != nil {
				return nil, err
			}
			if err := conn.SetDeadline(deadline); err != nil {
				conn.Close()
				return nil, err
			}
			context.AfterFunc(probeCtx, func() { _ = conn.Close() })
			return &passwordSOCKSConn{Conn: conn}, nil
		},
	}
}

func requestProbe(probeCtx context.Context, transport *http.Transport, target, mode string) httpProbeResult {
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, target, nil)
	if err != nil {
		return httpProbeResult{problem: "Invalid probe URL"}
	}
	client := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		var certificateError *tls.CertificateVerificationError
		if errors.As(err, &certificateError) {
			return httpProbeResult{problem: probeCertificateFailure}
		}
		var networkError net.Error
		// The probe deadline also closes its SOCKS socket. That close
		// can win the race with net/http returning DeadlineExceeded.
		timedOut := probeCtx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout())
		problem := "No HTTP response through " + mode
		switch {
		case mode == "TUN" && errors.Is(err, syscall.ECONNRESET):
			problem = tunReset
		case mode == "TUN" && timedOut:
			problem = tunTimeout
		case timedOut:
			problem = "Timed out waiting for an HTTP response through " + mode
		}
		return httpProbeResult{problem: problem, transportFailure: true, timedOut: timedOut}
	}
	resp.Body.Close()
	result := httpProbeResult{status: resp.StatusCode, elapsed: elapsed}
	if target == defaultProbeURL && resp.StatusCode != http.StatusNoContent {
		result.problem = fmt.Sprintf("Probe returned HTTP %d, expected 204", resp.StatusCode)
	} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		result.problem = fmt.Sprintf("Probe returned HTTP %d", resp.StatusCode)
	}
	return result
}

// Go offers both no-auth and password SOCKS5 methods when given credentials.
// Require the password method so an unrelated anonymous listener cannot pass.
type passwordSOCKSConn struct {
	net.Conn
	reader io.Reader
}

func (c *passwordSOCKSConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.reader == nil {
		var method [2]byte
		if _, err := io.ReadFull(c.Conn, method[:]); err != nil {
			return 0, err
		}
		if method != [2]byte{0x05, 0x02} {
			return 0, errors.New("unexpected SOCKS5 authentication method")
		}
		c.reader = io.MultiReader(bytes.NewReader(method[:]), c.Conn)
	}
	return c.reader.Read(p)
}
