package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime/debug"
	"syscall"
	"time"

	"oretrace/geo"
	"oretrace/internal/netwatch"
	"oretrace/internal/telemetry"
)

const workerLineLimit = 8 << 20

// Isolate the core: Xray's outbound interface controller is process-global.
// FD 3 is the TUN. EOF on the parent pipe closes the device even on a crash.
func runUTUNWorker() int {
	if os.Geteuid() == 0 {
		return 1
	}
	r := bufio.NewScanner(os.Stdin)
	r.Buffer(make([]byte, 4096), workerLineLimit)
	if !r.Scan() || os.Setenv("xray.tun.fd", "3") != nil {
		return 1
	}
	config := append([]byte(nil), r.Bytes()...)
	requests := make(chan coreChange, 1)
	go func() {
		for r.Scan() {
			var msg coreChange
			if json.Unmarshal(r.Bytes(), &msg) != nil {
				os.Exit(1)
			}
			requests <- msg
		}
		os.Exit(0)
	}()
	live, err := openLiveCore(config)
	if err != nil {
		return 1
	}
	debug.FreeOSMemory()
	fmt.Println("ready")
	live.serve(requests)
	return 0
}

type coreControl func(coreChange) bool

func withUTUNCore(ctx context.Context, file *os.File, config []byte, geoDir string, startedCore func(int) func(), observe func(context.Context, coreControl) error) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	childCtx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(childCtx, exe, "internal-utun-core")
	if geoDir != "" {
		cmd.Env = append(os.Environ(), "xray.location.asset="+geoDir, "XRAY_LOCATION_ASSET="+geoDir)
	}
	cmd.ExtraFiles = []*os.File{file}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	defer w.Close()
	cmd.Stdin = r
	ready, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return errCoreStart
	}
	r.Close()
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done); stop() }()
	defer func() { stop(); <-done }()
	endSample := startedCore(cmd.Process.Pid)
	defer endSample()
	started := make(chan bool, 1)
	replies := make(chan bool, 1)
	go func() {
		if _, err := w.Write(append(config, '\n')); err != nil {
			started <- false
			return
		}
		scanner := bufio.NewScanner(ready)
		for scanner.Scan() {
			if scanner.Text() == "ready" {
				started <- true
				for scanner.Scan() {
					line := scanner.Text()
					if line == "oretrace-ok" || line == "oretrace-rejected" {
						select {
						case replies <- line == "oretrace-ok":
						case <-childCtx.Done():
							return
						}
					}
				}
				stop()
				return
			}
		}
		started <- false
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(12 * time.Second):
		return errors.New("TUN core startup timed out")
	case ok := <-started:
		if !ok {
			return errors.New("Xray could not start the TUN profile")
		}
	}
	control := func(change coreChange) bool {
		packet, err := json.Marshal(change)
		if err != nil || len(packet) >= workerLineLimit {
			return false
		}
		// If the worker stops responding, restart it with the last known
		// committed profile. Never reuse an ambiguous acknowledgement.
		timer := time.AfterFunc(5*time.Second, stop)
		defer timer.Stop()
		if _, err := w.Write(append(packet, '\n')); err != nil {
			stop()
			return false
		}
		select {
		case <-childCtx.Done():
			return false
		case ok := <-replies:
			return ok
		}
	}
	return observe(childCtx, control)
}

