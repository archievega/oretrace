package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"oretrace/internal/library"
)

// Both outbounds redirect to loopback. Gate the observatory's first result
// until the initial SOCKS GET has committed to the unresponsive fallback.
func TestUTUNColdPool(t *testing.T) {
	var fallbackGET, healthyGET atomic.Int32
	started := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && fallbackGET.Add(1) == 1 {
			close(started)
		}
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	t.Cleanup(slow.Close)
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			select {
			case <-started:
			case <-r.Context().Done():
				return
			}
		} else if r.Method == http.MethodGet {
			healthyGET.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(healthy.Close)
	outbound := func(s *httptest.Server) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"protocol":"freedom","settings":{"redirect":%q}}`, s.Listener.Addr().String()))
	}
	p := profile{Pool: &library.RoutePool{Members: []json.RawMessage{outbound(slow), outbound(healthy)}}}
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	proxy := &url.URL{Scheme: "socks5h", Host: l.Addr().String(), User: url.UserPassword("test", "pass")}
	// Direct access to the probe destination cannot satisfy the test.
	const target = "http://127.0.0.1:1/generate_204"
	config, err := utunConfig(p, target, "utun99", l.Addr().(*net.TCPAddr).Port, proxy.User)
	if err != nil {
		t.Fatal(err)
	}
	config = bytes.ReplaceAll(config, []byte(`"autoOutboundsInterface":"auto",`), nil)
	l.Close()
	startTestUTUN(t, string(config))
	timings := &tunStartup{pool: true}
	probe := func(ctx context.Context) httpProbeResult {
		return probeHTTP(ctx, proxy, target)
	}
	var stages []string
	err = racePreflight(t.Context(), probe, func(e sessionEvent) {
		if e.State != tunStarting {
			t.Fatal("preflight cannot mark TUN online", e)
		}
		stages = append(stages, e.Detail)
	}, timings)
	attempts := timings.Attempts
	t.Logf("cold fallback %+v", attempts)
	if err != nil || len(attempts) != 2 || attempts[0].Result != "cancelled" || attempts[1].Status != 204 || attempts[1].FirstByte < 0 || attempts[0].Sent < 0 || fallbackGET.Load() != 1 || healthyGET.Load() != 1 || len(stages) != 2 || stages[1] != tunHTTPRetry {
		t.Fatalf("preflight: %v, attempts %+v, fallback GETs %d, healthy GETs %d, stages %v", err, attempts, fallbackGET.Load(), healthyGET.Load(), stages)
	}
}

func TestUTUNPreflightOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result httpProbeResult
		calls  int
		reason string
	}{
		{"verified", httpProbeResult{status: 204}, 1, ""},
		{"wrong status", httpProbeResult{status: 200, problem: "expected 204"}, 1, "Unexpected HTTP status 200"},
		{"cert", httpProbeResult{problem: probeCertificateFailure}, 1, probeCertificateFailure},
		{"timeout", httpProbeResult{transportFailure: true, timedOut: true, problem: "secret"}, 2, "timed out"},
		{"reset", httpProbeResult{transportFailure: true, problem: "secret"}, 2, "No HTTP response"},
		{"empty", httpProbeResult{}, 1, "check failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var report tunReport
			calls := 0
			err := preflightUTUN(t.Context(), func(context.Context) httpProbeResult { calls++; return tc.result }, func(e sessionEvent) { report.advance(e) })
			report.finish(false, err)
			if calls != tc.calls || (err == nil) != (tc.reason == "") || !strings.Contains(report.Result, tc.reason) || strings.Contains(report.Result, "secret") {
				t.Fatal(calls, report, err)
			}
			if (report.Stage == tunHTTPRetry) != (tc.calls == 2) {
				t.Fatal(report)
			}
		})
	}
}

func TestUTUNCancelPreflightRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := preflightUTUN(ctx, func(context.Context) httpProbeResult {
		calls++
		return httpProbeResult{transportFailure: true}
	}, func(e sessionEvent) {
		if e.Detail == tunHTTPRetry {
			cancel()
		}
	})
	if err != context.Canceled || calls != 1 {
		t.Fatalf("calls=%d, error=%v", calls, err)
	}
}
