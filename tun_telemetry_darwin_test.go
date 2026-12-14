package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestColdFallbackOverlap(t *testing.T) {
	for _, pool := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			s := &tunStartup{pool: pool}
			err := parallelPreflight(t.Context(), func(ctx context.Context) httpProbeResult {
				if time.Since(start) == 0 {
					select {
					case <-time.After(5954 * time.Millisecond):
						return httpProbeResult{status: 204}
					case <-ctx.Done():
						return httpProbeResult{transportFailure: true}
					}
				}
				time.Sleep(500 * time.Millisecond)
				return httpProbeResult{status: 204}
			}, func(context.Context) error { time.Sleep(3080 * time.Millisecond); return nil }, func(sessionEvent) {}, s)
			t.Logf("multi-node=%v HTTP=%d DNS=%d wall=%d", pool, s.HTTP, s.DNS, time.Since(start).Milliseconds())
			if err != nil || pool && (s.HTTP != 1500 || s.Attempts[0].Result != "cancelled" || time.Since(start) != 3080*time.Millisecond) || !pool && (len(s.Attempts) != 1 || s.HTTP != 5954) {
				t.Fatal(err, s)
			}
		})
	}
}
func TestProbeTimingPrivacy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	if net.ParseIP(u.Hostname()) == nil {
		t.Fatal("not loopback")
	}
	_, timing := timedGET(t.Context(), time.Now(), func(ctx context.Context) httpProbeResult {
		return requestProbe(ctx, &http.Transport{}, srv.URL+"/private-secret", "fixture")
	})
	if timing.TCP < 0 || timing.Sent < 0 || timing.FirstByte < 0 || timing.TLSReady != -1 || timing.Result != "ok" {
		t.Fatal(timing)
	}
	dir := t.TempDir()
	for range 35 {
		saveTunRecord(dir, "connect", "verified", &tunStartup{Attempts: []probeTiming{timing}})
	}
	var out bytes.Buffer
	printTunHistory(&out, dir)
	info, err := os.Stat(filepath.Join(dir, tunHistoryFile))
	if err != nil || info.Mode().Perm() != 0600 || strings.Contains(out.String(), "private-secret") || strings.Count(out.String(), "GET 1") != 32 {
		t.Fatal("history limit or privacy")
	}
}
