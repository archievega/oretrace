package main

import (
	"oretrace/internal/config"

	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"oretrace/geo"
	"oretrace/internal/library"
)

// The registration selects an immutable version, so preparing an upgrade
// never changes the owner used by an existing installation.
var ownerHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

func registeredOwner(data []byte, uid int, dir string) (string, error) {
	var plist struct {
		Args []string `xml:"dict>array>string"`
	}
	if xml.Unmarshal(data, &plist) != nil || len(plist.Args) != 4 ||
		plist.Args[0] != "/Library/PrivilegedHelperTools/"+serviceLabel ||
		plist.Args[1] != "--service" || plist.Args[2] != fmt.Sprint(uid) || !ownerHash.MatchString(plist.Args[3]) {
		return "", errors.New("invalid or foreign TUN helper registration")
	}
	return filepath.Join(dir, "owner-"+plist.Args[3]), nil
}

func ownerPath(plist []byte) (string, error) {
	dir, err := sessionStateDirectory()
	if err != nil {
		return "", err
	}
	return registeredOwner(plist, os.Getuid(), dir)
}

func currentOwner(ctx context.Context) (string, error) {
	data, err := os.ReadFile(servicePlist)
	if err != nil {
		return "", err
	}
	path, err := ownerPath(data)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && !strings.Contains(string(data), ownerMarker) {
		return "", nil // legacy helper pinned the main executable
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return "", errors.New("invalid TUN owner installation · run oretrace helper upgrade")
	}
	return path, verifyOwnerFile(ctx, path, path)
}

