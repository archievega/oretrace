package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHelperManifest(t *testing.T) {
	hash := strings.Repeat("a", 40)
	for _, bad := range []string{"", "CDHash=", "CDHash=" + hash + "x", "CDHash=" + hash[:39] + "<"} {
		if _, err := serviceManifest(501, []byte(bad)); err == nil {
			t.Fatal("accepted invalid identity")
		}
	}
	if _, err := serviceManifest(0, []byte("CDHash="+hash)); err == nil {
		t.Fatal("accepted root")
	}
	plist, err := serviceManifest(501, []byte("CDHash="+hash))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{hash, "<integer>501</integer>", "<integer>384</integer>", serviceSocket, "--service"} {
		if !bytes.Contains(plist, []byte(part)) {
			t.Fatal("missing", part)
		}
	}
	cmd := exec.Command("/usr/bin/plutil", "-lint", "-")
	cmd.Stdin = bytes.NewReader(plist)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
}

// Exercise the installer only in a private directory. No authorization,
// system file writes, real launchctl or TUN interface.
func TestHelperInstaller(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an ordinary user")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	bin, plist, err := servicePayload(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, "/usr/bin/osacompile", "-o", filepath.Join(dir, "installer.scpt"), "-e", authorizeService)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	// Test actual quoting, base64 transport, staging and rollback. Replace
	// privileged operations before passing the script to an ordinary shell.
	script := strings.NewReplacer(
		"/Library/PrivilegedHelperTools/", "./", "/Library/LaunchDaemons/", "./",
		"/private/var/tmp/", "./", "cd /\n", "", "[ \"$(id -u)\" = 0 ]", "",
		"chown root:wheel", ":", "launchctl ", "mocklaunch ",
		"-le 100", "-le 1",
	).Replace(manageServiceScript)
	script = `mocklaunch() {
   case "$1" in
     print) test -f registered ;;
     bootout) unlink registered ;;
     bootstrap) if grep -q rejected "$3"; then return 1; fi; touch registered ;;
     *) exit 20 ;;
   esac
 }
 ` + script
	run := func(action string, manifest []byte) error {
		t.Helper()
		encode := base64.StdEncoding.EncodeToString
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script, "oretrace", action, encode(bin), encode(manifest), "verified")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("%s", out)
		}
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "verified"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run("install", plist); err != nil {
		t.Fatal(err)
	}
	broken := bytes.ReplaceAll(plist, []byte("--service"), []byte("rejected"))
	if err := run("install", broken); err == nil {
		t.Fatal("failed upgrade accepted")
	}
	if err := os.Remove(filepath.Join(dir, "verified")); err != nil {
		t.Fatal(err)
	}
	unverified := bytes.ReplaceAll(plist, []byte(ownerMarker), []byte("<!-- no handshake -->"))
	if err := run("install", unverified); err == nil {
		t.Fatal("failed handshake accepted")
	}
	for name, want := range map[string][]byte{serviceLabel: bin, serviceLabel + ".plist": plist, "registered": {}} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("rollback failed", name, err)
		}
	}
	if err := run("remove", nil); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "installer.scpt" {
		t.Fatal("incomplete cleanup", entries, err)
	}
}
