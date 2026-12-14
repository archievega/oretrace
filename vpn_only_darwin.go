package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Only the signed host can read or change its Network Extension preferences.
// The owner requests a read-only snapshot while it holds the network lease.
const guardHost = "/Applications/OretraceGuard.app/Contents/MacOS/OretraceGuard"

type guardSnapshot struct {
	Enabled *bool
	Policy  []byte
}
type guardPolicy struct {
	Version int
	UID     int
	Apps    []string
}

var errGuardPolicy = errors.New("VPN Only settings unavailable · check Oretrace Guard")

func applyGuard(data []byte, uid int, split splitRules) (splitRules, net.IP, error) {
	var s guardSnapshot
	if json.Unmarshal(data, &s) != nil || s.Enabled == nil {
		return nil, nil, errGuardPolicy
	}
	if !*s.Enabled {
		return split, nil, nil
	}
	var policy guardPolicy
	if json.Unmarshal(s.Policy, &policy) != nil || policy.Version != 1 || policy.UID != uid || len(policy.Apps) == 0 || len(policy.Apps) > 64 {
		return nil, nil, errGuardPolicy
	}
	rules := make(splitRules, 0, len(split))
	for _, path := range policy.Apps {
		if _, err := normalizeSplit("app", path); err != nil || !strings.HasSuffix(filepath.Base(path), ".app") {
			return nil, nil, errGuardPolicy
		}
	}
	// Xray's process lookup is best-effort. After a socket enters utun the
	// filter sees the egress as Xray, so a Direct handler could leak traffic.
	// Never install a Direct handler in a marked core, even after a switch.
	for _, rule := range split {
		if rule.Action != "direct" {
			rules = append(rules, rule)
		}
	}
	sum := sha256.Sum256(s.Policy)
	address := append(net.IP{0xfd, 0x74, 0x6f, 0x72, 0x67, 0x55}, sum[:10]...)
	return rules, address, nil
}

func guardReady() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	owner, err := currentOwner(ctx)
	return err == nil && supportsGuard(ctx, owner)
}

func supportsGuard(ctx context.Context, owner string) bool {
	if owner == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	version, err := exec.CommandContext(ctx, owner, "internal-guard-version").Output()
	return err == nil && string(version) == "guard-v1"
}

func readGuard(ctx context.Context, split splitRules) (splitRules, net.IP, error) {
	if _, err := os.Stat(guardHost); errors.Is(err, os.ErrNotExist) {
		return split, nil, nil
	} else if err != nil {
		return nil, nil, errGuardPolicy
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, guardHost, "status").Output()
	if err != nil {
		return nil, nil, errGuardPolicy
	}
	return applyGuard(output, os.Getuid(), split)
}
