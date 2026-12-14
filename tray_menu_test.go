package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"oretrace/internal/library"
)

// The first menu crashes immediately after verification. Its replacement
// must see the same session and complete library before issuing Quit.
func TestTrayMenuRestartKeepsVerifiedSession(t *testing.T) {
	// Keep the socket path below the Darwin sockaddr_un limit.
	dir, err := os.MkdirTemp("/tmp", "oretrace-tray-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ps, _, err := library.ParseProfiles([]byte("vless://11111111-1111-4111-8111-111111111111@de.example:443#DE"), "Lab")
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
	client := filepath.Join(dir, "client")
	if err = os.WriteFile(client, []byte(`#!/bin/sh
trap 'echo stopped >> "$2/events"; exit 0' INT
echo "$5" >> "$2/events"
[ "$ORETRACE_TRAY_EVENTS" = 1 ] || exit 3
echo 'diagnostic before event header' >&2
echo 'oretrace-events/1'
echo '{"kind":"online","latencyMs":37}'
while true; do sleep 0.05; done
`), 0700); err != nil {
		t.Fatal(err)
	}
	const script = `
set -eu
cd "$1"
IFS= read -r line
if [ ! -f first ]; then
	printf '{"Action":"connect","ID":"%s"}\n' "$2"
	while IFS= read -r line; do
		case "$line" in
			*'"Verified":true'*) printf '%s' "$line" > first; exit 42;;
		esac
	done
else
	printf '%s' "$line" > second
	echo '{"Action":"quit"}'
fi
`
	l, err := net.Listen("unix", filepath.Join(dir, "tray.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id := ps[0].ID
	menu := &trayMenu{path: "/bin/sh", args: []string{"-c", script, "--", dir, id}}
	if err = menu.start(ctx); err != nil {
		t.Fatal(err)
	}
	network := trayNetwork{read: simulatedAvailablePath, helper: func() (bool, error) { return true, nil }}
	if err := trayLoop(ctx, l, dir, client, menu, time.Now, network); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("explicit quit was lost")
	}
	read := func(name string) trayMenuMessage {
		t.Helper()
		var msg trayMenuMessage
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	first, second := read("first"), read("second")
	if second.Detail != "37 ms" || !second.Verified || !second.Running || second.Since == 0 || first.Since != second.Since || second.ID != id ||
		second.Library == nil || len(second.Library.Servers) != 1 || second.Library.Servers[0].ID != id {
		t.Fatalf("menu did not recover: %+v", second)
	}
	events, err := os.ReadFile(filepath.Join(dir, "events"))
	if err != nil || string(events) != id+"\nstopped\n" {
		t.Fatalf("unexpected CLI starts/stops: %q, %v", events, err)
	}
}

func TestTrayMenuCrashBudget(t *testing.T) {
	var menu trayMenu
	for range 3 {
		menu.scheduleRestart()
		if menu.retry == nil {
			t.Fatal("no retry scheduled")
		}
		menu.retry = nil
	}
	menu.scheduleRestart()
	if menu.retry != nil {
		t.Fatal("unbounded crash loop")
	}
	menu.started = time.Now().Add(-2 * time.Minute)
	menu.scheduleRestart()
	if menu.retry == nil || menu.failures != 1 {
		t.Fatal("stable run did not reset budget")
	}
}

func TestTrayMenuStopUnblocksPipes(t *testing.T) {
	// Neither pipe can progress after the child has filled its command queue.
	menu := &trayMenu{path: "/bin/sh", args: []string{"-c", `while :; do echo '{"Action":"library"}'; done`}}
	if err := menu.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	menu.send(strings.Repeat("x", 1<<20))
	<-menu.commands
	done := menu.done
	menu.stop()
	select {
	case <-done:
	default:
		t.Fatal("menu not reaped")
	}
}

func TestTraySlowViewDetachesIndependently(t *testing.T) {
	views := trayViews{}
	slow, unread := net.Pipe()
	defer unread.Close()
	views.attach(t.Context(), slow, traySnapshot{})
	fast, reader := net.Pipe()
	defer reader.Close()
	views.attach(t.Context(), fast, traySnapshot{})
	defer views.detach(fast)
	decoder := json.NewDecoder(reader)
	read := func(want int64) {
		t.Helper()
		var got traySnapshot
		_ = reader.SetReadDeadline(time.Now().Add(time.Second))
		if err := decoder.Decode(&got); err != nil || got.Since != want {
			t.Fatalf("snapshot %d: %+v, %v", want, got, err)
		}
	}
	read(0)
	for i := range cap(views[slow]) + 1 {
		views.publish(traySnapshot{Since: int64(i + 1)})
		read(int64(i + 1))
	}
	if len(views) != 1 || views[fast] == nil {
		t.Fatal("expected only the stalled reader to detach")
	}
}

func TestTrayMenuBlockedSnapshotReplaysPanel(t *testing.T) {
	// This child never reads stdin. Only two messages are ever queued, well
	// below the overflow threshold, so the write watchdog must retire it.
	menu := &trayMenu{path: "/bin/sleep", args: []string{"20"}}
	if err := menu.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer menu.stop()
	menu.send(trayMenuMessage{Library: &trayLibrary{Notice: strings.Repeat("x", 1<<20)}})
	menu.publish(trayMenuMessage{ShowPanel: true}, "panel")
	select {
	case <-menu.done:
	case <-time.After(trayMenuWriteTimeout + 3*time.Second):
		t.Fatal("blocked write did not retire the menu")
	}
	menu.stop()
	if menu.pending != "panel" {
		t.Fatal("queued request was lost behind the blocked snapshot")
	}
	menu.path = "/bin/sh"
	menu.args = []string{"-c", `IFS= read -r line
case "$line" in
 *'"ShowPanel":true'*) echo '{"Action":"shown"}';;
esac`}
	if err := menu.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var s traySession
	msg := s.menuMessage(menu.pending)
	msg.Library = &trayLibrary{}
	menu.publish(msg, menu.pending)
	select {
	case cmd := <-menu.commands:
		if cmd.Action != "shown" {
			t.Fatal("replacement menu did not receive panel request")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("replacement menu did not respond")
	}
	menu.stop()
	if menu.pending != "" {
		t.Fatal("already delivered request would replay on the next restart")
	}
}

func TestTrayMenuFullQueueKeepsOpenRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	queue := make(chan trayMenuWrite, 1)
	done := make(chan struct{})
	close(done)
	menu := trayMenu{messages: queue, cancel: cancel, done: done}
	menu.send(trayMenuMessage{})
	menu.publish(trayMenuMessage{Open: true}, "open")
	if ctx.Err() == nil {
		t.Fatal("full queue did not cancel the stalled menu")
	}
	menu.stop()
	if menu.pending != "open" {
		t.Fatal("queue overflow lost the user's open request")
	}
}
