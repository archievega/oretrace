package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptrace"
	"path/filepath"
	"sync/atomic"
	"time"

	"oretrace/internal/privatefile"
)

// All marks are offsets in ms from the beginning of this attempt. Negative
// means that phase was not reached. Never store destinations or raw errors.
type probeTiming struct {
	Start, TCP, TLSStart, TLSReady, Sent, FirstByte, Elapsed int64
	Status                                                   int
	Result                                                   string
}

func timedGET(ctx context.Context, start time.Time, probe func(context.Context) httpProbeResult) (httpProbeResult, probeTiming) {
	now := time.Now()
	var tcp, handshake, ready, sent, first atomic.Int64
	mark := func(v *atomic.Int64) { v.CompareAndSwap(0, time.Since(now).Nanoseconds()+1) }
	trace := &httptrace.ClientTrace{
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				mark(&tcp)
			}
		},
		TLSHandshakeStart: func() { mark(&handshake) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				mark(&ready)
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				mark(&sent)
			}
		},
		GotFirstResponseByte: func() { mark(&first) },
	}
	r := probe(httptrace.WithClientTrace(ctx, trace))
	ms := func(v *atomic.Int64) int64 {
		if n := v.Load(); n > 0 {
			return (n - 1) / 1e6
		}
		return -1
	}
	t := probeTiming{Start: now.Sub(start).Milliseconds(), TCP: ms(&tcp), TLSStart: ms(&handshake), TLSReady: ms(&ready), Sent: ms(&sent), FirstByte: ms(&first), Elapsed: time.Since(now).Milliseconds(), Status: r.status}
	switch {
	case ctx.Err() == context.Canceled:
		t.Result = "cancelled"
	case r.timedOut:
		t.Result = "timeout"
	case r.transportFailure:
		t.Result = "transport"
	case r.problem == probeCertificateFailure:
		t.Result = "certificate"
	case r.problem != "" || r.status < 200 || r.status >= 300:
		t.Result = "rejected"
	default:
		t.Result = "ok"
	}
	return r, t
}

const tunHistoryFile = "tun-history.json"

type tunRecord struct {
	At           time.Time
	Kind, Result string
	Startup      *tunStartup
}

func tunHistory(dir string) []tunRecord {
	var items []tunRecord
	if data, err := privatefile.Read(filepath.Join(dir, tunHistoryFile)); err == nil {
		_ = json.Unmarshal(data, &items)
	}
	return items
}
func saveTunRecord(dir, kind, result string, s *tunStartup) {
	if dir == "" {
		return
	}
	items := tunHistory(dir)
	if len(items) >= 32 {
		items = items[len(items)-31:]
	}
	items = append(items, tunRecord{time.Now(), kind, result, s})
	_ = privatefile.WriteJSON(dir, tunHistoryFile, items)
}
func printAttempts(w io.Writer, s *tunStartup) {
	for i, t := range s.Attempts {
		fmt.Fprintf(w, "  GET %d +%d ms · %s · HTTP %d · TCP %d · TLS start %d ready %d · sent %d · first byte %d · elapsed %d ms\n", i+1, t.Start, t.Result, t.Status, t.TCP, t.TLSStart, t.TLSReady, t.Sent, t.FirstByte, t.Elapsed)
	}
}
func printTunHistory(w io.Writer, dir string) {
	items := tunHistory(dir)
	if len(items) == 0 {
		fmt.Fprintln(w, "No recorded TUN sessions yet.")
	}
	for _, item := range items {
		if s := item.Startup; s != nil {
			fmt.Fprintf(w, "%s · %s · %s · total %d ms · geo %d · resolve %d · helper %d · core %d · HTTP %d · DNS %d · routes %d · verify %d\n", item.At.Format(time.RFC3339), item.Kind, item.Result, s.Total, s.GeoData, s.Resolve, s.Helper, s.Core, s.HTTP, s.DNS, s.Routes, s.Verify)
			printAttempts(w, s)
		}
	}
	printLastResume(w, dir)
}
