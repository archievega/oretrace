package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"oretrace/internal/library"
)

const proxyTimeout = 45 * time.Second

type proxyResult struct {
	Status    string `json:"status"`
	Pending   bool   `json:"pending"`
	Changed   int    `json:"changed"`
	Conflicts int    `json:"conflicts"`
	Message   string `json:"message"`
	Port      int    `json:"port"`
}

func callProxyHelper(ctx context.Context, helper string, args ...string) (proxyResult, error) {
	var result proxyResult
	ctx, cancel := context.WithTimeout(ctx, proxyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, helper, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if decodeErr := json.Unmarshal(output, &result); decodeErr != nil || result.Status == "" {
		return proxyResult{}, errors.New("macOS proxy helper did not return a result")
	}
	if err != nil || result.Status == "conflict" || result.Status == "error" {
		return result, fmt.Errorf("macOS system proxy: %s", library.CleanLabel(result.Message))
	}
	return result, nil
}

func proxyCommand(ctx context.Context, helper string, args []string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "status" && args[0] != "restore") {
		return errors.New("usage: oretrace proxy status | restore")
	}
	helper, err := resolveMacOSHelper(helper)
	if err != nil {
		return err
	}
	if args[0] == "restore" {
		lease, err := lockMacOSNetwork(ctx)
		if err != nil {
			return err
		}
		defer lease.Close()
	}
	result, err := callProxyHelper(ctx, helper, args[0])
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, library.CleanLabel(result.Message))
	return err
}

func resolveMacOSHelper(helper string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("this networking mode requires macOS")
	}
	path, err := exec.LookPath(helper)
	if err != nil {
		return "", fmt.Errorf("macOS helper %s unavailable; configure its executable path", library.CleanLabel(helper))
	}
	return path, nil
}

func guardPlainSOCKSFromStaleProxy(ctx context.Context, cfg runOptions) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	path, err := macOSStateFile(proxyJournalFile)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return errors.New("could not inspect the macOS proxy recovery state")
	}
	helper, err := resolveMacOSHelper(cfg.ProxyHelper)
	if err == nil {
		var status proxyResult
		status, err = callProxyHelper(ctx, helper, "status")
		if err == nil && (status.Status == "idle" || status.Pending && status.Port > 0 && status.Port != cfg.SOCKSPort) {
			return nil
		}
	}
	return errors.New("macOS proxy recovery may still target this SOCKS5 port · oretrace proxy restore")
}

type proxyRestoreError struct{ err error }

func (e *proxyRestoreError) Error() string {
	return fmt.Sprintf("system proxy rollback needs attention: %v · oretrace proxy restore", e.err)
}
func (e *proxyRestoreError) Unwrap() error { return e.err }

type proxySession struct {
	command      func(context.Context, ...string) (proxyResult, error)
	owner        string
	needsRestore bool
	applied      bool
}

func (p *proxySession) apply(ctx context.Context, port int) error {
	if p.applied {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.needsRestore = true
	result, err := p.command(ctx, "apply", strconv.Itoa(port), p.owner)
	if err != nil {
		// A refused apply without a journal cannot have changed settings.
		// Timeouts and unknown outcomes still require an owner-checked restore.
		if result.Status != "" && !result.Pending {
			p.needsRestore = false
		}
		return err
	}
	if result.Status != "applied" || !result.Pending || result.Port != port {
		return errors.New("macOS proxy helper did not confirm the applied transaction")
	}
	p.applied = true
	return nil
}

func (p *proxySession) restore() error {
	if !p.needsRestore {
		return nil
	}
	result, err := p.command(context.Background(), "restore", p.owner)
	if err == nil && (result.Pending || (result.Status != "restored" && result.Status != "idle")) {
		err = errors.New("recovery journal is still pending")
	}
	if err != nil {
		return &proxyRestoreError{err}
	}
	p.needsRestore, p.applied = false, false
	return nil
}

func superviseSystemProxySession(ctx context.Context, cfg runOptions, p profile, emit func(sessionEvent)) error {
	helper, err := resolveMacOSHelper(cfg.ProxyHelper)
	if err != nil {
		return err
	}
	lease, err := lockMacOSNetwork(ctx)
	if err != nil {
		return err
	}
	defer lease.Close()
	if err := requireAbsentMacOSState(tunnelLeaseMarker, "an earlier packet tunnel needs cleanup · oretrace tunnel stop"); err != nil {
		return err
	}
	result, err := callProxyHelper(ctx, helper, "status")
	if err != nil {
		return err
	}
	if result.Pending || result.Status != "idle" {
		return errors.New("previous macOS proxy transaction requires recovery · oretrace proxy restore")
	}

	var secret [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return errors.New("could not create proxy transaction identity")
	}
	proxy := proxySession{
		owner: hex.EncodeToString(secret[:]),
		command: func(ctx context.Context, args ...string) (proxyResult, error) {
			return callProxyHelper(ctx, helper, args...)
		},
	}
	return serveSystemProxy(ctx, &proxy, cfg.SOCKSPort, emit, func(ctx context.Context, update func(socksSwitchEvent), restore func() error) error {
		return runSOCKSHandoff(ctx, cfg, p, nil, update, restore)
	})
}

func serveSystemProxy(ctx context.Context, proxy *proxySession, port int, emit func(sessionEvent), serve func(context.Context, func(socksSwitchEvent), func() error) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var applyErr error
	err := serve(ctx, func(update socksSwitchEvent) {
		if ctx.Err() != nil {
			return
		}
		event := update.status
		if event.State == online || event.State == localReady {
			if applyErr = proxy.apply(ctx, port); applyErr != nil {
				cancel()
				return
			}
			if event.Detail != "" {
				event.Detail += " · "
			}
			event.Detail += "System SOCKS5 enabled"
		}
		emit(event)
	}, proxy.restore)
	return errors.Join(err, applyErr)
}
