package main

import (
	"bytes"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise the actual helper's route builder, replacing the process launcher
// with an in-memory recorder. This fixture never runs route or opens a utun.
func testUTUNRoutes(t *testing.T) []netip.Prefix {
	t.Helper()
	const fixture = `
#undef main
static int record(char *const a[]) {
    if (strcmp(a[0], "/sbin/route") || strcmp(a[1], "-qn") || strcmp(a[2], "add") ||
        strcmp(a[3], strchr(a[5], ':') ? "-inet6" : "-inet") || strcmp(a[4], "-net") ||
        strcmp(a[6], "-interface") || strcmp(a[7], "utunTest") || a[8])
        return -1;
    puts(a[5]);
    return 0;
}
static int calls;
static int reject(char *const a[]) { return ++calls == 3 ? -1 : 0; }
int main(void) {
    if (!install_routes("utunTest", reject) || calls != 3) return 1;
    return install_routes("utunTest", record);
}
`
	path := filepath.Join(t.TempDir(), "routes")
	cmd := exec.CommandContext(t.Context(), "/usr/bin/clang", "-framework", "Security", "-framework", "CoreFoundation", "-framework", "SystemConfiguration", "-x", "c", "-", "-o", path)
	cmd.Stdin = bytes.NewReader(bytes.Join([][]byte{[]byte("#define main unused_main"), serviceSource, []byte(fixture)}, []byte("\n")))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile helper fixture: %v %s", err, output)
	}
	output, err := exec.CommandContext(t.Context(), path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var prefixes []netip.Prefix
	for _, s := range strings.Fields(string(output)) {
		p := netip.MustParsePrefix(s)
		if p != p.Masked() {
			t.Fatalf("non-canonical route %v", p)
		}
		for _, prev := range prefixes {
			if prev.Overlaps(p) {
				t.Fatalf("overlapping routes %v and %v", prev, p)
			}
		}
		prefixes = append(prefixes, p)
	}
	return prefixes
}

func TestDarwinTunnelLeavesPhysicalDefaultReachable(t *testing.T) {
	routes := testUTUNRoutes(t)
	// XNU rt_lookup_common falls back to node_lookup_default when the
	// longest match belongs to another interface and no scoped route exists.
	viaTunnel := func(routes []netip.Prefix, addr netip.Addr) bool {
		for _, p := range routes {
			if p.Contains(addr) {
				return true
			}
		}
		return false
	}
	old := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/1"), netip.MustParsePrefix("128.0.0.0/1"), netip.MustParsePrefix("::/1"), netip.MustParsePrefix("8000::/1")}
	for _, key := range []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Unspecified()} {
		if !viaTunnel(old, key) || viaTunnel(routes, key) {
			t.Fatalf("physical default key %v shadowed", key)
		}
	}
	// Both ends of every first-byte IPv4 and first-word IPv6 range. A
	// more specific LAN route always wins over the entries under test.
	for i := 0; i <= 65535; i++ {
		v6 := [16]byte{byte(i >> 8), byte(i)}
		for _, fill := range []byte{0, 255} {
			for j := 2; j < len(v6); j++ {
				v6[j] = fill
			}
			if viaTunnel(routes, netip.AddrFrom16(v6)) != (i != 0) {
				t.Fatalf("IPv6 coverage at %x", i)
			}
			if i <= 255 && viaTunnel(routes, netip.AddrFrom4([4]byte{byte(i), fill, fill, fill})) != (i != 0) {
				t.Fatalf("IPv4 coverage at %d", i)
			}
		}
	}
}
