package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type socksRoute struct {
	ctx              context.Context
	proxy            *url.URL
	verifyConnection func(uint64) bool
	verifiedAt       uint64
}

// Each accepted client stays on the backend chosen for its SOCKS negotiation.
type socksFrontend struct {
	route atomic.Pointer[socksRoute]
}

func (s *socksFrontend) serve(listener *net.TCPListener, listenerFailed chan<- error) {
	var clients sync.WaitGroup
	defer clients.Wait()
	for {
		client, err := listener.AcceptTCP()
		if err != nil {
			// The controller must see this before waiting for live relays.
			listenerFailed <- err
			return
		}
		route := s.route.Load()
		if route == nil || route.ctx.Err() != nil {
			client.Close()
			continue
		}
		clients.Go(func() { relaySOCKS(client, route) })
	}
}

func relaySOCKS(client *net.TCPConn, route *socksRoute) {
	defer client.Close()
	stopClient := context.AfterFunc(route.ctx, func() { _ = client.Close() })
	defer stopClient()
	if err := client.SetDeadline(time.Now().Add(localSOCKSTimeout)); err != nil {
		return
	}
	var greeting [2]byte
	var methods [255]byte
	if _, err := io.ReadFull(client, greeting[:]); err != nil || greeting[0] != 5 {
		return
	}
	offered := methods[:greeting[1]]
	if _, err := io.ReadFull(client, offered); err != nil {
		return
	}
	if !slices.Contains(offered, byte(0)) {
		_, _ = client.Write([]byte{5, 0xff})
		return
	}
	backend, err := dialAuthenticatedSOCKS(route.ctx, route.proxy)
	if err != nil {
		return
	}
	defer backend.Close()
	stopBackend := context.AfterFunc(route.ctx, func() { _ = backend.Close() })
	defer stopBackend()
	if _, err := client.Write([]byte{5, 0}); err != nil {
		return
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		return
	}

	var upstream sync.WaitGroup
	upstream.Go(func() {
		if _, err := io.Copy(backend, client); err != nil {
			_ = backend.Close()
		}
		_ = backend.CloseWrite()
	})
	if _, err := io.Copy(client, backend); err != nil {
		_ = client.Close()
	}
	_ = client.CloseWrite()
	upstream.Wait()
}

func dialAuthenticatedSOCKS(ctx context.Context, proxy *url.URL) (*net.TCPConn, error) {
	ctx, cancel := context.WithTimeout(ctx, localSOCKSTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", proxy.Host)
	if err != nil {
		return nil, errors.New("could not reach the private SOCKS5 backend")
	}
	tcp := conn.(*net.TCPConn)
	deadline, _ := ctx.Deadline()
	stop := context.AfterFunc(ctx, func() { _ = tcp.Close() })
	if err := tcp.SetDeadline(deadline); err == nil && authenticateSOCKS(tcp, proxy.User) &&
		tcp.SetDeadline(time.Time{}) == nil && stop() && ctx.Err() == nil {
		return tcp, nil
	}
	stop()
	tcp.Close()
	return nil, errors.New("private SOCKS5 backend authentication failed")
}

func authenticateSOCKS(conn net.Conn, credentials *url.Userinfo) bool {
	if _, err := conn.Write([]byte{5, 1, 2}); err != nil {
		return false
	}
	var response [2]byte
	if _, err := io.ReadFull(conn, response[:]); err != nil || response != [2]byte{5, 2} {
		return false
	}
	user := credentials.Username()
	password, _ := credentials.Password()
	request := make([]byte, 0, len(user)+len(password)+3)
	request = append(request, 1, byte(len(user)))
	request = append(request, user...)
	request = append(request, byte(len(password)))
	request = append(request, password...)
	if _, err := conn.Write(request); err != nil {
		return false
	}
	_, err := io.ReadFull(conn, response[:])
	return err == nil && response == [2]byte{1, 0}
}
