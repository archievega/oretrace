package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"oretrace/internal/ipc"
)

func decodeUpdates(t *testing.T, data, diag string) []sessionEvent {
	t.Helper()
	ch := make(chan trayUpdate, strings.Count(data+diag, "\n")+1)
	readTrayEvents(strings.NewReader(data), strings.NewReader(diag), ch)
	close(ch)
	var got []sessionEvent
	for u := range ch {
		got = append(got, u.event)
	}
	return got
}

func TestTrayEventCompatibility(t *testing.T) {
	const id = "1234567890abcdef"
	input := []sessionEvent{
		{starting, tunResolve}, {checking, ""}, {online, "0 ms"}, {tunSwitchReady, ""},
		{tunSwitched, id}, {online, "HTTP 204 · 57 ms"}, {tunSwitchFailed, id}, {failed, "secret"},
	}
	want := []sessionEvent{
		{tunStarting, tunResolve}, {tunChecking, ""}, {online, "0 ms"}, {tunSwitchReady, ""},
		{tunSwitched, id}, {online, "57 ms"}, {tunSwitchFailed, id}, {failed, ""},
	}
	for _, typed := range []bool{false, true} {
		var out, diag bytes.Buffer
		report, err := connectReporter(runOptions{tun: true}, profile{Name: "secret", Endpoint: "secret"}, &out, &diag, typed)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range input {
			if err := report(e); err != nil {
				t.Fatal(err)
			}
		}
		if typed && (diag.Len() != 0 || strings.Contains(out.String(), "secret") || strings.Contains(out.String(), string(tunReady))) {
			t.Fatal("display text leaked into IPC")
		}
		if !typed && (out.Len() != 0 || !strings.HasPrefix(diag.String(), "secret · secret\n") || !strings.Contains(diag.String(), "TUN verified — 0 ms\n")) {
			t.Fatal("changed CLI output")
		}
		if got := decodeUpdates(t, out.String(), diag.String()); !reflect.DeepEqual(got, want) {
			t.Fatalf("typed=%v got %+v", typed, got)
		}
	}
}

func TestTrayEventRejectsDiagnostics(t *testing.T) {
	for _, header := range []string{ipc.Header, "oretrace-events/99"} {
		data := header + "\nTUN verified — 33 ms\n" + strings.Join([]string{
			"{\"kind\":\"online\",\"latencyMs\":-1}", "{\"kind\":\"switched\",\"profileId\":\"secret\"}",
			"{\"kind\":\"online\",\"reason\":\"secret\"}", "{\"kind\":\"future\"}", "{\"kind\":\"online\",\"latencyMs\":5}", "{\"kind\":\"online\"}"}, "\n")
		got := decodeUpdates(t, data, "warning\n"+strings.Repeat("x", 70000)+"\n")
		if header == ipc.Header {
			if !reflect.DeepEqual(got, []sessionEvent{{online, "5 ms"}, {online, ""}}) {
				t.Fatalf("events %+v", got)
			}
		} else if len(got) != 0 {
			t.Fatal("unknown protocol accepted")
		}
	}
}

func TestTrayLegacyDiagnostics(t *testing.T) {
	got := decodeUpdates(t, "", "banner\nSOCKS5 verified — 7 ms\n"+strings.Repeat("x", 70000)+"\nTUN verified — 8 ms\n")
	if !reflect.DeepEqual(got, []sessionEvent{{online, "8 ms"}}) {
		t.Fatal(got)
	}
}
