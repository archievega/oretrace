package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"oretrace/internal/library"
)

// A fresh CLI with a different signature must still resolve the installed
// owner. A renamed, otherwise valid signed executable must not impersonate it.
func TestOwnerApprovalAcrossUpdates(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	registration := func(file string) []byte {
		info, err := exec.Command("/usr/bin/codesign", "-d", "-vvv", file).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := serviceManifest(os.Getuid(), info)
		if err != nil {
			t.Fatal(err)
		}
		return manifest
	}
	installed := registration(exe)
	path, err := registeredOwner(installed, os.Getuid(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = stageOwner(t.Context(), exe, path); err != nil {
		t.Fatal(err)
	}
	other, err := registeredOwner(registration("/usr/bin/true"), os.Getuid(), dir)
	if err != nil || path == other {
		t.Fatal("missing second identity", err)
	}
	if err = verifyOwnerFile(t.Context(), path, other); err == nil {
		t.Fatal("wrong signature accepted")
	}
	if err = stageOwner(t.Context(), "/usr/bin/true", path); err == nil {
		t.Fatal("mismatched update replaced the owner")
	}
	if err = verifyOwnerFile(t.Context(), path, path); err != nil {
		t.Fatal("lost prior approval", err)
	}
	if _, err = registeredOwner(installed, os.Getuid()+1, dir); err == nil {
		t.Fatal("foreign owner accepted")
	}
}

func TestOwnerFixture(t *testing.T) {
	if os.Getenv("ORETRACE_OWNER_FIXTURE") != "yes" {
		return
	}
	err := runOwner(t.Context(), os.Stdin, os.Stdout, func(ctx context.Context, c runOptions, p profile, emit func(sessionEvent)) error {
		if !c.requireOwner || !c.tun || p.Name != "Test" {
			return errors.New("invalid request")
		}
		emit(sessionEvent{State: tunChecking})
		if c.tunSwitch != nil {
			emit(sessionEvent{State: tunSwitchReady})
			select {
			case next := <-c.tunSwitch:
				emit(sessionEvent{tunSwitched, next.ID})
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		_ = json.NewEncoder(os.Stdout).Encode(sessionEvent{failed, err.Error()})
		os.Exit(1)
	}
	os.Exit(0)
}

func TestOwnerLifecycle(t *testing.T) {
	dir := t.TempDir()
	ps, _, err := library.ParseProfiles([]byte("vless://11111111-1111-4111-8111-111111111111@de.example:443#Test"), "Test")
	if err != nil {
		t.Fatal(err)
	}
	if err = library.SaveProfiles(dir, "test", ps); err != nil {
		t.Fatal(err)
	}
	ps, err = library.LoadProfiles(dir)
	if err != nil || len(ps) != 1 {
		t.Fatal(err)
	}
	request := ownerRequest{dir, ps[0].ID, defaultProbeURL}
	fixture := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOwnerFixture$")
		cmd.Env = append(os.Environ(), "ORETRACE_OWNER_FIXTURE=yes")
		return cmd
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := fixture()
	seen := 0
	err = runOwnerClient(ctx, cmd, request, func(e sessionEvent) {
		if e.State != tunChecking {
			t.Errorf("unexpected event: %v", e)
		}
		seen++
		cancel()
	})
	if !errors.Is(err, context.Canceled) || seen != 1 || !cmd.ProcessState.Success() {
		t.Fatalf("session did not close cleanly: %v, %v", cmd.ProcessState, err)
	}
	ctx2, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	ids := make(chan profile, 1)
	var switched string
	err = runOwnerSession(ctx2, fixture(), request, ids, func(e sessionEvent) {
		switch e.State {
		case tunSwitchReady:
			ids <- profile{ID: "test-next"}
		case tunSwitched:
			switched = e.Detail
			stop()
		}
	})
	if !errors.Is(err, context.Canceled) || switched != "test-next" {
		t.Fatal("owner switch handshake", switched, err)
	}
	request.ID = "removed"
	err = runOwnerClient(t.Context(), fixture(), request, func(e sessionEvent) { t.Error("profile not revalidated") })
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatal(err)
	}
	// Lost parent: EOF must release the owner even without a signal.
	request.ID = ps[0].ID
	cmd = fixture()
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	if err = json.NewEncoder(in).Encode(request); err != nil {
		t.Fatal(err)
	}
	var e sessionEvent
	if err = json.NewDecoder(out).Decode(&e); err != nil || e.State != tunChecking {
		t.Fatal(e, err)
	}
	in.Close()
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerBrokenProtocol(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "read -r request; echo invalid; exec /bin/sleep 30")
	before := time.Now()
	err := runOwnerClient(t.Context(), cmd, ownerRequest{}, func(sessionEvent) { t.Error("invalid event forwarded") })
	if err == nil || !strings.Contains(err.Error(), "invalid") || time.Since(before) > 10*time.Second {
		t.Fatal(err)
	}
}

func TestParallelPreflight(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	live := make(chan struct{})
	dnsStarted := make(chan struct{})
	// A serial implementation deadlocks here until the test timeout.
	check := func(context.Context) httpProbeResult {
		close(live)
		select {
		case <-dnsStarted:
		case <-ctx.Done():
		}
		return httpProbeResult{status: 204}
	}
	dns := func(context.Context) error {
		close(dnsStarted)
		select {
		case <-live:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	emit := func(e sessionEvent) {
		if e.State == online {
			t.Fatal("premature success")
		}
	}
	if err := parallelPreflight(ctx, check, dns, emit, &tunStartup{}); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	ok := func(context.Context) httpProbeResult { return httpProbeResult{status: 204} }
	err := parallelPreflight(ctx, ok, func(context.Context) error { attempts++; return errUTUNDNS }, emit, &tunStartup{})
	if !errors.Is(err, errUTUNDNS) || attempts != 2 {
		t.Fatal("accepted failed DNS", err, attempts)
	}
	attempts = 0
	err = parallelPreflight(ctx, ok, func(context.Context) error {
		attempts++
		if attempts == 1 {
			return errUTUNDNS
		}
		return nil
	}, emit, &tunStartup{})
	if err != nil || attempts != 2 {
		t.Fatal("failed cold DNS recovery", err)
	}
	joined := make(chan struct{})
	err = parallelPreflight(ctx, func(context.Context) httpProbeResult { return httpProbeResult{status: 403, problem: "blocked"} }, func(c context.Context) error {
		defer close(joined)
		<-c.Done()
		return c.Err()
	}, emit, &tunStartup{})
	if err == nil || ctx.Err() != nil {
		t.Fatal("HTTP failure ignored or DNS not cancelled")
	}
	select {
	case <-joined:
	default:
		t.Fatal("DNS checker leaked")
	}
}

func TestStartupReport(t *testing.T) {
	now := time.Now()
	s := &tunStartup{started: now, mark: now, HTTP: 180, DNS: 120}
	for _, step := range []struct {
		event sessionEvent
		ms    int
	}{
		{sessionEvent{tunStarting, tunService}, 20},
		{sessionEvent{tunStarting, tunPreflight}, 50},
		{sessionEvent{tunStarting, tunHTTPCheck}, 90},
		{sessionEvent{tunStarting, tunActivate}, 270},
		{sessionEvent{tunChecking, "private"}, 300},
		{sessionEvent{online, "private"}, 460},
		{sessionEvent{online, "private"}, 980},
	} {
		s.record(step.event, now.Add(time.Duration(step.ms)*time.Millisecond))
	}
	if s.Total != 460 || s.Verify != 160 || s.Resolve != 20 || s.Helper != 30 || s.Routes != 30 || s.Core != 40 {
		t.Fatal(s)
	}
	dir := t.TempDir()
	tunReport{Stage: "HTTP via TUN", Result: "verified", Startup: s}.save(dir)
	var result strings.Builder
	printTUNReport(&result, dir)
	if !strings.Contains(result.String(), "total 460") {
		t.Fatal(result.String())
	}
}

func BenchmarkUTUNStartupChecks(b *testing.B) {
	ctx := b.Context()
	http := func(context.Context) httpProbeResult {
		time.Sleep(180 * time.Millisecond)
		return httpProbeResult{status: 204}
	}
	dns := func(context.Context) error { time.Sleep(120 * time.Millisecond); return nil }
	emit := func(sessionEvent) {}
	b.Run("serial", func(b *testing.B) {
		for b.Loop() {
			_ = preflightUTUN(ctx, http, emit)
			_ = dns(ctx)
		}
	})
	b.Run("parallel", func(b *testing.B) {
		for b.Loop() {
			_ = parallelPreflight(ctx, http, dns, emit, &tunStartup{})
		}
	})
}
