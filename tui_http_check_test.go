package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"oretrace/internal/config"
)

func TestHTTPCheckDetailsShowOnlyLatencyOnSuccess(t *testing.T) {
	m := tuiModel{
		tuiLibrary: tuiLibrary{profiles: []profile{{ID: "de"}}, httpChecks: make(map[string]profileHTTPCheck)},
	}
	for _, status := range []int{200, 204} {
		m.httpChecks["de"] = httpCheckOutcome("de", httpProbeResult{status: status, elapsed: 74 * time.Millisecond})
		lines := m.serverDetailsLines(48)
		if got := lines[len(lines)-1]; got != "HTTP ping  74 ms" {
			t.Fatalf("unexpected ping detail: %q", got)
		}
	}
}

func TestHTTPCheckSlowChunksOverlapWithBoundedGETs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var count, active, cores atomic.Int32
		batch := httpProbeBatch{slots: make(chan struct{}, httpCheckWorkers)}
		batch.probe = func(_ context.Context, proxy *url.URL, _ string) httpProbeResult {
			if active.Add(1) > httpCheckWorkers {
				t.Error("too many parallel GETs")
			}
			defer active.Add(-1)
			if proxy.Host == "slow" {
				time.Sleep(probeTimeout)
			} else {
				time.Sleep(10 * time.Millisecond)
			}
			return httpProbeResult{status: 204}
		}
		start := time.Now()
		runCheckChunks(ctx, make([]profile, 480), func(chunk []profile) {
			if cores.Add(1) > 2 {
				t.Error("too many simultaneous chunks")
			}
			defer cores.Add(-1)
			routes := make([]httpCheckRoute, len(chunk))
			for i := range routes {
				routes[i].proxy = &url.URL{}
			}
			routes[0].proxy.Host = "slow"
			batch.probeHTTPRoutes(ctx, ctx, "", routes, func(profileHTTPCheck) { count.Add(1) })
		})
		t.Logf("%d GETs, one 8s stall per 48 profiles: %s", count.Load(), time.Since(start))
		if count.Load() != 480 || time.Since(start) >= 45*time.Second {
			t.Fatal("slow chunk blocked progress")
		}
	})
}

