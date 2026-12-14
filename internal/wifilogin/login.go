// Package wifilogin manages a short-lived sign-in session for captive portals.
package wifilogin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sent only over the private menu pipes. Never include these in a tray
// snapshot, CLI status, persisted session or a command line.
type Request struct {
	ID     string
	Index  int
	DNS    []string
	Manual bool
}

type Reply struct {
	LoginID, Result string
	Port            int    `json:",omitempty"`
	Password        string `json:",omitempty"`
	Alternate       bool   `json:",omitempty"`
}

type wifiDial func(context.Context, string, string) (net.Conn, error)

const wifiTestURL = "http://captive.apple.com/hotspot-detect.html"
const wifiAlternateURL = "http://www.gstatic.com/generate_204"

// Inspect only the fixed connectivity check. Redirects and login pages
// must be handled by the browser, never followed by the detector.
func wifiCheck(ctx context.Context, dial wifiDial, target string) string {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	req.Header.Set("Cache-Control", "no-cache")
	transport := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 32768,
		DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
			return dial(ctx, network, addr)
		}}
	defer transport.CloseIdleConnections()
	res, err := transport.RoundTrip(req)
	if err != nil {
		return "unknown"
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 204:
		if target == wifiAlternateURL {
			return "online"
		}
	case 301, 302, 303, 307, 308:
		if dest, err := res.Location(); err == nil && (dest.Scheme == "http" || dest.Scheme == "https") && dest.Host != "" {
			return "login"
		}
	case 511:
		return "login"
	case 200:
		data, err := io.ReadAll(io.LimitReader(res.Body, 8192))
		if err != nil {
			return "unknown"
		}
		data = bytes.ToLower(bytes.TrimSpace(data))
		if target == wifiTestURL && (bytes.Equal(data, []byte("success")) || (len(data) < 512 && bytes.Contains(data, []byte("<title>success</title>")) && bytes.Contains(data, []byte("<body>success</body>")))) {
			return "online"
		}
		if bytes.Contains(data, []byte("<html")) || bytes.Contains(data, []byte("<form")) || bytes.Contains(data, []byte("<script")) {
			return "login"
		}
	}
	return "unknown"
}

type Login struct {
	id      string
	cancel  context.CancelFunc
	replies <-chan Reply
}

func (l *Login) ID() string            { return l.id }
func (l *Login) Replies() <-chan Reply { return l.replies }

func (l *Login) Stop() {
	if l.cancel != nil {
		l.cancel()
	}
	*l = Login{}
}

func (l *Login) Start(parent context.Context, r Request) {
	l.Stop()
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	replies := make(chan Reply, 2)
	*l = Login{id: r.ID, cancel: cancel, replies: replies}
	go func() {
		defer cancel()
		dial, err := wifiDialer(r)
		if err != nil {
			replies <- Reply{LoginID: r.ID, Result: "unknown"}
			return
		}
		result := serveWiFiLogin(ctx, r, dial, replies)
		replies <- Reply{LoginID: r.ID, Result: result}
	}()
}

func serveWiFiLogin(ctx context.Context, r Request, dial wifiDial, replies chan<- Reply) string {
	target := wifiTestURL
	result := wifiCheck(ctx, dial, target)
	// Some venues allow Apple's check before sign-in. Only an explicit
	// menu request may try the second origin over plain HTTP.
	if r.Manual && result != "login" && ctx.Err() == nil {
		target = wifiAlternateURL
		result = wifiCheck(ctx, dial, target)
	}
	if result == "online" || (result != "login" && !r.Manual) || ctx.Err() != nil {
		return result
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return "unknown"
	}
	ctx, cancel := context.WithCancel(ctx)
	password := rand.Text()
	var clients sync.WaitGroup
	// Close existing streams as well as the listener on sleep, network
	// change, dismissal, timeout, or loss of the menu process.
	defer clients.Wait()
	defer cancel()
	defer ln.Close()
	slots := make(chan struct{}, 32)
	clients.Go(func() {
		defer cancel()
		for {
			c, err := ln.AcceptTCP()
			if err != nil {
				return
			}
			select {
			case slots <- struct{}{}:
				clients.Go(func() {
					defer func() { <-slots }()
					serveWiFiStream(ctx, c, password, dial)
				})
			default:
				c.Close()
			}
		}
	})
	replies <- Reply{LoginID: r.ID, Result: "login", Port: ln.Addr().(*net.TCPAddr).Port, Password: password, Alternate: target == wifiAlternateURL}
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return "closed"
		case <-time.After(4 * time.Second):
		}
		if ctx.Err() != nil {
			break
		}
		if wifiCheck(ctx, dial, target) == "online" {
			return "online"
		}
	}
	return "closed"
}

