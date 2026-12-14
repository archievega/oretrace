package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"oretrace/internal/library"
	"oretrace/internal/netwatch"
)

func TestPoolKeepsReadyNodeWithStalledDNS(t *testing.T) {
	ps, _, err := library.ParseProfiles([]byte(sampleSubscription), "test")
	if err != nil {
		t.Fatal(err)
	}
	p := ps[0]
	for range 31 {
		p.Pool.Members = append(p.Pool.Members, p.Pool.Members[0])
	}
	resolve := func(ctx context.Context, node profile, _ string) (netip.Addr, error) {
		if node.Endpoint == "first.example:443" {
			<-ctx.Done()
			return netip.Addr{}, ctx.Err()
		}
		return netip.MustParseAddr("192.0.2.2"), nil
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		pinned, err := prepareUTUNProfile(t.Context(), p, resolve)
		if err != nil || len(pinned.Pool.Members) != 1 || pinned.Pool.Fallback != 0 || time.Since(start) > time.Second {
			t.Fatalf("lost usable endpoint after %s: %v", time.Since(start), err)
		}
		t.Logf("1 ready node, 32 stalled DNS lookups: %s", time.Since(start))
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if _, err := prepareUTUNProfile(ctx, p, resolve); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("ignored caller deadline")
		}
	})
}

type endpointTestTransport struct{ ip [4]byte }

func TestPoolSlowPeerAfterFailedPreflight(t *testing.T) {
	ps, _, err := library.ParseProfiles([]byte(sampleSubscription), "test")
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(ctx context.Context, node profile, _ string) (netip.Addr, error) {
		if node.Endpoint == "first.example:443" {
			select {
			case <-ctx.Done():
				return netip.Addr{}, ctx.Err()
			case <-time.After(time.Second):
			}
		}
		return netip.MustParseAddr("192.0.2.2"), nil
	}
	synctest.Test(t, func(t *testing.T) {
		partial, err := prepareUTUNProfile(t.Context(), ps[0], resolve)
		transport := &tunPreflightError{httpProbeResult{transportFailure: true}}
		rejected := &tunPreflightError{httpProbeResult{status: 403}}
		if err != nil || !retryPartialPool(partial, transport) || !retryPartialPool(partial, errUTUNDNS) ||
			retryPartialPool(partial, rejected) || retryPartialPool(partial, context.Canceled) {
			t.Fatal("wrong fallback policy", err)
		}
		wider, err := prepareUTUNProfileWithGrace(t.Context(), ps[0], resolve, 2*time.Second)
		if err != nil || !hasNewEndpoint(partial, wider) || retryPartialPool(wider, transport) || wider.Pool.Fallback != 1 {
			t.Fatal("lost late member or changed fallback", err)
		}
	})
}

func (rt endpointTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	wire, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var response dnsmessage.Message
	if err := response.Unpack(wire); err != nil {
		return nil, err
	}
	response.Response = true
	response.Answers = []dnsmessage.Resource{{
		Header: dnsmessage.ResourceHeader{Name: response.Questions[0].Name, Class: dnsmessage.ClassINET},
		Body:   &dnsmessage.AResource{A: rt.ip},
	}}
	data, err := response.Pack()
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, err
}

func TestRefreshNodeRequiresNewUsableIPAndCurrentRoute(t *testing.T) {
	for _, host := range []string{"office", "vpn.Local.", "gateway.lan", "server.home.arpa", "corp.internal"} {
		if _, err := lookupNode(t.Context(), nil, host, dnsmessage.TypeA); err == nil {
			t.Fatal("sent local name to public DNS")
		}
	}
	rt := endpointTestTransport{ip: [4]byte{192, 0, 2, 2}}
	ip, err := lookupNode(t.Context(), rt, "first.example", dnsmessage.TypeA)
	if err != nil || ip.String() != "192.0.2.2" {
		t.Fatal(ip, err)
	}
	rt.ip = [4]byte{127, 0, 0, 1}
	if _, err := lookupNode(t.Context(), rt, "first.example", dnsmessage.TypeA); err == nil {
		t.Fatal("accepted loopback")
	}
	ps, _, err := library.ParseProfiles([]byte(sampleSubscription), "Fixture")
	if err != nil {
		t.Fatal(err)
	}
	pin := func(address string) profile {
		p, err := prepareUTUNProfile(t.Context(), ps[0], func(context.Context, profile, string) (netip.Addr, error) {
			return netip.MustParseAddr(address), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	old, fresh := pin("192.0.2.1"), pin("192.0.2.2")
	if !hasNewEndpoint(old, fresh) || hasNewEndpoint(old, old) || !bytes.Contains(fresh.Outbound, []byte("first.example")) {
		t.Fatal("failed to distinguish IP rotation or lost TLS identity")
	}
	snapshot := netwatch.Snapshot{Valid: true, PathAvailable: true, Generation: 1}
	applied := 0
	changeDuringLookup := false
	state := sessionRecovery{inRecovery: true, monitor: netwatch.Monitor{
		Sample: func() netwatch.Snapshot { return snapshot },
		Verify: func(g uint64) bool { return snapshot.Generation == g },
	}, refreshEndpoints: func(context.Context, netwatch.Path) func() {
		if changeDuringLookup {
			snapshot.Generation++
		}
		return func() { applied++ }
	}}
	if state.shouldRestart(t.Context(), 1) {
		t.Fatal("spent a retry without a readable route")
	}
	snapshot.PathReadable = true
	if state.shouldRestart(t.Context(), 0) {
		t.Fatal("used stale path")
	}
	changeDuringLookup = true
	if state.shouldRestart(t.Context(), 1) || applied != 0 || state.routeTries != 0 {
		t.Fatal("applied stale DNS response after path change")
	}
	changeDuringLookup = false
	if !state.shouldRestart(t.Context(), 2) || state.routeTries != 1 || applied != 1 {
		t.Fatal("missed a new address after retries ran out")
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		err := retrySession(t.Context(), &state, func(sessionEvent) {}, func(*sessionRecovery, func()) (bool, error) {
			calls++
			if calls == 1 {
				return true, errReconnectTransport
			}
			return false, nil
		})
		if err != nil || calls != 2 || state.routeTries != 0 || time.Since(start) != 250*time.Millisecond {
			t.Fatal("slow or unlimited retry on IP change", err)
		}
	})
}
