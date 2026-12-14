package netwatch

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

const minDetectedSleep = 100 * time.Millisecond

func SleepClock() func() (time.Duration, bool) {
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

func NewPathReader() func() (Path, bool) {
	return cacheNetworkPath(func() ([]byte, error) {
		return route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
	})
}

// The monitor serializes calls to this reader. Fetch returns a fresh snapshot
// on each call, even when only traffic counters changed.
func cacheNetworkPath(fetch func() ([]byte, error)) func() (Path, bool) {
	var previous []byte
	var current Path
	var cached bool
	return func() (Path, bool) {
		raw, err := fetch()
		if err != nil {
			return Path{}, false
		}
		if cached && samePathTable(raw, previous) {
			return current, true
		}
		messages, err := route.ParseRIB(route.RIBTypeRoute, raw)
		if err != nil {
			return Path{}, false
		}
		previous, current, cached = raw, defaultNetworkPath(messages), true
		return current, true
	}
}

const pathFlags = unix.RTF_UP | unix.RTF_REJECT | unix.RTF_BLACKHOLE | unix.RTF_HOST | unix.RTF_IFSCOPE

// Darwin RTM_GET records include per-route usage and packet counters.
// Only reuse the last successful parse if every record still has the same
// framing, interface, path flags, address mask and complete sockaddr payload.
// Unrecognized records, truncation or changed routes take the normal parser.
func samePathTable(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) != len(b) {
		return false
	}
	// Darwin struct rt_msghdr, same offsets as x/net/route.parseRouteMessage.
	const (
		flags  = 8
		addrs  = 12
		header = unix.SizeofRtMsghdr
	)
	for len(a) > 0 {
		if len(a) < header || a[2] != unix.RTM_VERSION || a[3] != unix.RTM_GET || !bytes.Equal(a[:flags], b[:flags]) {
			return false
		}
		n := int(binary.NativeEndian.Uint16(a))
		if n < header || n > len(a) {
			return false
		}
		if !bytes.Equal(a[addrs:addrs+4], b[addrs:addrs+4]) || !bytes.Equal(a[header:n], b[header:n]) {
			return false
		}
		diff := binary.NativeEndian.Uint32(a[flags:]) ^ binary.NativeEndian.Uint32(b[flags:])
		if diff&pathFlags != 0 {
			return false
		}
		a, b = a[n:], b[n:]
	}
	return true
}

func defaultNetworkPath(messages []route.Message) Path {
	var defaults []string
	var path Path
	for _, message := range messages {
		entry, ok := message.(*route.RouteMessage)
		if !ok || entry.Flags&pathFlags != unix.RTF_UP ||
			len(entry.Addrs) <= unix.RTAX_DST || !ZeroRouteAddress(entry.Addrs[unix.RTAX_DST]) {
			continue
		}
		if len(entry.Addrs) > unix.RTAX_NETMASK {
			mask := entry.Addrs[unix.RTAX_NETMASK]
			if mask != nil && !ZeroRouteAddress(mask) {
				continue
			}
		}
		var gateway route.Addr
		switch entry.Addrs[unix.RTAX_DST].(type) {
		case *route.Inet4Addr:
			if path.IPv4 == 0 || entry.Index < path.IPv4 {
				path.IPv4 = entry.Index
			}
		case *route.Inet6Addr:
			if path.IPv6 == 0 || entry.Index < path.IPv6 {
				path.IPv6 = entry.Index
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
	path.Key = strings.Join(slices.Compact(defaults), "|")
	path.Available = len(defaults) != 0
	return path
}

func ZeroRouteAddress(address route.Addr) bool {
	switch value := address.(type) {
	case *route.Inet4Addr:
		return value.IP == [4]byte{}
	case *route.Inet6Addr:
		return value.IP == [16]byte{}
	default:
		return false
	}
}
