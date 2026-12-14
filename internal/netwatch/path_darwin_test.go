package netwatch

import (
	"bytes"
	"encoding/binary"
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

	if defaultNetworkPath([]route.Message{prefix, &blocked, &scoped}).Available {
		t.Fatal("counted a non-default prefix or rejecting route as a network path")
	}
	if got, next := defaultNetworkPath([]route.Message{wifi}), defaultNetworkPath([]route.Message{hotspot}); !got.Available || !next.Available || got == next {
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
	if !ok || !wifi.Available {
		t.Fatalf("initial route = %+v, %v", wifi, ok)
	}
	raw = encode(1)
	if repeated, ok := read(); !ok || repeated != wifi {
		t.Fatalf("identical route = %+v, %v", repeated, ok)
	}
	err = errors.New("routing table unavailable")
	if path, ok := read(); ok || path.Available {
		t.Fatalf("routing table error returned a path: %+v, %v", path, ok)
	}
	raw, err = nil, nil
	if path, ok := read(); !ok || path.Available {
		t.Fatalf("empty table = %+v, %v", path, ok)
	}
	raw = encode(2)
	if hotspot, ok := read(); !ok || !hotspot.Available || hotspot == wifi {
		t.Fatalf("changed gateway = %+v, %v", hotspot, ok)
	}
}
func routeFixture(t testing.TB, host byte) []byte {
	t.Helper()
	r := route.RouteMessage{
		Version: unix.RTM_VERSION, Type: unix.RTM_GET, Flags: unix.RTF_UP, Index: 4,
		Addrs: []route.Addr{&route.Inet4Addr{IP: [4]byte{0, 0, 0, host}}, &route.Inet4Addr{IP: [4]byte{192, 0, 2, 1}}, &route.Inet4Addr{}, nil, nil, &route.Inet4Addr{IP: [4]byte{192, 0, 2, 11}}},
	}
	raw, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	// x/net adds scratch space to outgoing Darwin messages. Keep only the
	// header and four IPv4 sockaddrs as returned in a routing table dump.
	raw = raw[:unix.SizeofRtMsghdr+4*unix.SizeofSockaddrInet4]
	binary.NativeEndian.PutUint16(raw, uint16(len(raw)))
	return raw
}

func TestPathTableOnlyIgnoresIrrelevantMetadata(t *testing.T) {
	host, gateway := routeFixture(t, 1), routeFixture(t, 0)
	original := append(bytes.Clone(host), gateway...)
	next := bytes.Clone(original)
	record := next[len(host):]
	// rtm_use and rmx_pksent change with traffic on the same connection.
	next[28]++
	record[72]++
	if !samePathTable(next, original) {
		t.Fatal("counter churn invalidated route cache")
	}
	const header, addr = unix.SizeofRtMsghdr, unix.SizeofSockaddrInet4
	// Same-length edits to the second route must be detected even when
	// counters in the first one change at the same time.
	for _, offset := range []int{
		0, 2, 3, 4, 12, // size, version, kind, interface, address mask
		header + 4, header + addr + 4, header + 2*addr + 4, header + 3*addr + 4,
	} {
		record[offset] ^= 1
		if samePathTable(next, original) {
			t.Errorf("missed change at offset %d", offset)
		}
		record[offset] ^= 1
	}
	for _, flag := range []uint32{unix.RTF_UP, unix.RTF_HOST, unix.RTF_IFSCOPE, unix.RTF_BLACKHOLE, unix.RTF_REJECT} {
		binary.NativeEndian.PutUint32(record[8:], unix.RTF_UP^flag)
		if samePathTable(next, original) {
			t.Errorf("ignored flag %#x", flag)
		}
	}
	binary.NativeEndian.PutUint32(record[8:], unix.RTF_UP)
	for _, size := range []uint16{0, unix.SizeofRtMsghdr - 1, 65535} {
		a, b := bytes.Clone(next), bytes.Clone(original)
		binary.NativeEndian.PutUint16(a, size)
		binary.NativeEndian.PutUint16(b, size)
		if samePathTable(a, b) {
			t.Errorf("accepted corrupt length %d", size)
		}
	}
}

func BenchmarkPathCounterChurn(b *testing.B) {
	var raw []byte
	for i := range 250 {
		raw = append(raw, routeFixture(b, byte(i))...)
	}
	// The first table remains cached on a hit. Alternate two different
	// traffic snapshots, neither of which matches that initial table.
	tables := [3][]byte{raw, bytes.Clone(raw), bytes.Clone(raw)}
	tables[1][28] = 1
	tables[2][28] = 2
	i := 0
	read := cacheNetworkPath(func() ([]byte, error) {
		data := tables[i]
		i = 1 + i%2
		return data, nil
	})
	if path, ok := read(); !ok || !path.Available {
		b.Fatal("bad fixture")
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := read(); !ok {
			b.Fatal("read failed")
		}
	}
}
