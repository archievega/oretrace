package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"oretrace/internal/library"
)

const (
	tunnelLeaseMarker = "macos-tunnel-recovery"
	proxyJournalFile  = "macos-proxy-recovery.plist"
)

type tunnelLaunch struct {
	Outbound   []byte   `json:"outbound"`
	Endpoint   string   `json:"endpoint"`
	DNSServers []string `json:"dnsServers,omitempty"`
	Strict     bool     `json:"strict"`
	Lease      string   `json:"lease"`
}

func tunnelCommand(ctx context.Context, helper string, directory string, args []string, out, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: oretrace tunnel install | status | stop | connect ID [--kill-switch] [--endpoint IP] [--dns IP,IP]")
	}
	action := args[0]
	switch action {
	case "install", "status":
		if len(args) != 1 {
			return fmt.Errorf("usage: oretrace tunnel %s", action)
		}
		return runTunnelHelper(ctx, helper, action, nil, out, stderr)
	case "stop":
		if len(args) != 1 {
			return errors.New("usage: oretrace tunnel stop")
		}
		return stopTunnel(ctx, helper, out, stderr)
	case "connect":
	default:
		return errors.New("usage: oretrace tunnel status | stop | connect ID")
	}
	if len(args) < 2 {
		return errors.New("usage: oretrace tunnel connect ID [--kill-switch] [--endpoint IP] [--dns IP,IP]")
	}
	flags := flag.NewFlagSet("oretrace tunnel connect", flag.ContinueOnError)
	flags.SetOutput(stderr)
	strict := flags.Bool("kill-switch", false, "request macOS route protection while this VPN session exists")
	endpoint := flags.String("endpoint", "", "pin the Xray server to this IP instead of resolving its address")
	dns := flags.String("dns", "", "comma-separated IP addresses for DNS through the tunnel")
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected tunnel connect arguments")
	}
	helper, err := resolveMacOSHelper(helper)
	if err != nil {
		return err
	}
	lease, err := lockMacOSNetwork(ctx)
	if err != nil {
		return err
	}
	defer lease.Close()
	if err := requireAbsentMacOSState(proxyJournalFile, "an earlier system proxy transaction needs cleanup · oretrace proxy restore"); err != nil {
		return err
	}
	if err := requireAbsentMacOSState(tunnelLeaseMarker, "an earlier packet tunnel needs cleanup · oretrace tunnel stop"); err != nil {
		return err
	}
	p, err := library.LoadProfileByID(directory, args[1])
	if err != nil {
		return err
	}
	if p.Pool != nil {
		return errors.New("packet tunnel requires a single endpoint; use SOCKS5 or system proxy for balanced profiles")
	}
	server, err := resolveTunnelEndpoint(ctx, p, *endpoint)
	if err != nil {
		return err
	}
	var resolvers []string
	if *dns != "" {
		entries := strings.Split(*dns, ",")
		if len(entries) > 4 {
			return errors.New("tunnel supports up to four DNS servers")
		}
		for _, raw := range entries {
			address, err := netip.ParseAddr(strings.TrimSpace(raw))
			if err != nil || !tunnelUsableIP(address) || address.Unmap() == server {
				return errors.New("DNS entries must be unscoped unicast IP addresses distinct from the VPN server")
			}
			resolvers = append(resolvers, address.Unmap().String())
		}
	}
	token := rand.Text()
	body, err := json.Marshal(tunnelLaunch{
		Outbound: p.Outbound, Endpoint: server.String(), DNSServers: resolvers, Strict: *strict, Lease: token,
	})
	if err != nil {
		return errors.New("could not prepare tunnel launch")
	}
	marker, err := macOSStateFile(tunnelLeaseMarker)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("could not reserve the packet tunnel recovery marker")
	}
	_, writeErr := file.WriteString(token)
	err = errors.Join(writeErr, file.Sync(), file.Close())
	if err != nil {
		return errors.New("could not persist the packet tunnel recovery marker · oretrace tunnel stop")
	}
	if err := syncMacOSStateDirectory(); err != nil {
		return errors.New("could not commit the packet tunnel recovery marker · oretrace tunnel stop")
	}
	err = runTunnelHelper(ctx, helper, action, body, out, stderr)
	var exitErr *exec.ExitError
	if err == nil || errors.As(err, &exitErr) && exitErr.ExitCode() == 2 {
		return errors.Join(err, clearTunnelMarker())
	}
	return err
}

