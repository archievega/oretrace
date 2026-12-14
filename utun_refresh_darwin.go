package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/unix"

	"oretrace/internal/netwatch"
)

func hasNewEndpoint(old, fresh profile) bool {
	if old.Pool == nil || fresh.Pool == nil {
		return !bytes.Equal(old.Outbound, fresh.Outbound)
	}
	known := make(map[string]bool, len(old.Pool.Members))
	for _, member := range old.Pool.Members {
		known[string(member)] = true
	}
	for _, member := range fresh.Pool.Members {
		if !known[string(member)] {
			return true
		}
	}
	return false
}

// The system's supplemental resolver runs inside Xray. During a transport
// outage it would ask the broken tunnel how to reach its own server. Scope
// only endpoint bootstrap to the physical default interface, keeping the
// device, DNS rules and all application traffic on the existing TUN.
func refreshTUNEndpoints(ctx context.Context, original profile, path netwatch.Path) (profile, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	index, family, option := path.IPv4, unix.IPPROTO_IP, unix.IP_BOUND_IF
	address, qtype := "1.1.1.1:443", dnsmessage.TypeA
	if index == 0 {
		index, family, option = path.IPv6, unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF
		address, qtype = "[2606:4700:4700::1111]:443", dnsmessage.TypeAAAA
	}
	if index <= 0 {
		return profile{}, errors.New("no interface for endpoint lookup")
	}
	dialer := net.Dialer{Control: func(_, _ string, conn syscall.RawConn) error {
		var bindErr error
		if err := conn.Control(func(fd uintptr) {
			bindErr = unix.SetsockoptInt(int(fd), family, option, index)
		}); err != nil {
			return err
		}
		return bindErr
	}}
	transport := &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", address)
		},
		TLSClientConfig:   &tls.Config{ServerName: "1.1.1.1"},
		ForceAttemptHTTP2: true,
	}
	defer transport.CloseIdleConnections()
	return prepareUTUNProfile(ctx, original, func(lookup context.Context, p profile, _ string) (netip.Addr, error) {
		host, _, err := net.SplitHostPort(p.Endpoint)
		if err != nil {
			return netip.Addr{}, err
		}
		return lookupNode(lookup, transport, host, qtype)
	})
}

func lookupNode(ctx context.Context, transport http.RoundTripper, host string, qtype dnsmessage.Type) (netip.Addr, error) {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".lan") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".home.arpa") {
		return netip.Addr{}, errors.New("local endpoint cannot use public DNS")
	}
	name, err := dnsmessage.NewName(host + ".")
	if err != nil {
		return netip.Addr{}, err
	}
	query := dnsmessage.Message{
		Header:    dnsmessage.Header{RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: name, Type: qtype, Class: dnsmessage.ClassINET}},
	}
	wire, err := query.Pack()
	if err != nil {
		return netip.Addr{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://1.1.1.1/dns-query", bytes.NewReader(wire))
	if err != nil {
		return netip.Addr{}, err
	}
	req.Header.Set("Content-Type", "application/dns-message")
	req.Header.Set("Accept", "application/dns-message")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	var reply dnsmessage.Message
	if err != nil || resp.StatusCode != http.StatusOK || len(data) >= 65536 ||
		reply.Unpack(data) != nil || !reply.Response || reply.Truncated || reply.RCode != dnsmessage.RCodeSuccess ||
		len(reply.Questions) != 1 || reply.Questions[0] != query.Questions[0] {
		return netip.Addr{}, errors.New("invalid endpoint lookup response")
	}
	for _, answer := range reply.Answers {
		if answer.Header.Class != dnsmessage.ClassINET || !strings.EqualFold(answer.Header.Name.String(), name.String()) {
			continue
		}
		var ip netip.Addr
		switch body := answer.Body.(type) {
		case *dnsmessage.CNAMEResource:
			name = body.CNAME
		case *dnsmessage.AResource:
			ip = netip.AddrFrom4(body.A)
		case *dnsmessage.AAAAResource:
			ip = netip.AddrFrom16(body.AAAA)
		}
		if answer.Header.Type == qtype && tunnelUsableIP(ip) && !ip.IsPrivate() {
			return ip, nil
		}
	}
	return netip.Addr{}, errors.New("no usable endpoint address")
}