func superviseOwnedUTUN(ctx context.Context, cfg runOptions, p profile, emit func(sessionEvent)) (result error) {
	if err := validateUTUN(cfg); err != nil {
		return err
	}
	lease, err := lockMacOSNetwork(ctx)
	if err != nil {
		return err
	}
	defer lease.Close()
	// Only record fixed milestones. Never persist URLs, credentials, profile
	// names, raw errors or Xray output.
	dir, _ := sessionStateDirectory()
	metrics := telemetry.Open(dir)
	defer metrics.Close()
	report := tunReport{Stage: "route checks", Result: "checking"}
	recorded := false
	defer func() {
		report.finish(ctx.Err() != nil, result)
		report.save(dir)
		if !recorded {
			metrics.Connect(false, ctx.Err() != nil, 0)
		}
		if !recorded && report.Startup != nil {
			report.Startup.Total = time.Since(report.Startup.started).Milliseconds()
			saveTunRecord(dir, "connect", report.Result, report.Startup)
		}
	}()
	send := emit
	emit = func(event sessionEvent) {
		if report.advance(event) {
			report.save(dir)
			if event.State == online && !recorded {
				metrics.Connect(true, false, time.Duration(report.Startup.Total)*time.Millisecond)
				saveTunRecord(dir, "connect", "verified", report.Startup)
				recorded = true
			}
		}
		send(event)
	}
	if err := requireAbsentMacOSState(proxyJournalFile, "restore the macOS proxy before TUN · oretrace proxy restore"); err != nil {
		return err
	}
	if err := requireAbsentMacOSState(tunnelLeaseMarker, "previous packet tunnel needs cleanup · oretrace tunnel stop"); err != nil {
		return err
	}
	if err := checkUTUNRoutes(); err != nil {
		return err
	}
	now := time.Now()
	report.Startup = &tunStartup{started: now, mark: now}
	report.Stage = "Reading VPN Only settings"
	var guardIP net.IP
	cfg.split, guardIP, err = readGuard(ctx, cfg.split)
	if err != nil {
		return err
	}
	now = time.Now()
	report.Startup.mark = now
	if sites, ips := cfg.split.assets(); sites || ips {
		report.Stage = "Preparing GeoData"
		report.save(dir)
		cfg.geoDir, err = geo.Prepare(sites, ips)
		report.Startup.GeoData = time.Since(now).Milliseconds()
		if err != nil {
			return errors.New("could not prepare local routing data")
		}
		defer os.RemoveAll(cfg.geoDir)
		report.Startup.mark = time.Now()
	}
	emit(sessionEvent{tunStarting, tunResolve})
	pinned, err := prepareUTUNProfile(ctx, p, resolveTunnelEndpoint)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	installed, err := serviceInstalled()
	if err != nil {
		return err
	}
	if cfg.requireOwner && !installed {
		return errors.New("TUN helper unavailable")
	}
	if installed {
		emit(sessionEvent{tunStarting, tunService})
	} else {
		emit(sessionEvent{tunStarting, tunPrompt})
	}
	device, err := openUTUN(ctx, installed)
	if err != nil {
		return err
	}
	defer device.close()
	device.guardIP = guardIP
	journal := &resumeJournal{dir: dir}
	defer journal.flush()
	if cfg.tunSwitch != nil {
		emit(sessionEvent{State: tunSwitchReady})
	}
	return superviseRecovery(ctx, emit, func(recovery *sessionRecovery, stable func()) (bool, error) {
		recovery.metrics = metrics
		recovery.journal = journal
		recovery.requests = cfg.tunSwitch
		recovery.activate = func(next, fresh profile) { p, pinned = next, fresh }
		recovery.refreshEndpoints = func(check context.Context, path netwatch.Path) func() {
			fresh, err := refreshTUNEndpoints(check, p, path)
			if err != nil || !hasNewEndpoint(pinned, fresh) {
				return nil
			}
			return func() { pinned = fresh }
		}
		attempt := func() (bool, error) {
			return runUTUNAttempt(ctx, cfg, pinned, device, recovery, stable, emit, report.Startup)
		}
		retry, err := attempt()
		if !device.active && retryPartialPool(pinned, err) && ctx.Err() == nil {
			// A resolved IP is not proof of connectivity. Give slower peers
			// one more chance before giving up, using the same open device.
			emit(sessionEvent{tunStarting, tunResolve})
			start := time.Now()
			wider, lookupErr := prepareUTUNProfileWithGrace(ctx, p, resolveTunnelEndpoint, 2*time.Second)
			report.Startup.Resolve += time.Since(start).Milliseconds()
			if lookupErr == nil && hasNewEndpoint(pinned, wider) {
				pinned = wider
				return attempt()
			}
		}
		return retry, err
	})
}

