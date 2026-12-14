// Command index regenerates the embedded catalog from the verified release.
package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/xtls/xray-core/common/geodata"
	"google.golang.org/protobuf/proto"
	"io"
	"os"
	"strings"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	z, err := zip.OpenReader("Loyalsoldier-Xray.zip")
	must(err)
	defer z.Close()
	read := func(name string) []byte {
		f, e := z.Open(name)
		must(e)
		defer f.Close()
		b, e := io.ReadAll(io.LimitReader(f, 64<<20))
		must(e)
		return b
	}
	sums := strings.Fields(string(read("SHA256SUMS")))
	hashes := map[string]string{}
	if len(sums) != 4 {
		panic("expected two checksums")
	}
	for i := 0; i < len(sums); i += 2 {
		hashes[sums[i+1]] = sums[i]
	}
	counts := map[string]int{}
	add := func(kind, code string, n int) {
		key := kind + ":" + strings.ToLower(code)
		if n == 0 || counts[key] != 0 {
			panic(key)
		}
		counts[key] = n
	}
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		b := read(name)
		if hashes[name] != fmt.Sprintf("%x", sha256.Sum256(b)) {
			panic("invalid digest for " + name)
		}
		if name == "geoip.dat" {
			var ips geodata.GeoIPList
			must(proto.Unmarshal(b, &ips))
			for _, entry := range ips.Entry {
				add("geoip", entry.Code, len(entry.Cidr))
			}
		} else {
			var sites geodata.GeoSiteList
			must(proto.Unmarshal(b, &sites))
			for _, entry := range sites.Entry {
				add("geosite", entry.Code, len(entry.Domain))
			}
		}
	}
	data, err := json.Marshal(struct {
		Hashes map[string]string
		Counts map[string]int
	}{hashes, counts})
	must(err)
	must(os.WriteFile("catalog.json", data, 0644))
}
