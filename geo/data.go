// Package geo provides the pinned, offline Xray routing tables.
package geo

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

//go:generate go run -mod=readonly ./index

//go:embed Loyalsoldier-Xray.zip
var archive []byte

//go:embed catalog.json
var index []byte

type catalog struct {
	Hashes map[string]string
	Counts map[string]int
}

var load = sync.OnceValue(func() catalog {
	var c catalog
	if err := json.Unmarshal(index, &c); err != nil {
		panic(err)
	}
	return c
})

// Counts returns the read-only, embedded index with Xray routing prefixes.
func Counts() map[string]int { return load().Counts }

func Version() string { return fmt.Sprintf("split-v3-%x", sha256.Sum256(index)) }

// Prepare materializes only the files needed by this session. Never use a
// filename from the zip or a user-supplied path as a destination.
func Prepare(sites, ips bool) (string, error) {
	if !sites && !ips {
		return "", nil
	}
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "oretrace-geo-")
	if err != nil {
		return "", err
	}
	for name, needed := range map[string]bool{"geosite.dat": sites, "geoip.dat": ips} {
		if !needed {
			continue
		}
		if err = extract(z, dir, name, load().Hashes[name]); err != nil {
			os.RemoveAll(dir)
			return "", fmt.Errorf("could not prepare %s: %w", name, err)
		}
	}
	return dir, nil
}
func extract(z *zip.Reader, dir, name, digest string) error {
	in, err := z.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, sum), io.LimitReader(in, 64<<20))
	closeErr := out.Close()
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sum.Sum(nil)) != digest {
		return errors.New("wrong SHA-256")
	}
	return closeErr
}
