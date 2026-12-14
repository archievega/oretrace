package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	ownerMarker   = "<!-- oretrace-owner-v1 -->"
	serviceLabel  = "local.oretrace.utun"
	servicePlist  = "/Library/LaunchDaemons/" + serviceLabel + ".plist"
	serviceSocket = "/var/run/" + serviceLabel + ".sock"
)

//go:embed macos/utun/manage.sh
var manageServiceScript string

// Compile the source bundled in this client instead of promoting a mutable
// executable from the user's working directory to a permanent system service.
//
//go:embed macos/utun/utun.c
var serviceSource []byte

var clientHash = regexp.MustCompile(`(?m)^CDHash=([a-f0-9]{40})$`)

func serviceManifest(uid int, signingInfo []byte) ([]byte, error) {
	match := clientHash.FindSubmatch(signingInfo)
	if uid <= 0 || len(match) != 2 {
		return nil, errors.New("cannot identify signed Oretrace client")
	}
	return []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
 `+ownerMarker+`
 <key>Label</key><string>%[1]s</string>
 <key>ProgramArguments</key><array>
  <string>/Library/PrivilegedHelperTools/%[1]s</string>
  <string>--service</string><string>%[2]d</string><string>%[3]s</string>
 </array>
 <key>ThrottleInterval</key><integer>1</integer>
 <key>Sockets</key><dict><key>Control</key><dict>
  <key>SockPathName</key><string>%[4]s</string>
  <key>SockPathOwner</key><integer>%[2]d</integer>
  <key>SockPathMode</key><integer>384</integer>
 </dict></dict>
</dict></plist>
`, serviceLabel, uid, match[1], serviceSocket)), nil
}

func servicePayload(ctx context.Context) ([]byte, []byte, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	info, err := exec.CommandContext(ctx, "/usr/bin/codesign", "-d", "-vvv", exe).CombinedOutput()
	if err != nil {
		return nil, nil, errors.New("cannot read Oretrace signature")
	}
	plist, err := serviceManifest(os.Getuid(), info)
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "oretrace-build-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "helper")
	cmd := exec.CommandContext(ctx, "/usr/bin/clang", "-O2", "-Wall", "-Wextra", "-Werror", "-framework", "Security", "-framework", "CoreFoundation", "-framework", "SystemConfiguration", "-x", "c", "-", "-o", path)
	cmd.Stdin = bytes.NewReader(serviceSource)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "TMPDIR=" + dir}
	if err = cmd.Run(); err != nil {
		return nil, nil, errors.New("cannot compile the TUN helper · check Xcode Command Line Tools")
	}
	binary, err := os.ReadFile(path)
	return binary, plist, err
}

const authorizeService = `on run argv
 set action to item 1 of argv
 set scriptText to quoted form of (item 2 of argv)
 set helperData to quoted form of (item 3 of argv)
 set manifestData to quoted form of (item 4 of argv)
 set receipt to quoted form of (item 5 of argv)
 set reason to "Oretrace will " & action & " its on-demand TUN helper for this Mac."
 do shell script "/bin/sh -c " & scriptText & " oretrace " & quoted form of action & " " & helperData & " " & manifestData & " " & receipt with administrator privileges with prompt reason
end run`

func serviceInstalled() (bool, error) {
	info, err := os.Lstat(servicePlist)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return false, errors.New("invalid Oretrace service registration")
	}
	return true, nil
}

func serviceCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "status" && args[0] != "install" && args[0] != "upgrade" && args[0] != "remove") {
		return errors.New("usage: oretrace helper install | status | upgrade | remove")
	}
	if os.Geteuid() == 0 {
		return errors.New("run oretrace helper as your normal user")
	}
	action := args[0]
	installed, err := serviceInstalled()
	if err != nil {
		return err
	}
	if !installed && action != "install" && action != "upgrade" {
		fmt.Fprintln(out, "TUN helper not installed · session approval required")
		return nil
	}
	lease, err := lockMacOSNetwork(ctx)
	if err != nil {
		return err
	}
	defer lease.Close()
	if installed && (action == "status" || action == "install") {
		owner, err := currentOwner(ctx)
		if err != nil {
			return err
		}
		if owner != "" {
			if err := checkOwner(ctx, owner); err != nil {
				return errors.New("TUN owner unavailable · check Login Items or run oretrace helper upgrade")
			}
			fmt.Fprintln(out, "TUN helper ready · approved owner reused")
			return nil
		}
		if action == "status" {
			if err := verifyService(ctx); err != nil {
				return err
			}
			fmt.Fprintln(out, "TUN helper ready · legacy client pin")
			return nil
		}
	}
	if action == "upgrade" {
		action = "install"
	}
	var candidate string
	var binary, manifest []byte
	if action == "install" {
		binary, manifest, err = servicePayload(ctx)
		if err != nil {
			return err
		}
		candidate, err = ownerPath(manifest)
		if err != nil {
			return err
		}
		source, err := os.Executable()
		if err != nil {
			return err
		}
		if err := stageOwner(ctx, source, candidate); err != nil {
			return err
		}
		// Migrating an already pinned copy of this exact build needs no reapproval.
		if installed && args[0] != "upgrade" && registrationMatches(candidate) && checkOwner(ctx, candidate) == nil {
			fmt.Fprintln(out, "TUN owner ready · existing approval retained")
			return nil
		}
	}
	// The privileged installer never executes a user-supplied path. It
	// retains its backup until the unprivileged owner proves the new handshake.
	receiptDir, err := os.MkdirTemp("", "oretrace-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(receiptDir)
	receipt := filepath.Join(receiptDir, "verified")
	var prior os.FileInfo
	if installed {
		prior, err = os.Lstat(servicePlist)
		if err != nil {
			return err
		}
	}
	encode := base64.StdEncoding.EncodeToString
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", authorizeService, action, manageServiceScript, encode(binary), encode(manifest), receipt)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err := confirmInstall(ctx, prior, candidate, receipt, done); err != nil {
		if bytes.Contains(output.Bytes(), []byte("(-128)")) {
			return errors.New("macOS authorization cancelled")
		}
		return fmt.Errorf("macOS could not %s the TUN helper · check oretrace helper status", action)
	}
	if action == "remove" {
		if ok, err := serviceInstalled(); err != nil || ok {
			return errors.New("TUN helper removal incomplete")
		}
		fmt.Fprintln(out, "TUN helper removed")
		return nil
	}
	fmt.Fprintln(out, "TUN helper installed · session owner approved")
	return nil
}

func registrationMatches(candidate string) bool {
	data, err := os.ReadFile(servicePlist)
	if err != nil {
		return false
	}
	path, err := ownerPath(data)
	return err == nil && path == candidate
}

func confirmInstall(ctx context.Context, prior os.FileInfo, candidate, receipt string, done <-chan error) error {
	if candidate == "" {
		return <-done
	}
	for {
		select {
		case err := <-done:
			if err == nil {
				return errors.New("missing TUN owner handshake")
			}
			return err
		case <-time.After(200 * time.Millisecond):
			current, err := os.Lstat(servicePlist)
			if err != nil || (prior != nil && os.SameFile(prior, current)) || !registrationMatches(candidate) {
				continue
			}
			check, cancel := context.WithTimeout(ctx, 3*time.Second)
			err = checkOwner(check, candidate)
			cancel()
			if err == nil && os.WriteFile(receipt, []byte("ok"), 0600) == nil {
				return <-done
			}
		}
	}
}

func verifyService(ctx context.Context) error {
	c, err := serviceRequest(ctx, '?')
	if err != nil {
		return err
	}
	defer c.Close()
	var reply [1]byte
	if _, err = io.ReadFull(c, reply[:]); err != nil {
		return errors.New("TUN helper did not respond")
	}
	if reply[0] != 'V' {
		return utunError(reply[0])
	}
	return nil
}

func serviceRequest(ctx context.Context, request byte) (*net.UnixConn, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	socket, err := d.DialContext(ctx, "unix", serviceSocket)
	if err != nil {
		return nil, errors.New("TUN helper unavailable · check Login Items or run oretrace helper install")
	}
	conn := socket.(*net.UnixConn)
	if !rootPeer(conn) {
		conn.Close()
		return nil, errors.New("invalid macOS tunnel helper identity")
	}
	conn.SetDeadline(time.Now().Add(12 * time.Second))
	if _, err = conn.Write([]byte{request}); err != nil {
		conn.Close()
		return nil, errors.New("TUN helper request failed")
	}
	return conn, nil
}

func rootPeer(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var root bool
	err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		root = e == nil && cred.Uid == 0
	})
	return err == nil && root
}