// Copy from the executing build, verify the staged signature, then publish
// atomically under its CDHash. Only called under the account's network lease.
func stageOwner(ctx context.Context, source, path string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	f, err := os.CreateTemp(filepath.Dir(path), ".owner-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, in)
	if err == nil {
		err = f.Chmod(0700)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := verifyOwnerFile(ctx, f.Name(), path); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func verifyOwnerFile(ctx context.Context, file, path string) error {
	hash := strings.TrimPrefix(filepath.Base(path), "owner-")
	if !ownerHash.MatchString(hash) {
		return errors.New("invalid TUN owner identity")
	}
	if err := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", "-R", `=cdhash H"`+hash+`"`, file).Run(); err != nil {
		return errors.New("TUN owner signature mismatch · run oretrace helper upgrade")
	}
	return nil
}

func checkOwner(ctx context.Context, path string) error {
	cmd := exec.CommandContext(ctx, path, "internal-tun-check-v1")
	if err := cmd.Run(); err != nil {
		return errors.New("TUN owner verification failed · check oretrace helper status")
	}
	return nil
}

type ownerRequest struct{ Directory, ID, ProbeURL string }
type ownerEnvelope struct {
	ownerRequest
	Switch bool
}

// All operations in this process, including Xray, run as the normal user.
// The client has no route, DNS, shell or file descriptor passing API.
func runOwner(ctx context.Context, in io.Reader, out io.Writer, run func(context.Context, runOptions, profile, func(sessionEvent)) error) error {
	if os.Geteuid() == 0 {
		return errors.New("TUN owner requires a normal user")
	}
	reader := bufio.NewReaderSize(in, 16384)
	line, err := reader.ReadSlice('\n')
	var req ownerEnvelope
	if err != nil || json.Unmarshal(line, &req) != nil || req.ID == "" || !filepath.IsAbs(req.Directory) {
		return errors.New("invalid TUN session request")
	}
	target, err := url.Parse(req.ProbeURL)
	if err != nil || target.User != nil || target.Host == "" || (target.Scheme != "https" && target.Scheme != "http") {
		return errors.New("invalid TUN probe URL")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var requests chan profile
	if req.Switch {
		requests = make(chan profile, 1)
		go readSwitchIDs(ctx, reader, requests, cancel)
	} else {
		go func() { _, _ = reader.ReadByte(); cancel() }()
	}
	p, err := library.LoadProfileByID(req.Directory, req.ID)
	if err != nil && !errors.Is(err, library.ErrUnknownProfile) && !errors.Is(err, library.ErrAmbiguousProfile) {
		return errors.New("cannot read stored TUN profiles")
	}
	if err != nil || p.ID != req.ID {
		return errors.New("TUN profile changed · choose it again")
	}
	encoder := json.NewEncoder(out)
	emit := func(e sessionEvent) {
		if encoder.Encode(e) != nil {
			cancel()
		}
	}
	rules, err := loadSplit(req.Directory)
	if err != nil {
		return err
	}
	return run(ctx, runOptions{Settings: config.Settings{ProbeURL: req.ProbeURL}, tun: true, requireOwner: true, profileDir: req.Directory, tunSwitch: requests, split: rules}, p, emit)
}

func ownerMain(ctx context.Context, check bool) int {
	if check {
		if os.Geteuid() == 0 || verifyService(ctx) != nil {
			return 1
		}
		return 0
	}
	err := runOwner(ctx, os.Stdin, os.Stdout, superviseOwnedUTUN)
	if err != nil && !errors.Is(err, context.Canceled) {
		_ = json.NewEncoder(os.Stdout).Encode(sessionEvent{failed, err.Error()})
		return 1
	}
	return 0
}

// A standalone menu update can leave an older CLI or pinned owner behind.
// Check both with a read-only command before persisting a new format.
func checkSplitSupport(ctx context.Context, client string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	check := func(path string) bool {
		out, err := exec.CommandContext(ctx, path, "internal-split-version").Output()
		return err == nil && string(out) == geo.Version()
	}
	if client != "" && !check(client) {
		return errors.New("update the Oretrace CLI and menu together before saving")
	}
	installed, err := serviceInstalled()
	if err != nil || !installed {
		return err
	}
	owner, err := currentOwner(ctx)
	if err != nil || owner == "" || !check(owner) {
		return errors.New("TUN engine needs the matching Oretrace update")
	}
	return nil
}

func superviseUTUN(ctx context.Context, cfg runOptions, p profile, emit func(sessionEvent)) error {
	if err := validateUTUN(cfg); err != nil {
		return err
	}
	rules, err := loadSplit(cfg.profileDir)
	if err != nil {
		return err
	}
	cfg.split = rules
	installed, err := serviceInstalled()
	if err != nil {
		return err
	}
	if installed {
		owner, err := currentOwner(ctx)
		if err != nil {
			return err
		}
		if _, statErr := os.Stat(guardHost); !errors.Is(statErr, os.ErrNotExist) && !supportsGuard(ctx, owner) {
			return errors.New("VPN Only requires a matching TUN engine · run oretrace helper upgrade")
		}
		if owner != "" {
			dir, err := filepath.Abs(cfg.profileDir)
			if err != nil {
				return err
			}
			command := "internal-tun-session-v1"
			if len(rules) > 0 {
				command = "internal-tun-session-v3"
			}
			return runOwnerSession(ctx, exec.Command(owner, command), ownerRequest{dir, p.ID, cfg.ProbeURL}, cfg.tunSwitch, emit)
		}
	}
	return superviseOwnedUTUN(ctx, cfg, p, emit)
}

// Closing stdin is the cancellation signal, including when the UI crashes.
// Wait for the owner's network lease to be released before allowing a switch.
func runOwnerClient(ctx context.Context, cmd *exec.Cmd, req ownerRequest, emit func(sessionEvent)) (result error) {
	return runOwnerSession(ctx, cmd, req, nil, emit)
}
func runOwnerSession(ctx context.Context, cmd *exec.Cmd, req ownerRequest, requests <-chan profile, emit func(sessionEvent)) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	packet, err := json.Marshal(ownerEnvelope{req, requests != nil})
	if err != nil || len(packet) >= 16384 {
		return errors.New("invalid TUN session parameters")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer output.Close()
	if err := cmd.Start(); err != nil {
		return errors.New("could not start approved TUN owner")
	}
	shutdown, stop := context.WithCancel(ctx)
	finished := make(chan struct{})
	go func() {
		<-shutdown.Done()
		input.Close()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
		}
	}()
	defer func() {
		stop()
		output.Close()
		_ = cmd.Wait()
		close(finished)
		if ctx.Err() != nil {
			result = ctx.Err()
		}
	}()
	if _, err := input.Write(append(packet, '\n')); err != nil {
		return errors.New("could not send TUN session request")
	}
	scanner := bufio.NewScanner(output)
	enabled := false
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var event sessionEvent
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event.State == "" {
			return errors.New("invalid TUN owner reply")
		}
		if event.State == failed {
			return errors.New(event.Detail)
		}
		if event.State == online && strings.HasPrefix(event.Detail, "HTTP ") {
			event.Detail = probeLatency(event.Detail)
		}
		if event.State == tunSwitchReady && requests != nil && !enabled {
			enabled = true
			go func() {
				for {
					select {
					case <-shutdown.Done():
						return
					case p, ok := <-requests:
						if !ok {
							return
						}
						if _, err := fmt.Fprintln(input, p.ID); err != nil {
							stop()
							return
						}
					}
				}
			}()
		}
		emit(event)
	}
	return errors.New("TUN owner exited unexpectedly")
}
