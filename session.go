package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type sessionState string

const (
	starting    sessionState = "Starting Xray"
	probing     sessionState = "Xray started · checking SOCKS5"
	checking    sessionState = "SOCKS5 ready · checking traffic"
	localReady  sessionState = "SOCKS5 ready · remote check disabled"
	online      sessionState = "SOCKS5 verified"
	degraded    sessionState = "Traffic check failed"
	unreachable sessionState = "Traffic unavailable"
	recovering  sessionState = "Reconnecting"
	stopping    sessionState = "Disconnecting"
	failed      sessionState = "Connection failed"
	offline     sessionState = "Disconnected"
)

type sessionEvent struct {
	State  sessionState
	Detail string
}

func (s sessionEvent) terminal() bool { return s.State == failed || s.State == offline }

type xraySOCKSInbound struct {
	Listen   string            `json:"listen"`
	Port     int               `json:"port"`
	Protocol string            `json:"protocol"`
	Tag      string            `json:"tag,omitempty"`
	Settings xraySOCKSSettings `json:"settings"`
}

type xraySOCKSSettings struct {
	Auth  string          `json:"auth"`
	Users []xraySOCKSUser `json:"users,omitempty"`
}

type xraySOCKSUser struct {
	User string `json:"user"`
	Pass string `json:"pass"`
}

func xrayConfig(p profile, port int, probeURL string, additionalInbounds ...xraySOCKSInbound) ([]byte, error) {
	inbound := xraySOCKSInbound{
		Listen: "127.0.0.1", Port: port, Protocol: "socks",
		Settings: xraySOCKSSettings{Auth: "noauth"},
	}
	return marshalXrayConfig(p, probeURL, append([]xraySOCKSInbound{inbound}, additionalInbounds...))
}

type sessionConfig struct {
	Log         map[string]string `json:"log"`
	Inbounds    any               `json:"inbounds"`
	Outbounds   []any             `json:"outbounds"`
	Routing     *sessionRouting   `json:"routing,omitempty"`
	Observatory map[string]any    `json:"burstObservatory,omitempty"`
	DNS         map[string]any    `json:"dns,omitempty"`
}

type sessionRouting struct {
	Rules     []map[string]any `json:"rules"`
	Balancers []map[string]any `json:"balancers,omitempty"`
}

func marshalXrayConfig(p profile, probeURL string, inbounds any) ([]byte, error) {
	config, err := buildSessionConfig(p, probeURL, inbounds)
	if err != nil {
		return nil, err
	}
	return json.Marshal(config)
}

func buildSessionConfig(p profile, probeURL string, inbounds any) (*sessionConfig, error) {
	return buildTaggedSession(p, probeURL, inbounds, "member-", "auto")
}

func buildTaggedSession(p profile, probeURL string, inbounds any, prefix, balancer string) (*sessionConfig, error) {
	config := &sessionConfig{Log: map[string]string{"loglevel": "warning"}, Inbounds: inbounds}
	if p.Pool == nil || probeURL == "" {
		config.Outbounds = []any{p.CheckOutbound()}
		return config, nil
	}
	for i, raw := range p.Pool.Members {
		var out map[string]json.RawMessage
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		out["tag"], _ = json.Marshal(fmt.Sprintf("%s%d", prefix, i))
		config.Outbounds = append(config.Outbounds, out)
	}
	selector := []string{prefix}
	config.Routing = &sessionRouting{
		Rules: []map[string]any{{"type": "field", "network": "tcp,udp", "balancerTag": balancer}},
		Balancers: []map[string]any{{
			"tag": balancer, "selector": selector, "fallbackTag": fmt.Sprintf("%s%d", prefix, p.Pool.Fallback),
			"strategy": map[string]any{"type": "leastLoad", "settings": map[string]int{"expected": 1}},
		}},
	}
	config.Observatory = burstSettings(selector, probeURL)
	return config, nil
}

func burstSettings(selector []string, probeURL string) map[string]any {
	return map[string]any{
		"subjectSelector": selector,
		"pingConfig":      map[string]any{"destination": probeURL, "interval": "300s", "timeout": "10s", "sampling": 1, "httpMethod": "HEAD"},
	}
}

func runSession(ctx context.Context, cfg runOptions, p profile, emit func(sessionEvent)) error {
	supervise := superviseSession
	if cfg.tun {
		supervise = superviseUTUN
	} else if cfg.systemProxy {
		supervise = superviseSystemProxySession
	}
	err := supervise(ctx, cfg, p, emit)
	var recovery *proxyRestoreError
	if err == nil || errors.Is(err, context.Canceled) && !errors.As(err, &recovery) {
		emit(sessionEvent{offline, ""})
		return nil
	}
	emit(sessionEvent{failed, err.Error()})
	return err
}

func superviseSession(ctx context.Context, cfg runOptions, p profile, emit func(sessionEvent)) error {
	lock, err := lockSOCKSPort(ctx, cfg.SOCKSPort)
	if err != nil {
		return err
	}
	// Release before runSession emits a terminal event and the TUI can start
	// the queued profile. Keep the lease during every reconnect delay.
	defer lock.Close()
	if err := guardPlainSOCKSFromStaleProxy(ctx, cfg); err != nil {
		return err
	}
	address := fmt.Sprintf("127.0.0.1:%d", cfg.SOCKSPort)
	if ctx.Err() == nil {
		emit(sessionEvent{starting, address})
	}
	return superviseRecovery(ctx, emit, func(recovery *sessionRecovery, stable func()) (bool, error) {
		return runSessionAttempt(ctx, cfg, p, address, emit, recovery, stable)
	})
}

