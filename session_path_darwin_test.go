package main

import (
	"errors"
	"testing"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func TestDefaultNetworkPath(t *testing.T) {
	mask := &route.Inet4Addr{}
	wifi := &route.RouteMessage{Index: 4, Flags: unix.RTF_UP, Addrs: []route.Addr{
		&route.Inet4Addr{}, &route.Inet4Addr{IP: [4]byte{192, 0, 2, 1}}, mask,
	}}
	hotspot := &route.RouteMessage{Index: 4, Flags: unix.RTF_UP, Addrs: []route.Addr{
		&route.Inet4Addr{}, &route.Inet4Addr{IP: [4]byte{192, 0, 2, 2}}, mask,
	}}
	ipv6 := &route.RouteMessage{Index: 4, Flags: unix.RTF_UP, Addrs: []route.Addr{
		&route.Inet6Addr{}, &route.Inet6Addr{IP: [16]byte{0xfe, 0x80, 0, 1}}, &route.Inet6Addr{},
	}}
	prefix := &route.RouteMessage{Index: 4, Flags: unix.RTF_UP, Addrs: []route.Addr{
		&route.Inet4Addr{}, &route.Inet4Addr{}, &route.Inet4Addr{IP: [4]byte{255}},
	}}
	blocked := *wifi
	blocked.Flags |= unix.RTF_REJECT
	scoped := *wifi
	scoped.Flags |= unix.RTF_IFSCOPE

	if defaultNetworkPath([]route.Message{prefix, &blocked, &scoped}).available {
		t.Fatal("counted a non-default prefix or rejecting route as a network path")
	}
	if got, next := defaultNetworkPath([]route.Message{wifi}), defaultNetworkPath([]route.Message{hotspot}); !got.available || !next.available || got == next {
		t.Fatalf("failed to distinguish two networks on the same interface: %+v, %+v", got, next)
	}
	if got, reorder := defaultNetworkPath([]route.Message{wifi, ipv6}), defaultNetworkPath([]route.Message{ipv6, wifi}); got != reorder {
		t.Fatal("changing the routing-table order changed the path identity")
	}
}

func TestCacheNetworkPathReadsFreshSnapshots(t *testing.T) {
	encode := func(gateway byte) []byte {
		t.Helper()
		message := route.RouteMessage{
			Version: unix.RTM_VERSION, Type: unix.RTM_GET, Flags: unix.RTF_UP, Index: 4,
			Addrs: []route.Addr{&route.Inet4Addr{}, &route.Inet4Addr{IP: [4]byte{192, 0, 2, gateway}}, &route.Inet4Addr{}},
		}
		raw, err := message.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	raw := encode(1)
	var err error
	read := cacheNetworkPath(func() ([]byte, error) { return raw, err })
	wifi, ok := read()
	if !ok || !wifi.available {
		t.Fatalf("initial route = %+v, %v", wifi, ok)
	}
	raw = encode(1)
	if repeated, ok := read(); !ok || repeated != wifi {
		t.Fatalf("identical route = %+v, %v", repeated, ok)
	}
	err = errors.New("routing table unavailable")
	if path, ok := read(); ok || path.available {
		t.Fatalf("routing table error returned a path: %+v, %v", path, ok)
	}
	raw, err = nil, nil
	if path, ok := read(); !ok || path.available {
		t.Fatalf("empty table = %+v, %v", path, ok)
	}
	raw = encode(2)
	if hotspot, ok := read(); !ok || !hotspot.available || hotspot == wifi {
		t.Fatalf("changed gateway = %+v, %v", hotspot, ok)
	}
}

func TestUTUNRejectsOnlyGlobalVPNRoutes(t *testing.T) {
	r := &route.RouteMessage{Flags: unix.RTF_UP, Addrs: []route.Addr{&route.Inet4Addr{}, nil, &route.Inet4Addr{}}}
	if !coversInternet(r) {
		t.Fatal("missed VPN default route")
	}
	r.Addrs[2] = &route.Inet4Addr{IP: [4]byte{128}}
	if !coversInternet(r) {
		t.Fatal("missed VPN split default")
	}
	r.Addrs[0] = &route.Inet6Addr{}
	r.Addrs[2] = &route.Inet6Addr{IP: [16]byte{128}}
	if !coversInternet(r) {
		t.Fatal("missed IPv6 split default")
	}
	r.Flags |= unix.RTF_IFSCOPE
	if coversInternet(r) {
		t.Fatal("scoped Apple route would block the tunnel")
	}
	r.Flags = unix.RTF_UP
	r.Addrs[2] = &route.Inet6Addr{IP: [16]byte{255, 255}}
	if coversInternet(r) {
		t.Fatal("specific route was treated as default")
	}
}
