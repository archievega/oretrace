package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"oretrace/internal/privatefile"
)

const (
	tunReportFile = "last-tun.json"
	tunResolve    = "Resolving VPN endpoints"
	tunService    = "Opening approved TUN helper"
	tunPrompt     = "Allow the temporary TUN interface in the macOS prompt"
	tunPreflight  = "Checking Xray before routing traffic"
	tunHTTPCheck  = "Checking HTTP and DNS through Xray"
	tunHTTPRetry  = "Retrying HTTP through Xray (2/2)"
	tunDNSCheck   = "Checking DNS over HTTPS through VPN"
	tunActivate   = "Installing temporary routes and DNS"
	tunBypass     = "System route bypassed TUN"
	tunDNSFailure = "System DNS failed through TUN"
	tunReset      = "Connection reset through TUN"
	tunTimeout    = "HTTP timeout through TUN"
)

// Do not persist the upstream error string. Only convert known outcomes
// to fixed messages or a numeric status.
type tunPreflightError struct{ result httpProbeResult }

func (e *tunPreflightError) Error() string {
	r := e.result
	switch {
	case r.timedOut:
		return "VPN server HTTP check timed out"
	case r.transportFailure:
		return "No HTTP response through VPN server"
	case r.status >= 100 && r.status <= 599:
		return fmt.Sprintf("Unexpected HTTP status %d through VPN server", r.status)
	case r.problem == probeCertificateFailure:
		return probeCertificateFailure
	default:
		return "VPN server HTTP check failed"
	}
}

// Durations in milliseconds. HTTP and DNS overlap, so their sum is
// deliberately larger than elapsed wall time on a healthy connection.
type tunStartup struct {
	GeoData                                                 int64
	Attempts                                                []probeTiming `json:"attempts,omitempty"`
	pool                                                    bool
	Resolve, Helper, Core, HTTP, DNS, Routes, Verify, Total int64
	started, mark                                           time.Time
	helperReady                                             bool
}

func (s *tunStartup) record(event sessionEvent, now time.Time) {
	if !s.started.IsZero() && s.Total == 0 {
		elapsed := now.Sub(s.mark).Milliseconds()
		switch {
		case event.State == tunStarting && (event.Detail == tunPrompt || event.Detail == tunService):
			s.Resolve = elapsed
		case event.State == tunStarting && event.Detail == tunPreflight:
			if !s.helperReady {
				s.Helper = elapsed
				s.helperReady = true
			}
		case event.State == tunStarting && event.Detail == tunHTTPCheck:
			s.Core += elapsed
		case event.State == tunStarting && event.Detail == tunActivate:
		case event.State == tunChecking:
			s.Routes = elapsed
		case event.State == online:
			s.Verify = elapsed
			s.Total = max(1, now.Sub(s.started).Milliseconds())
		default:
			return
		}
		s.mark = now
	}
}

type tunReport struct {
	Startup *tunStartup `json:"startupMs,omitempty"`
	At      time.Time   `json:"at"`
	Stage   string      `json:"stage"`
	Result  string      `json:"result"`
}

func (r *tunReport) advance(e sessionEvent) bool {
	if r.Startup != nil {
		r.Startup.record(e, time.Now())
	}
	stage, result := r.Stage, "checking"
	switch e.State {
	case tunStarting:
		switch e.Detail {
		case tunResolve, tunPrompt, tunService, tunPreflight, tunHTTPCheck, tunHTTPRetry, tunDNSCheck, tunActivate:
			stage = e.Detail
		default:
			return false
		}
	case tunChecking:
		stage = "HTTP via TUN"
	case online:
		stage, result = "HTTP via TUN", "verified"
	case degraded, unreachable:
		stage, result = "HTTP via TUN", "failed"
		switch e.Detail {
		case tunBypass, tunDNSFailure, tunReset, tunTimeout:
			stage = e.Detail
		}
	default:
		return false
	}
	if r.Stage == stage && r.Result == result {
		return false
	}
	r.Stage, r.Result = stage, result
	return true
}

// Keep the last probe outcome when the user stops or switches profiles.
func (r *tunReport) finish(stopped bool, err error) {
	switch {
	case stopped:
		r.Result = "stopped (" + r.Result + ")"
	case err != nil:
		r.Result = "failed"
		var preflight *tunPreflightError
		if errors.As(err, &preflight) {
			r.Result = "failed · " + preflight.Error()
		}
	default:
		r.Result = "ended"
	}
}

func (r tunReport) save(dir string) {
	if dir != "" {
		r.At = time.Now()
		_ = privatefile.WriteJSON(dir, tunReportFile, r)
	}
}

func printTUNReport(out io.Writer, dir string) {
	data, err := privatefile.Read(filepath.Join(dir, tunReportFile))
	var r tunReport
	if err == nil && json.Unmarshal(data, &r) == nil {
		fmt.Fprintf(out, "Last TUN event: %s · %q · %q\n", r.At.Format(time.RFC3339), r.Stage, r.Result)
		if s := r.Startup; s != nil {
			if s.GeoData > 0 {
				fmt.Fprintf(out, "GeoData preparation: %d ms\n", s.GeoData)
			}
			fmt.Fprintf(out, "TUN startup (ms): lookup %d · helper %d · core %d · HTTP %d + DNS %d (parallel) · routes %d · verify %d", s.Resolve, s.Helper, s.Core, s.HTTP, s.DNS, s.Routes, s.Verify)
			if s.Total != 0 {
				fmt.Fprintf(out, " · total %d", s.Total)
			}
			fmt.Fprintln(out)
			printAttempts(out, s)
		}
	}
}
