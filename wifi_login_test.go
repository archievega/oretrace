package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWiFiDetection(t *testing.T) {
	for _, c := range []struct {
		code                 int
		location, body, want string
	}{
		{200, "", "<HTML><HEAD><TITLE>Success</TITLE></HEAD><BODY>Success</BODY></HTML>\n", "online"},
		{200, "", "<html><form name='login'></form></html>", "login"},
		{302, "http://hotel.example/login", "", "login"},
		{302, "data:text/plain,bad", "", "unknown"},
		{511, "", "", "login"},
		{503, "", "<html>error</html>", "unknown"},
		{200, "", "upstream timeout", "unknown"},
	} {
		t.Run(fmt.Sprint(c.code, c.want), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Host != "captive.apple.com" || r.URL.Path != "/hotspot-detect.html" {
					t.Error("wrong probe")
				}
				if c.location != "" {
					w.Header().Set("Location", c.location)
				}
				w.WriteHeader(c.code)
				io.WriteString(w, c.body)
			}))
			defer server.Close()
			var calls atomic.Int32
			got := wifiCheck(t.Context(), func(ctx context.Context, network, addr string) (net.Conn, error) {
				calls.Add(1)
				return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
			}, wifiTestURL)
			if got != c.want || calls.Load() != 1 {
				t.Fatal(got, calls.Load())
			}
		})
	}
}

func TestWiFiSignIn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	var visits atomic.Int32
	var verified atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hotspot-detect.html" {
			if verified.Load() {
				io.WriteString(w, "Success")
				return
			}
			http.Redirect(w, r, "http://hotel.example:8080/signin", 302)
			return
		}
		visits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html><head><title>Login fixture</title></head><body>Hotel</body></html>")
	}))
	defer server.Close()
	var dials atomic.Int32
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	replies := make(chan wifiReply, 2)
	done := make(chan string, 1)
	go func() { done <- serveWiFiLogin(ctx, wifiRequest{ID: "test"}, dial, replies) }()
	var reply wifiReply
	select {
	case reply = <-replies:
	case result := <-done:
		t.Fatal(result)
	}
	if reply.Result != "login" || reply.Password == "" || reply.Port == 0 {
		t.Fatal("missing protected proxy")
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(reply.Port))
	proxy := &url.URL{Scheme: "socks5h", Host: addr}
	if probeHTTP(ctx, proxy, wifiTestURL).problem == "" {
		t.Fatal("anonymous client accepted")
	}
	proxy.User = url.UserPassword("oretrace", "wrong")
	if probeHTTP(ctx, proxy, wifiTestURL).problem == "" || dials.Load() != 1 {
		t.Fatal("invalid credentials reached Wi-Fi")
	}
	proxy.User = url.UserPassword("oretrace", reply.Password)
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 3 * time.Second}
	res, err := client.Get(wifiTestURL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if visits.Load() != 1 || res.Request.URL.Host != "hotel.example:8080" {
		t.Fatal("redirect did not reach login")
	}
	if browser := os.Getenv("ORETRACE_WIFI_FIXTURE"); browser != "" {
		cmd := exec.CommandContext(ctx, browser, strconv.Itoa(reply.Port))
		cmd.Stdin = strings.NewReader(reply.Password + "\n")
		out, err := cmd.CombinedOutput()
		if err != nil || visits.Load() < 2 {
			t.Fatalf("WebKit fixture: %v %s visits=%d", err, out, visits.Load())
		}
		t.Log("WebKit reached the hotel fixture via authenticated SOCKS")
	}
	verified.Store(true)
	if result := <-done; result != "online" {
		t.Fatal(result)
	}
	if c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("listener survived login")
	}
}

func TestWiFiCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	replies := make(chan wifiReply, 2)
	done := make(chan string, 1)
	go func() {
		done <- serveWiFiLogin(ctx, wifiRequest{ID: "test", Manual: true}, func(context.Context, string, string) (net.Conn, error) { return nil, io.EOF }, replies)
	}()
	reply := <-replies
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(reply.Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cancel()
	select {
	case result := <-done:
		if result != "closed" {
			t.Fatal(result)
		}
	case <-time.After(time.Second):
		t.Fatal("did not close pending handshake")
	}
	c.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := c.Read(b[:]); err == nil || os.IsTimeout(err) {
		t.Fatal("connection not closed")
	}
}

func TestWiFiWhitelistedApple(t *testing.T) {
	var alternate atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Host {
		case "captive.apple.com":
			io.WriteString(w, "Success")
		case "www.gstatic.com":
			alternate.Add(1)
			http.Redirect(w, r, "http://hotel.example/login", 302)
		default:
			t.Error("unexpected probe")
		}
	}))
	defer server.Close()
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	replies := make(chan wifiReply, 2)
	if serveWiFiLogin(ctx, wifiRequest{ID: "auto"}, dial, replies) != "online" || alternate.Load() != 0 {
		t.Fatal("automatic login contacted alternate site")
	}
	done := make(chan string, 1)
	go func() { done <- serveWiFiLogin(ctx, wifiRequest{ID: "manual", Manual: true}, dial, replies) }()
	select {
	case reply := <-replies:
		if !reply.Alternate || reply.Result != "login" || alternate.Load() != 1 {
			t.Fatal("missed manual fallback")
		}
	case <-ctx.Done():
		t.Fatal("no sign-in window")
	}
	cancel()
	<-done
}

func TestWiFiLocalAddressesAndRetry(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1", "169.254.169.254", "198.18.0.1", "fd74:6f72:6500::1", "0.0.0.0"} {
		if wifiAddress(netip.MustParseAddr(s)) {
			t.Fatal("accepted", s)
		}
	}
	if !wifiAddress(netip.MustParseAddr("192.168.1.1")) {
		t.Fatal("hotel gateway rejected")
	}
	s := traySession{signingIn: true}
	s.Active = trayProfile{ID: "test"}
	s.Since = 1
	s.update(trayUpdate{exited: true, failed: true})
	s.checkReconnect()
	if s.retries != 1 || s.retry == nil || s.process != nil {
		t.Fatal("lost target or retried during login")
	}
	s.stop()
	s.wifiResult("online")
	if s.retries != 0 || s.Active.ID != "" {
		t.Fatal("manual stop failed")
	}
}

func TestWiFiInterruptedStartRequiresPortal(t *testing.T) {
	s := traySession{network: trayNetwork{read: func() (networkPath, bool) { return networkPath{}, true }}}
	s.Active = trayProfile{ID: "test"}
	s.wifiResult("checking")
	s.update(trayUpdate{exited: true, failed: true})
	s.wifiResult("online")
	if s.retries != 0 || s.retry != nil {
		t.Fatal("ordinary check retried a failed cold start")
	}
	s.Active = trayProfile{ID: "test"}
	s.wifiResult("checking")
	s.update(trayUpdate{exited: true, failed: true})
	s.wifiResult("login")
	s.wifiResult("online")
	if s.Active.ID != "test" || s.retries != 1 || s.Event.State != recovering {
		t.Fatal("did not preserve the interrupted profile")
	}
}
