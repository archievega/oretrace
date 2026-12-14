package main

import (
	"testing"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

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