func retryPartialPool(p profile, err error) bool {
	if p.Pool == nil || p.Pool.Skipped == 0 {
		return false
	}
	var failure *tunPreflightError
	return errors.Is(err, errUTUNDNS) || (errors.As(err, &failure) && failure.result.transportFailure)
}

var errUTUNUnverified = errors.New("TUN traffic check failed · temporary routes released")
var errUTUNLost = errors.New("macOS TUN helper disconnected")

// A failed first check must not strand the Mac behind an unusable route.
// Once verified, normal sleep and network recovery own the retry policy.
func watchUTUN(ctx context.Context, dev *utunDevice, recovery *sessionRecovery, stable func(), emit func(sessionEvent), probe healthProbe, timeout time.Duration) error {
	watch, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var timer *time.Timer
	if !recovery.verified {
		timer = time.AfterFunc(timeout, func() { cancel(errUTUNUnverified) })
		defer timer.Stop()
	}
	go func() {
		select {
		case <-dev.done:
			cancel(errUTUNLost)
		case <-watch.Done():
		}
	}()
	var problem string
	err := watchSOCKSHealth(watch, recovery, func(event sessionEvent, _ uint64) {
		if event.State == unreachable || event.State == degraded {
			problem = event.Detail
		}
		if event.State == online && timer != nil {
			if !timer.Stop() {
				cancel(errUTUNUnverified)
				return
			}
			recovery.verified = true
			timer = nil
		}
		if watch.Err() == nil {
			emit(event)
		}
	}, stable, func(context.Context) error { _, err := net.InterfaceByName(dev.name); return err }, probe)
	if cause := context.Cause(watch); cause != nil {
		if errors.Is(cause, errUTUNUnverified) && problem != "" {
			return fmt.Errorf("%s · %w", problem, cause)
		}
		return cause
	}
	return err
}

// The first connection can hit the fallback before leastLoad receives
// any observations. A fresh SOCKS request lets the same core choose again.
// Never accept an observatory result in place of a successful HTTP GET.
func preflightUTUN(ctx context.Context, probe func(context.Context) httpProbeResult, emit func(sessionEvent)) error {
	return racePreflight(ctx, probe, emit, &tunStartup{})
}

// The first GET can still be using the cold fallback after the balancer
// discovers a working node. Overlap one more GET only for multi-node pools.
// Join every probe before changing routes, including a cancelled loser.
func racePreflight(ctx context.Context, probe func(context.Context) httpProbeResult, emit func(sessionEvent), timings *tunStartup) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	emit(sessionEvent{tunStarting, tunHTTPCheck})
	start := time.Now()
	type sample struct {
		index  int
		result httpProbeResult
		timing probeTiming
	}
	results := make(chan sample, 2)
	checks, cancel := context.WithCancel(ctx)
	origin := timings.started
	if origin.IsZero() {
		origin = start
	}
	pending := 0
	launch := func() {
		i := len(timings.Attempts)
		timings.Attempts = append(timings.Attempts, probeTiming{})
		pending++
		go func() {
			r, t := timedGET(checks, origin, probe)
			results <- sample{i, r, t}
		}()
	}
	record := func(s sample) { pending--; timings.Attempts[s.index] = s.timing }
	defer func() {
		cancel()
		for pending > 0 {
			record(<-results)
		}
	}()
	launch()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	var retry <-chan time.Time
	if timings.pool {
		retry = timer.C
	}
	second := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry:
			retry = nil
			emit(sessionEvent{tunStarting, tunHTTPRetry})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			second = true
			launch()
		case s := <-results:
			record(s)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r := s.result
			if r.transportFailure {
				if !second {
					retry = timer.C
					continue
				}
				if pending > 0 {
					continue
				}
			}
			if r.status < 200 || r.status >= 300 || r.problem != "" || r.transportFailure {
				return &tunPreflightError{r}
			}
			return nil
		}
	}
}