func serveWiFiStream(ctx context.Context, c *net.TCPConn, password string, dial wifiDial) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if c.SetDeadline(time.Now().Add(12*time.Second)) != nil {
		return
	}
	addr, err := wifiDestination(c, password)
	if err != nil {
		return
	}
	remote, err := dial(ctx, "tcp", addr)
	reply := []byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	if err != nil {
		reply[1] = 4
		_, _ = c.Write(reply)
		return
	}
	defer remote.Close()
	stopRemote := context.AfterFunc(ctx, func() { remote.Close() })
	defer stopRemote()
	if _, err = c.Write(reply); err != nil || c.SetDeadline(time.Time{}) != nil {
		return
	}
	var upstream sync.WaitGroup
	upstream.Go(func() {
		_, err := io.Copy(remote, c)
		if tcp, ok := remote.(*net.TCPConn); ok && err == nil {
			tcp.CloseWrite()
		} else {
			remote.Close()
		}
	})
	_, _ = io.Copy(c, remote)
	c.Close()
	remote.Close()
	upstream.Wait()
}

// Only authenticated SOCKS5 CONNECT. Never support BIND, UDP or a
// no-auth fallback, even when requested by another local application.
func wifiDestination(c io.ReadWriter, password string) (string, error) {
	denied := errors.New("invalid Wi-Fi login connection")
	var b [255]byte
	read := func(n int) bool { _, err := io.ReadFull(c, b[:n]); return err == nil }
	if !read(2) || b[0] != 5 {
		return "", denied
	}
	n := int(b[1])
	if !read(n) || bytes.IndexByte(b[:n], 2) < 0 {
		_, _ = c.Write([]byte{5, 255})
		return "", denied
	}
	if _, err := c.Write([]byte{5, 2}); err != nil {
		return "", err
	}
	if !read(2) || b[0] != 1 || int(b[1]) != len("oretrace") || !read(len("oretrace")) || string(b[:len("oretrace")]) != "oretrace" ||
		!read(1) || int(b[0]) != len(password) || !read(len(password)) || subtle.ConstantTimeCompare(b[:len(password)], []byte(password)) != 1 {
		_, _ = c.Write([]byte{1, 1})
		return "", denied
	}
	if _, err := c.Write([]byte{1, 0}); err != nil {
		return "", err
	}
	if !read(4) || b[0] != 5 || b[1] != 1 || b[2] != 0 {
		return "", denied
	}
	var host string
	switch b[3] {
	case 1:
		if !read(4) {
			return "", denied
		}
		host = net.IP(b[:4]).String()
	case 4:
		if !read(16) {
			return "", denied
		}
		host = net.IP(b[:16]).String()
	case 3:
		if !read(1) || b[0] == 0 {
			return "", denied
		}
		n := int(b[0])
		if !read(n) {
			return "", denied
		}
		host = string(b[:n])
		if strings.ContainsAny(host, "\x00%/[]:") {
			return "", denied
		}
	default:
		return "", denied
	}
	if !read(2) {
		return "", denied
	}
	port := int(binary.BigEndian.Uint16(b[:2]))
	if port != 80 && port != 443 && port < 1024 {
		return "", denied
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func wifiAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.Zone() == "" && ip.IsGlobalUnicast() && ip != netip.MustParseAddr("198.18.0.1") && ip != netip.MustParseAddr("fd74:6f72:6500::1")
}
