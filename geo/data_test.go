package geo

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestOfflineGeoBundle(t *testing.T) {
	if path, err := Prepare(false, false); err != nil || path != "" {
		t.Fatal("unexpected extraction")
	}
	dir, err := Prepare(true, false)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	info, err := os.Stat(filepath.Join(dir, "geosite.dat"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "geoip.dat")); !os.IsNotExist(err) {
		t.Fatal("unneeded asset")
	}
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	if err = extract(z, dir, "geoip.dat", "wrong"); err == nil {
		t.Fatal("accepted incorrect digest")
	}
}