func runSessionAttempt(ctx context.Context, cfg runOptions, p profile, address string, emit func(sessionEvent), recovery *sessionRecovery, stable func()) (bool, error) {
	// Preflight the public port with an exclusive listener. It must be released
	// for Xray to bind, so this alone does not exclude unrelated local programs.
	reservation, err := net.Listen("tcp4", address)
	if err != nil {
		return false, errors.New("SOCKS5 port unavailable: " + address)
	}
	var proxy *url.URL
	var probeInbounds []xraySOCKSInbound
	var probeListener net.Listener
	if cfg.ProbeURL != "" {
		probeListener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			reservation.Close()
			return false, errors.New("could not reserve a loopback port for connection checks")
		}
		addr := probeListener.Addr().(*net.TCPAddr)
		proxy = privateSOCKSProxy(addr)
		probeInbounds = append(probeInbounds, authenticatedSOCKSInbound(addr.Port, proxy.User))
	}
	config, err := xrayConfig(p, cfg.SOCKSPort, cfg.ProbeURL, probeInbounds...)
	if probeListener != nil {
		probeListener.Close()
	}
	reservation.Close()
	if err != nil {
		return false, errors.New("could not build Xray configuration")
	}

	return runCoreAttempt(ctx, cfg, config, func(coreCtx context.Context) (bool, error) {
		return observeSOCKS(coreCtx, cfg.ProbeURL, address, proxy, recovery, func(event sessionEvent, _ uint64) {
			emit(event)
		}, stable, func(ctx context.Context) error {
			return checkLocalSOCKS(ctx, address)
		})
	})
}

func privateSOCKSProxy(addr *net.TCPAddr) *url.URL {
	return &url.URL{Scheme: "socks5h", Host: addr.String(), User: url.UserPassword("oretrace", rand.Text())}
}

func authenticatedSOCKSInbound(port int, credentials *url.Userinfo) xraySOCKSInbound {
	password, _ := credentials.Password()
	return xraySOCKSInbound{
		Listen: "127.0.0.1", Port: port, Protocol: "socks",
		Settings: xraySOCKSSettings{
			Auth:  "password",
			Users: []xraySOCKSUser{{User: credentials.Username(), Pass: password}},
		},
	}
}

var (
	errCoreStart   = errors.New("could not start Xray, check the configured executable")
	errCoreTimeout = errors.New("Xray did not report startup within six seconds")
)

func runCoreAttempt(ctx context.Context, cfg runOptions, config []byte, observe func(context.Context) (bool, error)) (bool, error) {
	coreCtx, stopCore := context.WithCancel(ctx)
	defer stopCore()
	started := make(chan struct{})
	cmd := exec.CommandContext(coreCtx, cfg.Xray, "run", "-c", "stdin:")
	cmd.Stdin = bytes.NewReader(config)
	cmd.Stdout = &startupOutput{started: started}
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return false, errCoreStart
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
		stopCore()
	}()
	defer func() {
		stopCore()
		<-done
	}()

	deadline := time.NewTimer(6 * time.Second)
	defer deadline.Stop()
	select {
	case <-started:
		deadline.Stop()
	case <-done:
		return false, errors.New("Xray exited during startup, check listener ports, profile and Xray version")
	case <-deadline.C:
		return false, errCoreTimeout
	case <-ctx.Done():
		return false, ctx.Err()
	}

	if coreCtx.Err() != nil {
		return true, errors.New("Xray stopped unexpectedly")
	}
	return observe(coreCtx)
}

func observeSOCKS(coreCtx context.Context, target, address string, proxy *url.URL, recovery *sessionRecovery, emit func(sessionEvent, uint64), stable func(), checkLocal func(context.Context) error) (bool, error) {
	emit(sessionEvent{probing, address}, 0)
	if err := checkLocal(coreCtx); err != nil {
		return true, err
	}
	if coreCtx.Err() != nil {
		return true, errors.New("Xray stopped unexpectedly")
	}
	if target == "" {
		emit(sessionEvent{localReady, address}, 0)
		return true, watchSOCKSHealth(coreCtx, recovery, emit, stable, checkLocal, nil)
	}
	emit(sessionEvent{checking, address}, 0)
	return true, watchSOCKSHealth(coreCtx, recovery, emit, stable, checkLocal, func(ctx context.Context) sessionEvent {
		return probeHTTP(ctx, proxy, target).event()
	})
}

// Keep core output out of logs. Only the startup marker affects the UI.
type startupOutput struct {
	started chan struct{}
	tail    string
}

func (w *startupOutput) Write(p []byte) (int, error) {
	// os/exec drains stdout through one writer. Once ready, discard all
	// further output without retaining log data or scanning for more markers.
	if w.started == nil {
		return len(p), nil
	}
	const maxTail = 512
	w.tail += string(p)
	for {
		line, rest, complete := strings.Cut(w.tail, "\n")
		if !complete {
			break
		}
		if strings.Contains(line, "core: Xray ") && strings.HasSuffix(strings.TrimSpace(line), " started") {
			close(w.started)
			w.started, w.tail = nil, ""
			return len(p), nil
		}
		w.tail = rest
	}
	if len(w.tail) > maxTail {
		w.tail = w.tail[len(w.tail)-maxTail:]
	}
	return len(p), nil
}
