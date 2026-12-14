package wifilogin

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The Wi-Fi service supplies both the interface and its own DNS servers.
// Never use the supplemental TUN resolver to find a hotel's local login host.
func wifiDialer(r Request) (wifiDial, error) {
	iface, err := net.InterfaceByIndex(r.Index)
	if err != nil || !strings.HasPrefix(iface.Name, "en") || iface.Flags&net.FlagUp == 0 {
		return nil, errors.New("Wi-Fi unavailable")
	}
	var servers []string
	for _, s := range r.DNS {
		ip, err := netip.ParseAddr(s)
		if err != nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
			continue
		}
		if ip.Is6() && ip.IsLinkLocalUnicast() {
			ip = ip.WithZone(iface.Name)
		} else if ip.Zone() != "" {
			continue
		}
		servers = append(servers, netip.AddrPortFrom(ip, 53).String())
	}
	if len(servers) == 0 {
		return nil, errors.New("Wi-Fi DNS unavailable")
	}
	bound := net.Dialer{Timeout: 5 * time.Second, Control: func(network, _ string, conn syscall.RawConn) error {
		level, option := unix.IPPROTO_IP, unix.IP_BOUND_IF
		if strings.HasSuffix(network, "6") {
			level, option = unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF
		}
		var bindErr error
		if err := conn.Control(func(fd uintptr) { bindErr = unix.SetsockoptInt(int(fd), level, option, r.Index) }); err != nil {
			return err
		}
		return bindErr
	}}
	var next atomic.Uint64
	resolver := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		server := servers[(next.Add(1)-1)%uint64(len(servers))]
		return bound.DialContext(ctx, network, server)
	}}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var ips []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			ips = []netip.Addr{ip}
		} else {
			ips, err = resolver.LookupNetIP(ctx, "ip", strings.TrimSuffix(host, ".")+".")
			if err != nil {
				return nil, err
			}
		}
		for _, ip := range ips {
			if !wifiAddress(ip) {
				continue
			}
			conn, err := bound.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, errors.New("Wi-Fi destination unavailable")
	}, nil
}
