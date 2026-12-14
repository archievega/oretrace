package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitStore(t *testing.T) {
	dir := t.TempDir()
	cmd := func(args ...string) string {
		t.Helper()
		var output bytes.Buffer
		if err := run(t.Context(), append([]string{"--config-dir", dir, "split"}, args...), strings.NewReader(""), &output, io.Discard); err != nil {
			t.Fatal(err)
		}
		return output.String()
	}
	cmd("add", "domain", "Example.ORG.")
	cmd("add", "domain", "example.org")
	cmd("add", "ip", "2001:db8::1")
	cmd("add", "app", "/Applications/Some App.app")
	got := cmd("list")
	if strings.Count(got, "example.org") != 1 || !strings.Contains(got, "2001:db8::1/128") || !strings.Contains(got, "Some App.app") {
		t.Fatal(got)
	}
	path := filepath.Join(dir, "profiles", splitFile)
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, err)
	}
	cmd("remove", "domain", "Example.org")
	if strings.Contains(cmd("list"), "example.org") {
		t.Fatal("not removed")
	}
	for _, bad := range []splitRule{{"ip", "0.0.0.0/0", "direct"}, {"ip", "::/0", "direct"}, {"ip", "10.3.2.1/8", "direct"}, {"domain", "*.org", "direct"}, {"domain", "org", "direct"}, {"domain", "https://example.org", "direct"}, {"domain", "1.2.3.4", "direct"}, {"app", "/a/../b", "direct"}, {"app", "/", "direct"}, {"app", "Telegram", "direct"}, {"outbound", "direct", "direct"}} {
		if err := splitCommand(t.Context(), dir, []string{"add", bad.Kind, bad.Value}, io.Discard); err == nil {
			t.Error(bad)
		}
	}
	if err := os.WriteFile(path, []byte(`{"Direct":[{"Kind":"ip","Value":"::/0"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSplit(dir); err == nil {
		t.Fatal("accepted invalid stored policy")
	}
}