func TestHTTPCheckParallelLocalCores(t *testing.T) {
	xray := os.Getenv("ORETRACE_TEST_XRAY")
	if xray == "" {
		t.Skip("set ORETRACE_TEST_XRAY to test with a local Xray executable")
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	profiles := make([]profile, 2*httpCheckChunkSize)
	for i := range profiles {
		profiles[i] = profile{ID: fmt.Sprint(i), Outbound: []byte(`{"protocol":"freedom"}`)}
	}
	results := make(chan profileHTTPCheck, len(profiles))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	runProfileHTTPChecks(ctx, runOptions{Settings: config.Settings{Xray: xray, ProbeURL: server.URL}}, profiles, func(r profileHTTPCheck) { results <- r })
	close(results)
	seen := map[string]bool{}
	for r := range results {
		if !r.ok || seen[r.id] {
			t.Fatal("failed or duplicate result", r)
		}
		seen[r.id] = true
	}
	if len(seen) != len(profiles) || int(requests.Load()) != len(profiles) {
		t.Fatal("expected exactly one GET per profile", len(seen), requests.Load())
	}
}

func TestHTTPCheckSelectedProfiles(t *testing.T) {
	xray := os.Getenv("ORETRACE_TEST_XRAY")
	if xray == "" {
		t.Skip("set ORETRACE_TEST_XRAY to test with a local Xray executable")
	}

	type request struct{ method, path string }
	requests := make(chan request, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- request{r.Method, r.URL.Path}
		w.Header().Set("X-Fixture-Large", strings.Repeat("x", 8192))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	var workers sync.WaitGroup
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer func() {
		cancel()
		workers.Wait()
	}()
	const sharedAddress = "127.0.0.1:443"
	direct := []byte(`{"protocol":"freedom"}`)
	blocked := []byte(`{"protocol":"blackhole"}`)
	invalid := []byte(`{"protocol":"invalid-oretrace-fixture"}`)
	m := tuiModel{
		ctx: ctx, workers: &workers, config: runOptions{Settings: config.Settings{Xray: xray, ProbeURL: server.URL + "/check"}},
		tuiLibrary: tuiLibrary{
			profiles: []profile{
				{ID: "duplicate-a", Name: "Visible", Endpoint: sharedAddress, Outbound: direct, CollectionID: "one", Group: "One"},
				{ID: "duplicate-b", Name: "Visible", Endpoint: sharedAddress, Outbound: blocked, CollectionID: "one", Group: "One"},
				{ID: "invalid", Name: "Visible invalid", Endpoint: sharedAddress, Outbound: invalid, CollectionID: "one", Group: "One"},
				{ID: "hidden", Name: "Excluded", Endpoint: sharedAddress, Outbound: direct, CollectionID: "one", Group: "One"},
				{ID: "other", Name: "Visible", Endpoint: sharedAddress, Outbound: direct, CollectionID: "two", Group: "Two"},
			},
		},
		tuiSession:  tuiSession{state: sessionEvent{State: offline}},
		tuiViewport: tuiViewport{width: 108, height: 28},
	}
	m.rebuildCollections()
	m.selectCollection("one")
	m.setProfileFilter("visible")

	next, cmd := m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = next.(tuiModel)
	if m.httpBatch == nil || len(m.httpBatch.previous) != 3 {
		t.Fatal("expected three separate checks in the filtered collection")
	}
	for cmd != nil {
		next, cmd = m.Update(cmd())
		m = next.(tuiModel)
	}

	pass, fail := m.httpChecks["duplicate-a"], m.httpChecks["duplicate-b"]
	if !pass.ok || !strings.HasSuffix(pass.label, " ms") || fail.ok || fail.label != "Failed" {
		t.Fatalf("profiles sharing an address should be checked independently: %+v", m.httpChecks)
	}
	if m.httpChecks["invalid"].label != "Core" || m.httpChecks["hidden"].label != "" || m.httpChecks["other"].label != "" {
		t.Fatalf("unexpected result for invalid or out-of-scope profiles: %+v", m.httpChecks)
	}
	if len(requests) != 1 {
		t.Fatalf("expected one GET through the working profile, received %d requests", len(requests))
	}
	if got := <-requests; got.method != "GET" || got.path != "/check" {
		t.Fatalf("unexpected HTTP check: %+v", got)
	}
	visible := ansi.Strip(m.View().Content)
	if !strings.Contains(visible, "HTTP ping · 1/3 OK") || !strings.Contains(visible, "P HTTP ping") {
		t.Fatal("the screen omitted the completed HTTP summary or hotkey")
	}
}

func TestHTTPCheckBatchAppliesBufferedResultsOnCancel(t *testing.T) {
	stream := make(chan profileHTTPCheck, 2)
	stream <- profileHTTPCheck{id: "success", label: "42 ms", ok: true}
	stream <- profileHTTPCheck{id: "failure", label: "HTTP 503"}
	close(stream)

	previous := profileHTTPCheck{id: "unfinished", label: "87 ms", ok: true}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := tuiModel{
		ctx: ctx,
		tuiLibrary: tuiLibrary{
			httpBatch: &httpCheckBatch{cancel: cancel, stream: stream, stopping: true, previous: map[string]profileHTTPCheck{
				"success": {}, "failure": {}, "unfinished": previous,
			}},
			httpChecks: map[string]profileHTTPCheck{
				"success": {label: httpCheckPending}, "failure": {label: httpCheckPending}, "unfinished": {label: httpCheckPending},
			},
		},
	}

	event := readHTTPCheck(ctx, stream)().(httpCheckEvent)
	if len(event.results) != 2 || !event.done {
		t.Fatalf("expected the final results and close in one message: %+v", event)
	}
	stale := httpCheckEvent{stream: make(chan profileHTTPCheck), results: event.results, done: true}
	if cmd := m.handleHTTPCheck(stale); cmd != nil || m.httpBatch.finished != 0 {
		t.Fatalf("an earlier batch changed the active batch: %+v", m.httpBatch)
	}
	if cmd := m.handleHTTPCheck(event); cmd != nil || m.httpBatch != nil {
		t.Fatal("canceled batch did not finish")
	}
	if m.httpChecks["success"].label != "42 ms" || m.httpChecks["failure"].label != "HTTP 503" ||
		m.httpChecks["unfinished"] != previous || !strings.Contains(m.httpNote, "2/3 checked") {
		t.Fatalf("completed results or the previous measurement were lost: %+v · %s", m.httpChecks, m.httpNote)
	}
}

func TestHTTPSortHoldsRowsDuringBatchAndKeepsDuplicateSelected(t *testing.T) {
	m := tuiModel{
		ctx: t.Context(),
		tuiLibrary: tuiLibrary{
			profiles: []profile{
				{ID: "fra-a", Name: "Frankfurt", Endpoint: "first.example:443"},
				{ID: "fra-b", Name: "Frankfurt", Endpoint: "second.example:443"},
				{ID: "fra-c", Name: "Frankfurt", Endpoint: "third.example:443"},
				{ID: "untested", Name: "Frankfurt"},
				{ID: "error", Name: "Frankfurt"},
			},
			httpChecks: map[string]profileHTTPCheck{
				"fra-a": {ok: true, milliseconds: 80, label: "80 ms"},
				"fra-b": {ok: true, milliseconds: 40, label: "40 ms"},
				"fra-c": {ok: true, milliseconds: 40, label: "40 ms"},
				"error": {label: "HTTP 503"},
			},
		},
	}
	expectOrder := func(expected string) {
		t.Helper()
		var ids []string
		for _, p := range m.filtered() {
			ids = append(ids, p.ID)
		}
		if got := strings.Join(ids, " "); got != expected {
			t.Fatalf("order = %q, want %q", got, expected)
		}
	}
	m.rebuildCollections()
	m.cursor = 1
	next, _ := m.Update(tea.KeyPressMsg{Code: 'S', Text: "S"})
	m = next.(tuiModel)
	const oldOrder = "fra-b fra-c fra-a untested error"
	expectOrder(oldOrder)

	results := make(chan profileHTTPCheck)
	m.httpBatch = &httpCheckBatch{cancel: func() {}, stream: results, sortByHTTP: true, previous: map[string]profileHTTPCheck{
		"fra-a": m.httpChecks["fra-a"], "fra-b": m.httpChecks["fra-b"], "fra-c": m.httpChecks["fra-c"],
	}}
	m.handleHTTPCheck(httpCheckEvent{stream: results, results: []profileHTTPCheck{
		{id: "fra-a", ok: true, milliseconds: 10, label: "10 ms"},
		{id: "fra-b", ok: true, milliseconds: 65, label: "65 ms"},
	}})
	expectOrder(oldOrder)
	m.setProfileFilter("frankfurt")
	expectOrder(oldOrder)
	m.handleNavigation("down", 0)
	m.handleNavigation("down", 0)
	selected := m.filtered()[m.cursor]

	m.handleHTTPCheck(httpCheckEvent{stream: results, done: true})
	expectOrder("fra-a fra-c fra-b untested error")
	if current := m.filtered()[m.cursor]; current.ID != selected.ID || current.Endpoint != "first.example:443" || m.cursor != 0 {
		t.Fatalf("cursor moved to another Frankfurt: %+v", current)
	}
}

func TestHTTPSortingRequestedDuringPingIsAppliedAfterBatch(t *testing.T) {
	m := tuiModel{
		ctx: t.Context(),
		tuiLibrary: tuiLibrary{
			profiles: []profile{
				{ID: "first", Name: "Duplicate"}, {ID: "second", Name: "Duplicate"},
			},
			httpChecks: make(map[string]profileHTTPCheck),
		},
	}
	stream := make(chan profileHTTPCheck)
	m.httpBatch = &httpCheckBatch{cancel: func() {}, stream: stream, previous: map[string]profileHTTPCheck{"first": {}, "second": {}}}
	m.toggleHTTPSort()
	m.handleHTTPCheck(httpCheckEvent{stream: stream, results: []profileHTTPCheck{
		{id: "second", ok: true, milliseconds: 19, label: "19 ms"},
	}})
	if m.sortByHTTP || m.filtered()[0].ID != "first" {
		t.Fatal("S reordered the rows before P finished")
	}
	m.handleHTTPCheck(httpCheckEvent{stream: stream, done: true})
	if !m.sortByHTTP || m.filtered()[0].ID != "second" || m.filtered()[m.cursor].ID != "first" {
		t.Fatal("S did not apply on completion or changed the selected profile")
	}
	m.toggleHTTPSort()
	if m.sortByHTTP || m.filtered()[0].ID != "first" || m.cursor != 0 {
		t.Fatal("a second S did not restore subscription order while keeping the selection")
	}
}

func TestHTTPCheckMissingCoreRestoresResults(t *testing.T) {
	var workers sync.WaitGroup
	m := renderFixture("servers")
	m.ctx, m.workers = t.Context(), &workers
	m.config.Xray = t.TempDir() + "/missing"
	m.config.ProbeURL = "http://probe.invalid"
	before := maps.Clone(m.httpChecks)
	selected := m.filtered()[m.cursor].ID
	cmd := m.toggleHTTPCheck()
	if cmd == nil || m.httpBatch == nil {
		t.Fatal("lookup did not run as a background task")
	}
	next, _ := m.Update(cmd())
	workers.Wait()
	m = next.(tuiModel)
	if m.httpBatch != nil || !maps.Equal(m.httpChecks, before) || m.httpNote != "HTTP ping needs Xray · Check --xray" || m.filtered()[m.cursor].ID != selected {
		t.Fatal("missing core lost prior results, selection or status")
	}
}