// Only the caller writes the report or emits events. Join the DNS check
// before any route change, including when a failed GET cancels its sibling.
func parallelPreflight(ctx context.Context, probe func(context.Context) httpProbeResult, dns func(context.Context) error, emit func(sessionEvent), timings *tunStartup) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		err error
		ms  int64
	}
	done := make(chan result, 1)
	go func() {
		start := time.Now()
		err := dns(ctx)
		done <- result{err, time.Since(start).Milliseconds()}
	}()
	start := time.Now()
	httpErr := racePreflight(ctx, probe, emit, timings)
	timings.HTTP += time.Since(start).Milliseconds()
	if httpErr != nil {
		cancel()
	}
	var check result
	select {
	case check = <-done:
	default:
		if httpErr == nil {
			emit(sessionEvent{tunStarting, tunDNSCheck})
		}
		check = <-done
	}
	timings.DNS += check.ms
	if httpErr != nil {
		return httpErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if check.err != nil {
		// A DNS request launched during a cold start may have picked a stale
		// fallback. Give it the same post-GET chance as the serial preflight.
		emit(sessionEvent{tunStarting, tunDNSCheck})
		start = time.Now()
		err := dns(ctx)
		timings.DNS += time.Since(start).Milliseconds()
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

func runUTUNAttempt(ctx context.Context, cfg runOptions, p profile, dev *utunDevice, recovery *sessionRecovery, stable func(), emit func(sessionEvent), timings *tunStartup) (bool, error) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return false, errors.New("cannot reserve private TUN check port")
	}
	addr := listener.Addr().(*net.TCPAddr)
	proxy := privateSOCKSProxy(addr)
	config, err := tunPlan(p, cfg.ProbeURL, dev.name, addr.Port, proxy.User, "initial", cfg.split)
	listener.Close()
	if err != nil {
		return false, err
	}
	emit(sessionEvent{tunStarting, tunPreflight})
	startedCore := func(pid int) func() { return recovery.metrics.Core(pid, dev.name, recovery.fastReplacement) }
	err = withUTUNCore(ctx, dev.file, config, cfg.geoDir, startedCore, func(coreCtx context.Context, control coreControl) error {
		if !dev.active {
			timings.pool = p.Pool != nil && len(p.Pool.Members) > 1
			if err := parallelPreflight(coreCtx, func(check context.Context) httpProbeResult {
				return probeHTTP(check, proxy, cfg.ProbeURL)
			}, func(check context.Context) error { return checkUTUNDNS(check, proxy) }, emit, timings); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if coreCtx.Err() != nil {
					return errors.New("TUN core stopped during preflight")
				}
				return err
			}
			if coreCtx.Err() != nil {
				return errors.New("TUN core stopped during preflight")
			}
			if err := checkUTUNRoutes(); err != nil {
				return err
			}
			emit(sessionEvent{tunStarting, tunActivate})
			if err := coreCtx.Err(); err != nil {
				return err
			}
			if err := dev.activate(); err != nil {
				return err
			}
		}
		emit(sessionEvent{tunChecking, "Verifying traffic through " + dev.name})
		recovery.bindSwitch(cfg, proxy, control, emit, dev.guardIP)
		return watchUTUN(coreCtx, dev, recovery, stable, emit, func(check context.Context) sessionEvent {
			return probeUTUN(check, cfg.ProbeURL, &recovery.timing, dev.guardIP)
		}, 25*time.Second)
	})
	return dev.active && !errors.Is(err, errUTUNUnverified) && !errors.Is(err, errUTUNLost), err
}
