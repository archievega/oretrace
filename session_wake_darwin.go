package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

func sleepClock() func() (time.Duration, bool) {
	// Both clocks are monotonic. Only CLOCK_MONOTONIC_RAW advances in sleep.
	return func() (time.Duration, bool) {
		var before, continuous, after unix.Timespec
		if unix.ClockGettime(unix.CLOCK_UPTIME_RAW, &before) != nil ||
			unix.ClockGettime(unix.CLOCK_MONOTONIC_RAW, &continuous) != nil ||
			unix.ClockGettime(unix.CLOCK_UPTIME_RAW, &after) != nil {
			return 0, false
		}
		// Skip a sample interrupted by scheduler latency.
		if elapsed := after.Nano() - before.Nano(); elapsed < 0 || elapsed > int64(50*time.Millisecond) {
			return 0, false
		}
		return time.Duration(continuous.Nano() - after.Nano()), true
	}
}

func newNetworkPathReader() func() (networkPath, bool) {
	return cacheNetworkPath(func() ([]byte, error) {
		return route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
	})
}

// The monitor serializes calls to this reader. Fetch returns a fresh snapshot
// on each call, allowing an identical table to reuse the previous parse.
func cacheNetworkPath(fetch func() ([]byte, error)) func() (networkPath, bool) {
	var previous []byte
	var current networkPath
	var cached bool
	return func() (networkPath, bool) {
		raw, err := fetch()
		if err != nil {
			return networkPath{}, false
		}
		if cached && bytes.Equal(raw, previous) {
			return current, true
		}
		messages, err := route.ParseRIB(route.RIBTypeRoute, raw)
		if err != nil {
			return networkPath{}, false
		}
		previous, current, cached = raw, defaultNetworkPath(messages), true
		return current, true
	}
}

func defaultNetworkPath(messages []route.Message) networkPath {
	var defaults []string
	var path networkPath
	for _, message := range messages {
		entry, ok := message.(*route.RouteMessage)
		if !ok || entry.Flags&unix.RTF_UP == 0 || entry.Flags&(unix.RTF_REJECT|unix.RTF_BLACKHOLE|unix.RTF_HOST|unix.RTF_IFSCOPE) != 0 ||
			len(entry.Addrs) <= unix.RTAX_DST || !zeroRouteAddress(entry.Addrs[unix.RTAX_DST]) {
			continue
		}
		if len(entry.Addrs) > unix.RTAX_NETMASK {
			mask := entry.Addrs[unix.RTAX_NETMASK]
			if mask != nil && !zeroRouteAddress(mask) {
				continue
			}
		}
		var gateway route.Addr
		switch entry.Addrs[unix.RTAX_DST].(type) {
		case *route.Inet4Addr:
			if path.ipv4 == 0 || entry.Index < path.ipv4 {
				path.ipv4 = entry.Index
			}
		case *route.Inet6Addr:
			if path.ipv6 == 0 || entry.Index < path.ipv6 {
				path.ipv6 = entry.Index
			}
		}
		if len(entry.Addrs) > unix.RTAX_GATEWAY {
			gateway = entry.Addrs[unix.RTAX_GATEWAY]
		}
		var source route.Addr
		if len(entry.Addrs) > unix.RTAX_IFA {
			source = entry.Addrs[unix.RTAX_IFA]
		}
		defaults = append(defaults, fmt.Sprintf("%d:%#v:%#v:%#v", entry.Index, entry.Addrs[unix.RTAX_DST], gateway, source))
	}
	slices.Sort(defaults)
	path.key = strings.Join(slices.Compact(defaults), "|")
	path.available = len(defaults) != 0
	return path
}

func zeroRouteAddress(address route.Addr) bool {
	switch value := address.(type) {
	case *route.Inet4Addr:
		return value.IP == [4]byte{}
	case *route.Inet6Addr:
		return value.IP == [16]byte{}
	default:
		return false
	}
}
