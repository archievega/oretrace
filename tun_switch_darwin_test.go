package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"oretrace/internal/library"
	"oretrace/internal/netwatch"
)

func TestTUNSwitchGate(t *testing.T) {
	for _, scenario := range []string{"ok", "bad GET", "changed before commit", "changed during verification", "bad final GET"} {
		t.Run(scenario, func(t *testing.T) {
			current := netwatch.Snapshot{Valid: true, PathReadable: true, PathAvailable: true, Generation: 1}
			m := netwatch.Monitor{Sample: func() netwatch.Snapshot { return current }, Verify: func(g uint64) bool { return current.Generation == g }}
			var actions []string
			e, err := switchTUN(t.Context(), m, func(c coreChange) bool { actions = append(actions, c.Action); return true },
				func(context.Context) (coreChange, error) { return coreChange{Action: "stage"}, nil },
				func(context.Context) error {
					if scenario == "changed before commit" {
						current.Generation++
					}
					if scenario == "bad GET" {
						return io.EOF
					}
					return nil
				},
				func(context.Context) sessionEvent {
					if scenario == "changed during verification" {
						current.Generation++
					}
					if scenario == "bad final GET" {
						return sessionEvent{State: unreachable}
					}
					return sessionEvent{State: online}
				})
			want := "stage commit rollback"
			if scenario == "ok" {
				want = "stage commit confirm"
			} else if scenario == "bad GET" || scenario == "changed before commit" {
				want = "stage rollback"
			}
			if err != nil || strings.Join(actions, " ") != want || (e.State == online) != (scenario == "ok") {
				t.Fatal(actions, e, err)
			}
		})
	}
}

func TestTUNSwitchWakeCancelsCheck(t *testing.T) {
	events := make(chan struct{}, 1)
	r := sessionRecovery{monitor: netwatch.Monitor{Events: events}}
	r.switchProfile = func(ctx context.Context, _ profile) (sessionEvent, error) {
		events <- struct{}{}
		<-ctx.Done()
		return sessionEvent{}, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, changed, err := r.switchOnCurrentPath(ctx, profile{})
	if !changed || err != context.Canceled || ctx.Err() != nil {
		t.Fatal(changed, err)
	}
}

func TestLiveTUNCoreSwitch(t *testing.T) {
	backend := func(name string) profile {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, name) }))
		t.Cleanup(srv.Close)
		return profile{Outbound: json.RawMessage(fmt.Sprintf(`{"protocol":"freedom","settings":{"redirect":%q}}`, srv.Listener.Addr().String()))}
	}
	old, next := backend("DE"), backend("FI")
	listener := func() (*url.URL, int) {
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		addr := l.Addr().(*net.TCPAddr)
		return privateSOCKSProxy(addr), addr.Port
	}
	check, port := listener()
	app, appPort := listener()
	const target = "http://127.0.0.1:1/test"
	raw, err := utunConfig(old, target, "utun99", port, check.User)
	if err != nil {
		t.Fatal(err)
	}
	var config sessionConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	config.Inbounds = append(config.Inbounds.([]any), authenticatedSOCKSInbound(appPort, app.User))
	raw, _ = json.Marshal(config)
	raw = bytes.ReplaceAll(raw, []byte(`"autoOutboundsInterface":"auto",`), nil)
	var change coreControl
	startControlledUTUN(t, string(raw), &change)
	get := func(proxy *url.URL, keep bool) func(string) {
		tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: !keep}
		t.Cleanup(tr.CloseIdleConnections)
		client := http.Client{Transport: tr, Timeout: 2 * time.Second}
		return func(want string) {
			t.Helper()
			res, err := client.Get(target)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || string(b) != want {
				t.Fatalf("got %q want %q err %v", b, want, err)
			}
		}
	}
	established, fresh, candidate := get(app, true), get(app, false), get(check, false)
	established("DE")
	for i, action := range []string{"rollback", "confirm"} {
		if i == 1 {
			next.Pool = &library.RoutePool{Members: []json.RawMessage{next.Outbound, next.Outbound}}
		}
		plan, err := tunPlan(next, target, "", 0, nil, fmt.Sprint(i), nil)
		if err != nil || !change(coreChange{Action: "stage", Config: plan}) {
			t.Fatal("stage", err)
		}
		fresh("DE")
		candidate("FI")
		if !change(coreChange{Action: "commit"}) {
			t.Fatal("commit")
		}
		fresh("FI")
		if !change(coreChange{Action: action}) {
			t.Fatal(action)
		}
		established("DE")
		if action == "rollback" {
			fresh("DE")
		} else {
			fresh("FI")
		}
	}

	// Candidate DoH must go through the private candidate path, without
	// relying on the active profile's resolver. All exits redirect locally.
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/generate_204" {
			w.WriteHeader(204)
			return
		}
		var query dnsmessage.Message
		raw, err := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/dns-query" || err != nil || query.Unpack(raw) != nil || len(query.Questions) != 1 {
			t.Error("unexpected candidate request")
			w.WriteHeader(400)
			return
		}
		query.Response = true
		query.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: query.Questions[0].Name, Class: dnsmessage.ClassINET},
			Body:   &dnsmessage.AResource{A: [4]byte{192, 0, 2, 99}},
		}}
		answer, err := query.Pack()
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/dns-message")
		w.Write(answer)
	}))
	defer tlsServer.Close()
	tlsCandidate := profile{Outbound: json.RawMessage(fmt.Sprintf(`{"protocol":"freedom","settings":{"redirect":%q}}`, tlsServer.Listener.Addr().String()))}
	plan, err := tunPlan(tlsCandidate, target, "", 0, nil, "tls", nil)
	if err != nil || !change(coreChange{Action: "stage", Config: plan}) {
		t.Fatal("stage TLS", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	transport := func(ctx context.Context) *http.Transport {
		tr := probeTransport(ctx, check)
		tr.TLSClientConfig = tlsServer.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		tr.TLSClientConfig.ServerName = "127.0.0.1"
		return tr
	}
	ip, err := lookupNode(ctx, transport(ctx), "www.gstatic.com", dnsmessage.TypeA)
	if err != nil || ip.String() != "192.0.2.99" {
		t.Fatal(ip, err)
	}
	_, timing := timedGET(ctx, time.Now(), func(c context.Context) httpProbeResult {
		return requestProbe(c, transport(c), defaultProbeURL, "SOCKS5")
	})
	if timing.Status != 204 || timing.TCP < 0 || timing.TLSStart < timing.TCP || timing.TLSReady < timing.TLSStart || timing.Sent < timing.TLSReady || timing.FirstByte < timing.Sent {
		t.Fatal(timing)
	}
	fresh("FI")
	if !change(coreChange{Action: "rollback"}) {
		t.Fatal("rollback TLS")
	}
}
