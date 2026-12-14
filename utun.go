package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/proxy"

	"oretrace/internal/endpoint"
	"oretrace/internal/library"
)

const (
	tunSwitchReady  sessionState = "TUN switch ready"
	tunSwitched     sessionState = "TUN switched"
	tunSwitchFailed sessionState = "TUN switch rejected"
	tunReady        sessionState = "TUN verified"
	tunStarting     sessionState = "Preparing TUN"
	tunChecking     sessionState = "Checking TUN"
)

func (cfg runOptions) sessionLabel(state sessionState) string {
	switch state {
	case online:
		if cfg.tun {
			return string(tunReady)
		}
		if cfg.systemProxy {
			return "macOS proxy enabled"
		}
		return "Local SOCKS5 only"
	case checking:
		if cfg.tun {
			return string(tunChecking)
		}
	case starting:
		if cfg.tun {
			return string(tunStarting)
		}
	}
	return string(state)
}

// Resolve node names before replacing the resolver. Resolving a node through
// its own tunnel would deadlock cold starts. Preserve TLS and HTTP identities.
func pinUTUNMember(raw json.RawMessage, ip netip.Addr) (json.RawMessage, error) {
	var out struct {
		Protocol string         `json:"protocol"`
		Settings map[string]any `json:"settings"`
		Stream   map[string]any `json:"streamSettings,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&out) != nil || !tunnelUsableIP(ip) {
		return nil, errors.New("invalid TUN endpoint")
	}
	server, err := endpoint.SingleServer(out.Settings)
	if err != nil {
		return nil, err
	}
	name, ok := server["address"].(string)
	if !ok || name == "" {
		return nil, errors.New("missing server address")
	}
	if original, err := netip.ParseAddr(name); err == nil && original.Unmap() != ip.Unmap() {
		return nil, errors.New("TUN server changed")
	}
	for _, key := range []string{"address", "port", "downloadSettings"} {
		if _, exists := out.Stream[key]; exists {
			return nil, errors.New("unsupported secondary TUN endpoint")
		}
	}
	if err := endpoint.PreserveOriginalName(out.Stream, name); err != nil {
		return nil, err
	}
	server["address"] = ip.Unmap().String()
	return json.Marshal(out)
}

type endpointResolver func(context.Context, profile, string) (netip.Addr, error)

func prepareUTUNProfile(ctx context.Context, p profile, resolve endpointResolver) (profile, error) {
	return prepareUTUNProfileWithGrace(ctx, p, resolve, 250*time.Millisecond)
}

func prepareUTUNProfileWithGrace(ctx context.Context, p profile, resolve endpointResolver, wait time.Duration) (profile, error) {
	members := []json.RawMessage{p.Outbound}
	if p.Pool != nil {
		members = p.Pool.Members
	}
	// A pool may contain dozens of unreachable names. Give the remaining
	// lookups a short grace period once at least one usable route is ready.
	lookup, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	pinned := make([]json.RawMessage, len(members))
	jobs := make(chan int, len(members))
	candidates := make([]profile, len(members))
	var firstReady sync.Once
	var grace *time.Timer
	pin := func(i int, ip netip.Addr) {
		raw, err := pinUTUNMember(candidates[i].Outbound, ip)
		if err == nil {
			pinned[i] = raw
			if p.Pool != nil {
				firstReady.Do(func() { grace = time.AfterFunc(wait, stop) })
			}
		}
	}
	for i, raw := range members {
		if ctx.Err() != nil {
			return profile{}, ctx.Err()
		}
		candidate, ok := library.MakeProfile(raw, p.Group)
		if !ok {
			continue
		}
		candidates[i] = candidate
		host, _, _ := net.SplitHostPort(candidate.Endpoint)
		if ip, err := netip.ParseAddr(host); err == nil {
			if tunnelUsableIP(ip) {
				pin(i, ip)
			}
			continue
		}
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(8, len(jobs)) {
		workers.Go(func() {
			for i := range jobs {
				if lookup.Err() != nil {
					return
				}
				ip, err := resolve(lookup, candidates[i], "")
				if err == nil && tunnelUsableIP(ip) {
					pin(i, ip)
				}
			}
		})
	}
	workers.Wait()
	if grace != nil {
		grace.Stop()
	}
	if err := ctx.Err(); err != nil {
		return profile{}, err
	}
	pool := &library.RoutePool{Members: pinned[:0]}
	for i, raw := range pinned {
		if len(raw) == 0 {
			pool.Skipped++
			continue
		}
		if p.Pool != nil && i == p.Pool.Fallback {
			pool.Fallback = len(pool.Members)
		}
		pool.Members = append(pool.Members, raw)
	}
	if len(pool.Members) == 0 {
		return profile{}, errors.New("no usable TUN endpoint · check DNS and profile transport")
	}
	p.Outbound = pool.Members[0]
	if p.Pool != nil {
		p.Pool = pool
	}
	return p, nil
}

const candidateInbound = "oretrace-check"

func utunConfig(p profile, target, device string, port int, creds *url.Userinfo) ([]byte, error) {
	return tunPlan(p, target, device, port, creds, "initial", nil)
}
func tunPlan(p profile, target, device string, port int, creds *url.Userinfo, generation string, split splitRules) ([]byte, error) {
	settings := map[string]any{"name": device, "mtu": 1280, "autoOutboundsInterface": "auto"}
	tun := map[string]any{"protocol": "tun", "tag": "oretrace-tun", "settings": settings}
	config, err := buildTaggedSession(p, target, nil, "member-"+generation+"-", "auto-"+generation)
	if err != nil {
		return nil, err
	}

	// Catch the helper's two resolvers before the pool catch-all. Xray's
	// https:// (not https+local://) dispatches DoH through the same VPN
	// outbound as web traffic. Literal IPs avoid recursive system lookups.
	if config.Routing == nil {
		var out map[string]json.RawMessage
		if err := json.Unmarshal(p.Outbound, &out); err != nil {
			return nil, err
		}
		tag := "single-" + generation
		out["tag"], _ = json.Marshal(tag)
		config.Outbounds = []any{out}
		config.Routing = &sessionRouting{Rules: []map[string]any{{"type": "field", "network": "tcp,udp", "outboundTag": tag}}}
	}
	dnsRule := map[string]any{"type": "field", "network": "tcp,udp", "ip": []string{"1.1.1.1", "1.0.0.1"}, "port": "53", "outboundTag": "oretrace-dns"}
	config.Routing.Rules = append([]map[string]any{dnsRule}, config.Routing.Rules...)
	if err := split.apply(config, tun, target, device != ""); err != nil {
		return nil, err
	}
	if device == "" {
		config.Observatory = nil
		return json.Marshal(config)
	}
	check := authenticatedSOCKSInbound(port, creds)
	check.Tag = candidateInbound
	config.Inbounds = []any{tun, check}
	config.Observatory = burstSettings([]string{"member-"}, target)
	config.Outbounds = append([]any{map[string]string{"protocol": "blackhole", "tag": "deny-unmatched"}}, config.Outbounds...)
	config.DNS = map[string]any{"servers": []string{
		"https://1.1.1.1/dns-query", "https://1.0.0.1/dns-query",
	}}
	config.Outbounds = append(config.Outbounds, map[string]string{"protocol": "dns", "tag": "oretrace-dns"})
	return json.Marshal(config)
}

// A SOCKS GET passes a hostname to the exit node and never exercises local
// DNS. Send a DNS-over-TCP query to the same Xray rule before changing routes.
func checkUTUNDNS(ctx context.Context, backend *url.URL) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	dialer, err := proxy.FromURL(backend, &net.Dialer{})
	if err != nil {
		return errUTUNDNS
	}
	tcp, ok := dialer.(proxy.ContextDialer)
	if !ok {
		return errUTUNDNS
	}
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return tcp.DialContext(ctx, "tcp", "1.1.1.1:53")
	}}
	if ips, err := resolver.LookupNetIP(ctx, "ip4", "www.gstatic.com."); err != nil || len(ips) == 0 {
		return errUTUNDNS
	}
	return nil
}

var errUTUNDNS = errors.New("DNS over HTTPS failed through VPN · routes unchanged")

// Use the normal system route. A successful response from another adapter
// must never turn the portal on, even when the probe site is reachable directly.
func probeUTUN(ctx context.Context, target string, timing *resumeStep, guardIP net.IP) sessionEvent {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	// A stalled system resolver can exhaust the HTTP deadline before
	// DialContext returns a *net.DNSError. Track it separately from TCP.
	var resolving, bypassed, fastDNS, connectionReady atomic.Bool
	start := time.Now()
	var dnsDone, tlsDone atomic.Int64
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { resolving.Store(true) },
		DNSDone: func(info httptrace.DNSDoneInfo) {
			resolving.Store(info.Err != nil)
			fastDNS.Store(info.Err == nil && len(info.Addrs) > 0 && time.Since(start) <= 250*time.Millisecond)
			dnsDone.Store(time.Since(start).Milliseconds())
		},
		// Even plain HTTP may be waiting on a slow server after a good dial.
		GotConn: func(httptrace.GotConnInfo) { connectionReady.Store(true) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				connectionReady.Store(true)
			}
			tlsDone.Store(time.Since(start).Milliseconds())
		},
	})
	// net/http can detach a dial from its request for connection reuse.
	// This single-use dial must stop with the probe on a new path or wake.
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		local, ok := conn.LocalAddr().(*net.TCPAddr)
		if !ok || !(utunSource(local.IP) || len(guardIP) == 16 && local.IP.Equal(guardIP)) {
			bypassed.Store(true)
			conn.Close()
			return nil, errors.New("probe bypassed TUN")
		}
		context.AfterFunc(ctx, func() { _ = conn.Close() })
		return conn, nil
	}}
	result := requestProbe(ctx, transport, target, "TUN")
	if timing != nil {
		timing.fastDNS, timing.connectionReady = fastDNS.Load(), connectionReady.Load()
		timing.DNSMS, timing.TLSMS, timing.Status = dnsDone.Load(), tlsDone.Load(), result.status
	}
	event := result.event()
	if event.State == unreachable {
		switch {
		case bypassed.Load():
			event.Detail = tunBypass
		case resolving.Load():
			event.Detail = tunDNSFailure
		}
	}
	return event
}

func utunSource(ip net.IP) bool {
	return ip.Equal(net.ParseIP("198.18.0.1")) || ip.Equal(net.ParseIP("fd74:6f72:6500::1"))
}

func validateUTUN(cfg runOptions) error {
	if cfg.systemProxy {
		return errors.New("select one network mode")
	}
	if cfg.ProbeURL == "" {
		return errors.New("TUN requires an HTTP check · omit --no-probe")
	}
	return nil
}
