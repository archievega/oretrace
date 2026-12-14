package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/unix"

	"oretrace/internal/library"
	"oretrace/internal/netwatch"
)

func TestTUNChoiceAndPortal(t *testing.T) {
	m := tuiModel{
		config:      runOptions{systemProxy: true},
		tuiLibrary:  tuiLibrary{home: true},
		tuiSession:  tuiSession{state: sessionEvent{State: offline}},
		tuiViewport: tuiViewport{width: 120, height: 26},
	}
	m.handleKey(tea.KeyPressMsg{Code: 'е', Text: "е"})
	if m.config.systemProxy || !m.config.tun || m.cancel != nil || !strings.Contains(m.View().Content, "Portal · TUN") {
		t.Fatal("Russian T did not select TUN")
	}
	m.state = sessionEvent{State: online}
	m.cancel = func() {}
	m.handleKey(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if !m.config.tun || !strings.Contains(m.View().Content, "TUN verified") || strings.Contains(m.View().Content, "127.0.0.1:") {
		t.Fatal("unexpected active TUN state")
	}
	if utunSource(net.ParseIP("127.0.0.1")) || !utunSource(net.ParseIP("198.18.0.1")) || !utunSource(net.ParseIP("fd74:6f72:6500::1")) {
		t.Fatal("wrong TUN source check")
	}
}

func TestTUNProfilePreservesPoolAndTLS(t *testing.T) {
	profiles, _, err := library.ParseProfiles([]byte(sampleSubscription), "Fixture")
	if err != nil {
		t.Fatal(err)
	}
	p := profiles[0]
	pinned, err := prepareUTUNProfile(t.Context(), p, func(_ context.Context, p profile, _ string) (netip.Addr, error) {
		if p.Endpoint == "first.example:443" {
			return netip.MustParseAddr("192.0.2.1"), nil
		}
		return netip.MustParseAddr("192.0.2.2"), nil
	})
	if err != nil || len(pinned.Pool.Members) != 2 || pinned.Pool.Fallback != 1 {
		t.Fatal("lost pool", err)
	}
	cfg, err := utunConfig(pinned, defaultProbeURL, "utun99", 49123, url.UserPassword("test", "pass"))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"protocol":"tun"`, `"serverName":"first.example"`, `"address":"192.0.2.2"`, `"autoOutboundsInterface":"auto"`, `"fallbackTag":"member-initial-1"`} {
		if !bytes.Contains(cfg, []byte(part)) {
			t.Fatal("missing", part)
		}
	}
	var session sessionConfig
	if err := json.Unmarshal(cfg, &session); err != nil || session.Routing == nil || len(session.Routing.Rules) != 2 || session.Routing.Rules[0]["outboundTag"] != "oretrace-dns" || session.Routing.Rules[1]["balancerTag"] != "auto-initial" || len(session.Outbounds) != 4 {
		t.Fatal("DNS must precede pool routing")
	}
	if xray := os.Getenv("ORETRACE_TEST_XRAY"); xray != "" {
		cmd := exec.CommandContext(t.Context(), xray, "run", "-test", "-config", "stdin:")
		cmd.Stdin = bytes.NewReader(cfg)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pool config: %v %s", err, out)
		}
	}
	if !bytes.Contains(p.Outbound, []byte("first.example")) {
		t.Fatal("mutated saved profile")
	}
	partial, err := prepareUTUNProfile(t.Context(), p, func(_ context.Context, p profile, _ string) (netip.Addr, error) {
		if p.Endpoint == "first.example:443" {
			return netip.Addr{}, errors.New("timeout")
		}
		return netip.MustParseAddr("192.0.2.2"), nil
	})
	if err != nil || len(partial.Pool.Members) != 1 || partial.Pool.Fallback != 0 {
		t.Fatal("unreachable member broke pool", err)
	}
}

func TestUTUNWorkerProcess(t *testing.T) {
	if os.Getenv("ORETRACE_WORKER_FIXTURE") == "1" {
		if der := os.Getenv("ORETRACE_FIXTURE_CA"); der != "" {
			raw, _ := base64.StdEncoding.DecodeString(der)
			cert, err := x509.ParseCertificate(raw)
			if err != nil {
				os.Exit(1)
			}
			roots := x509.NewCertPool()
			roots.AddCert(cert)
			x509.SetFallbackRoots(roots)
		}
		os.Exit(runUTUNWorker())
	}
}

func startTestUTUN(t *testing.T, config string, env ...string) *os.File {
	return startControlledUTUN(t, config, nil, env...)
}
func startControlledUTUN(t *testing.T, config string, control *coreControl, env ...string) *os.File {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the worker must be unprivileged")
	}
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	local := os.NewFile(uintptr(pair[0]), "test-device")
	t.Cleanup(func() { local.Close() })
	remote := os.NewFile(uintptr(pair[1]), "worker-device")
	defer remote.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUTUNWorkerProcess$")
	cmd.Env = append(os.Environ(), "ORETRACE_WORKER_FIXTURE=1")
	cmd.Env = append(cmd.Env, env...)
	cmd.ExtraFiles = []*os.File{remote}
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		input.Close()
		if err := cmd.Wait(); err != nil {
			t.Error("worker failed to exit on owner EOF", err)
		}
	})
	if !json.Valid([]byte(config)) {
		t.Fatal("bad fixture")
	}
	if _, err = fmt.Fprintln(input, config); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		if scanner.Text() == "ready" {
			break
		}
	}
	if scanner.Text() != "ready" {
		t.Fatal("core did not start")
	}
	if control == nil {
		go io.Copy(io.Discard, output)
	} else {
		*control = func(change coreChange) bool {
			if err := json.NewEncoder(input).Encode(change); err != nil {
				t.Fatal(err)
			}
			for scanner.Scan() {
				switch scanner.Text() {
				case "oretrace-ok":
					return true
				case "oretrace-rejected":
					return false
				}
			}
			t.Fatal("no worker response")
			return false
		}
	}
	return local
}

func sendTestUDP(t *testing.T, local *os.File, dst [4]byte, port uint16, payload []byte) {
	t.Helper()
	frame := []byte{0, 0, 0, unix.AF_INET, 0x45, 0, 0, 0, 0, 1, 0, 0, 64, 17, 0, 0, 198, 18, 0, 1, 0, 0, 0, 0, 0xab, 0xcd, 0, 0, 0, 0, 0, 0}
	frame = append(frame, payload...)
	copy(frame[20:24], dst[:])
	binary.BigEndian.PutUint16(frame[6:], uint16(len(frame)-4))
	binary.BigEndian.PutUint16(frame[26:], port)
	binary.BigEndian.PutUint16(frame[28:], uint16(len(payload)+8))
	var sum uint32
	for i := 4; i < 24; i += 2 {
		sum += uint32(binary.BigEndian.Uint16(frame[i:]))
	}
	for sum > 65535 {
		sum = sum>>16 + sum&65535
	}
	binary.BigEndian.PutUint16(frame[14:], ^uint16(sum))
	if _, err := local.Write(frame); err != nil {
		t.Fatal(err)
	}
}

func readTestUDP(t *testing.T, local *os.File) []byte {
	t.Helper()
	fds := []unix.PollFd{{Fd: int32(local.Fd()), Events: unix.POLLIN}}
	if n, err := unix.Poll(fds, 3000); err != nil || n != 1 {
		t.Fatal("no reply", err)
	}
	buf := make([]byte, 1500)
	n, err := local.Read(buf)
	if err != nil || n < 32 || buf[3] != unix.AF_INET || buf[13] != 17 {
		t.Fatal("bad UDP reply", err)
	}
	return buf[:n]
}

// Real Xray packet path over a datagram socket pair. No utun, admin rights,
// DNS requests or route changes. Only the loopback echo server is reachable.
func TestUTUNPacketRoundTrip(t *testing.T) {
	echo, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	config := fmt.Sprintf(`{"log":{"loglevel":"none"},"inbounds":[{"protocol":"tun","settings":{"name":"utun99","mtu":1280}}],"outbounds":[{"protocol":"freedom","settings":{"redirect":%q}}]}`, echo.LocalAddr().String())
	local := startTestUTUN(t, config)
	sendTestUDP(t, local, [4]byte{192, 0, 2, 1}, 0x1234, []byte("ping"))
	buf := make([]byte, 1500)
	echo.SetDeadline(time.Now().Add(2 * time.Second))
	n, src, err := echo.ReadFromUDP(buf)
	if err != nil || string(buf[:n]) != "ping" {
		t.Fatal("missing datagram", err)
	}
	if _, err = echo.WriteToUDP([]byte("pong"), src); err != nil {
		t.Fatal(err)
	}
	reply := readTestUDP(t, local)
	if !bytes.Equal(reply[16:20], []byte{192, 0, 2, 1}) || !bytes.Equal(reply[32:], []byte("pong")) {
		t.Fatal("wrong packet")
	}

}

func TestVerifiedTUNSurvivesLongOutageAfterCoreReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dev := &utunDevice{done: make(chan struct{})}
		state := &sessionRecovery{monitor: netwatch.Monitor{Sample: func() netwatch.Snapshot {
			return netwatch.Snapshot{Valid: true, PathAvailable: true, PathReadable: true}
		}}}
		for _, delay := range []time.Duration{0, time.Minute} {
			ctx, cancel := context.WithCancel(t.Context())
			err := watchUTUN(ctx, dev, state, func() {}, func(e sessionEvent) {
				if e.State == online {
					cancel()
				}
			}, func(context.Context) sessionEvent {
				time.Sleep(delay)
				return sessionEvent{online, "HTTP 204"}
			}, 25*time.Second)
			cancel()
			if errors.Is(err, errUTUNUnverified) || !state.verified {
				t.Fatalf("lost the original TUN after %s: %v", delay, err)
			}
		}
	})
}

func TestUTUNInitialFailureAndHelperLoss(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost bool
		want error
	}{{"unverified", false, errUTUNUnverified}, {"helper exit", true, errUTUNLost}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			dev := &utunDevice{done: make(chan struct{})}
			monitor := netwatch.Monitor{Sample: func() netwatch.Snapshot {
				return netwatch.Snapshot{Valid: true, PathAvailable: true, PathReadable: true}
			}}
			if tc.lost {
				close(dev.done)
			}
			err := watchUTUN(ctx, dev, &sessionRecovery{monitor: monitor}, func() {}, func(e sessionEvent) {
				if e.State == online {
					t.Fatal("unverified tunnel marked online")
				}
			}, func(ctx context.Context) sessionEvent {
				return sessionEvent{State: unreachable}
			}, 50*time.Millisecond)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestUTUNHandleTransferAndActivation(t *testing.T) {
	for i, reply := range []byte{'Y', 'D', 'R', 'Y'} {
		pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		files := [2]*os.File{os.NewFile(uintptr(pair[0]), "client"), os.NewFile(uintptr(pair[1]), "server")}
		connections := [2]*net.UnixConn{}
		for i, f := range files {
			conn, err := net.FileConn(f)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			connections[i] = conn.(*net.UnixConn)
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		if _, _, err := connections[1].WriteMsgUnix([]byte{'F'}, unix.UnixRights(int(r.Fd())), nil); err != nil {
			t.Fatal(err)
		}
		r.Close()
		fd, err := receiveUTUN(connections[0])
		if err != nil {
			t.Fatal(err)
		}
		defer fd.Close()
		w.Write([]byte("X"))
		var test [1]byte
		if _, err := fd.Read(test[:]); err != nil || test[0] != 'X' {
			t.Fatal("descriptor lost", err)
		}
		dev := utunDevice{conn: connections[0], file: fd}
		want := []byte{'A'}
		if i == 3 {
			dev.guardIP = net.ParseIP("fd74:6f72:6755:0102:0304:0506:0708:090a")
			want = []byte{'G', 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
		}
		connections[1].Write([]byte{reply})
		err = dev.activate()
		if (err == nil) != (reply == 'Y') || dev.active != (reply == 'Y') {
			t.Fatal("wrong activation result", err)
		}
		got := make([]byte, len(want))
		connections[1].SetReadDeadline(time.Now().Add(time.Second))
		if _, err := io.ReadFull(connections[1], got); err != nil || !bytes.Equal(got, want) {
			t.Fatal("missing activation request")
		}
	}
}

// A real DNS query enters through the private preflight socket and a second
// one through the simulated utun. Only a TCP/TLS loopback exit is available.
func TestUTUNDoH(t *testing.T) {
	queries := make(chan string, 8)
	doh := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.URL.Path != "/dns-query" {
			t.Error("wrong DoH request")
			return
		}
		body, err := io.ReadAll(r.Body)
		var q dnsmessage.Message
		if err != nil || q.Unpack(body) != nil || len(q.Questions) != 1 {
			t.Error("invalid DoH query")
			return
		}
		question := q.Questions[0]
		select {
		case queries <- question.Name.String():
		default:
			t.Error("unexpected DNS retries")
		}
		q.Response = true
		q.RecursionAvailable = true
		q.Additionals = nil
		q.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: 10},
			Body:   &dnsmessage.AResource{A: [4]byte{192, 0, 2, 12}},
		}}
		reply, err := q.Pack()
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/dns-message")
		_, _ = w.Write(reply)
	}))
	doh.EnableHTTP2 = true
	doh.StartTLS()
	t.Cleanup(doh.Close)
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	backend := &url.URL{Scheme: "socks5h", Host: l.Addr().String(), User: url.UserPassword("test", "pass")}
	outbound := fmt.Sprintf(`{"protocol":"freedom","settings":{"redirect":%q}}`, doh.Listener.Addr().String())
	raw, err := utunConfig(profile{Outbound: json.RawMessage(outbound)}, defaultProbeURL, "utun99", l.Addr().(*net.TCPAddr).Port, backend.User)
	if err != nil {
		t.Fatal(err)
	}
	// Disable the real interface controller for the fake device. Only the
	// configured exit can reach the server, not a local DoH shortcut.
	raw = bytes.ReplaceAll(raw, []byte(`"autoOutboundsInterface":"auto",`), nil)
	raw = bytes.ReplaceAll(raw, []byte("https://1.1.1.1/"), []byte("https://127.0.0.1:1/"))
	raw = bytes.ReplaceAll(raw, []byte("https://1.0.0.1/"), []byte("https://127.0.0.1:2/"))
	l.Close()
	local := startTestUTUN(t, string(raw), "GODEBUG=x509usefallbackroots=1", "ORETRACE_FIXTURE_CA="+base64.StdEncoding.EncodeToString(doh.Certificate().Raw))
	if err := checkUTUNDNS(t.Context(), backend); err != nil {
		t.Fatal(err)
	}
	select {
	case name := <-queries:
		if name != "www.gstatic.com." {
			t.Fatal("unexpected preflight name", name)
		}
	default:
		t.Fatal("preflight bypassed DoH")
	}
	q := dnsmessage.Message{Header: dnsmessage.Header{ID: 426, RecursionDesired: true}, Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("lab.example."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
	payload, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	sendTestUDP(t, local, [4]byte{1, 0, 0, 1}, 53, payload)
	reply := readTestUDP(t, local)
	var a dnsmessage.Message
	if !bytes.Equal(reply[16:20], []byte{1, 0, 0, 1}) || binary.BigEndian.Uint16(reply[24:]) != 53 || a.Unpack(reply[32:]) != nil || a.ID != 426 || !a.Response || len(a.Answers) != 1 {
		t.Fatal("wrong DNS response", a)
	}
	answer, ok := a.Answers[0].Body.(*dnsmessage.AResource)
	if !ok || answer.A != [4]byte{192, 0, 2, 12} {
		t.Fatal("wrong DNS record", a)
	}
}

func TestTUNReportRedaction(t *testing.T) {
	dir := t.TempDir()
	var report tunReport
	report.advance(sessionEvent{tunStarting, tunDNSCheck})
	report.advance(sessionEvent{tunStarting, "secret"})
	report.Result = "failed"
	report.save(dir)
	var out bytes.Buffer
	printTUNReport(&out, dir)
	if !strings.Contains(out.String(), tunDNSCheck) || strings.Contains(out.String(), "secret") {
		t.Fatal("wrong TUN report")
	}
	report.advance(sessionEvent{unreachable, tunDNSFailure})
	if report.Stage != tunDNSFailure {
		t.Fatal("missing DNS failure")
	}
	report.advance(sessionEvent{unreachable, tunReset})
	report.finish(true, context.Canceled)
	if report.Stage != tunReset || report.Result != "stopped (failed)" {
		t.Fatal("lost last failed probe")
	}
	report.advance(sessionEvent{online, "secret"})
	report.save(dir)
	out.Reset()
	printTUNReport(&out, dir)
	if !strings.Contains(out.String(), "verified") || strings.Contains(out.String(), "secret") || strings.Contains(out.String(), tunDNSFailure) {
		t.Fatal("stale or unsafe report")
	}
}