func stopTunnel(ctx context.Context, helper string, out, stderr io.Writer) error {
	if _, err := resolveMacOSHelper(helper); err != nil {
		return err
	}
	lease, err := lockMacOSNetwork(ctx)
	if err != nil && !errors.Is(err, errSessionResourceBusy) {
		return err
	}
	if lease != nil {
		defer lease.Close()
	}
	if err := runTunnelHelper(ctx, helper, "stop", nil, out, stderr); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
			return err
		}
		if lease == nil {
			return errors.New("Oretrace networking is busy and no tunnel is registered yet")
		}
	}
	// A foreground owner can still be launching. Only it can clear the marker
	// while it holds the network-mode lease.
	if lease == nil {
		return nil
	}
	return clearTunnelMarker()
}

func clearTunnelMarker() error {
	marker, err := macOSStateFile(tunnelLeaseMarker)
	if err != nil {
		return err
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("could not clear the packet tunnel recovery marker · oretrace tunnel stop")
	}
	return syncMacOSStateDirectory()
}

func syncMacOSStateDirectory() error {
	directory, err := sessionStateDirectory()
	if err != nil {
		return err
	}
	dir, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func macOSStateFile(name string) (string, error) {
	directory, err := sessionStateDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, name), nil
}

func requireAbsentMacOSState(name, message string) error {
	path, err := macOSStateFile(name)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return errors.New("could not inspect Oretrace macOS recovery state")
	}
	return errors.New(message)
}

func runTunnelHelper(ctx context.Context, helper, action string, body []byte, out, stderr io.Writer) error {
	path, err := resolveMacOSHelper(helper)
	if err != nil {
		return err
	}
	if action != "connect" {
		var cancel context.CancelFunc
		timeout := 30 * time.Second
		if action == "install" {
			timeout = 3 * time.Minute
		}
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, path, action)
	cmd.Stdin = bytes.NewReader(body)
	cmd.Stdout, cmd.Stderr = out, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return err
		}
		// The helper reports whether it completed its own stop and cleanup.
		return os.ErrProcessDone
	}
	cmd.WaitDelay = 30 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("macOS tunnel helper %s failed: %w", action, err)
	}
	return nil
}

func resolveTunnelEndpoint(ctx context.Context, p profile, explicit string) (netip.Addr, error) {
	host, _, err := net.SplitHostPort(p.Endpoint)
	if err != nil || host == "" {
		return netip.Addr{}, errors.New("this profile does not expose a single tunnel endpoint")
	}
	if explicit != "" {
		if original, err := netip.ParseAddr(host); err == nil {
			address, err := netip.ParseAddr(explicit)
			if err != nil || address.Unmap() != original.Unmap() {
				return netip.Addr{}, errors.New("--endpoint cannot change an IP-based profile's server")
			}
		}
		host = explicit
	}
	if address, err := netip.ParseAddr(host); err == nil && tunnelUsableIP(address) {
		return address.Unmap(), nil
	} else if err == nil || explicit != "" {
		return netip.Addr{}, errors.New("tunnel endpoint must be an unscoped unicast IP address")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.Addr{}, errors.New("could not resolve the VPN server before installing the tunnel")
	}
	for _, address := range addresses {
		if tunnelUsableIP(address) {
			return address.Unmap(), nil
		}
	}
	return netip.Addr{}, errors.New("VPN server did not resolve to a usable unicast address")
}

func tunnelUsableIP(address netip.Addr) bool {
	address = address.Unmap()
	return address.Zone() == "" && address.IsGlobalUnicast()
}
