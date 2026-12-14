package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"oretrace/internal/netwatch"
	"oretrace/internal/privatefile"
)

const resumeFile = "last-resume.json"

// Only the TUN owner writes this journal. Keep the last eight episodes of
// the session, including changes that immediately follow a successful wake.
type resumeJournal struct {
	dir       string
	episodes  []resumeEpisode
	pending   resumeStep
	lastWrite time.Time
	dirty     bool
}

type resumeEpisode struct {
	Start time.Time         `json:"start"`
	Wake  bool              `json:"wake"`
	Kind  netwatch.WakeKind `json:"wakeKind,omitempty"`
	Steps []resumeStep      `json:"steps"`
}

// AtMS is relative to detection. GET milestones are relative to request start.
type resumeStep struct {
	fastDNS, connectionReady bool
	AtMS                     int64  `json:"atMs"`
	Event                    string `json:"event"`
	GETMS                    int64  `json:"getMs,omitempty"`
	DNSMS                    int64  `json:"dnsDoneMs,omitempty"`
	TLSMS                    int64  `json:"tlsDoneMs,omitempty"`
	Status                   int    `json:"status,omitempty"`
}

func (j *resumeJournal) change(now time.Time, wake bool, path netwatch.Snapshot) {
	if j == nil {
		return
	}
	if wake || len(j.episodes) == 0 || j.lastEvent() == "verified" {
		if len(j.episodes) == 8 {
			j.episodes = j.episodes[1:]
		}
		episode := resumeEpisode{Start: now, Wake: wake}
		if wake {
			episode.Kind = path.WakeKind
		}
		j.episodes = append(j.episodes, episode)
	}
	switch {
	case !path.PathReadable:
		j.record("route unknown")
	case !path.PathAvailable:
		j.record("no route")
	default:
		j.record("route available")
	}
}

func (j *resumeJournal) lastEvent() string {
	steps := j.episodes[len(j.episodes)-1].Steps
	return steps[len(steps)-1].Event
}

func (j *resumeJournal) probed(start time.Time, sample probedTraffic) {
	if j == nil {
		return
	}
	j.pending.GETMS = time.Since(start).Milliseconds()
	j.record(probeOutcome(sample))
	if sample.event.State == online || time.Since(j.lastWrite) >= degradedProbeInterval {
		j.flush()
	}
}

func probeOutcome(sample probedTraffic) string {
	// Never log the detail itself. It may include arbitrary error text.
	switch {
	case sample.interrupted || sample.event.State == "":
		return "discarded"
	case sample.event.State == online:
		return "verified"
	case sample.event.Detail == tunDNSFailure:
		return "dns failure"
	case sample.event.Detail == tunTimeout:
		return "timeout"
	case sample.event.Detail == tunReset:
		return "reset"
	case sample.event.Detail == tunBypass:
		return "bypass"
	case sample.event.State == degraded:
		return "rejected"
	default:
		return "unreachable"
	}
}

func (j *resumeJournal) record(event string) {
	if j == nil || len(j.episodes) == 0 {
		return
	}
	episode := &j.episodes[len(j.episodes)-1]
	if len(episode.Steps) == 48 {
		// Preserve the initial route state during long outages.
		episode.Steps = append(episode.Steps[:1], episode.Steps[2:]...)
	}
	j.pending.Event = event
	j.pending.AtMS = time.Since(episode.Start).Milliseconds()
	episode.Steps = append(episode.Steps, j.pending)
	j.pending = resumeStep{}
	j.dirty = true
}

func (j *resumeJournal) flush() {
	if !j.dirty || j.dir == "" {
		return
	}
	j.lastWrite = time.Now()
	j.dirty = privatefile.WriteJSON(j.dir, resumeFile, j.episodes) != nil
}

func printLastResume(out io.Writer, dir string) {
	data, err := privatefile.Read(filepath.Join(dir, resumeFile))
	var episodes []resumeEpisode
	if err != nil || json.Unmarshal(data, &episodes) != nil || len(episodes) == 0 {
		return
	}
	last := episodes[len(episodes)-1]
	if len(last.Steps) == 0 {
		return
	}
	reason := "network change"
	if last.Wake {
		reason = "wake"
		if last.Kind != "" {
			reason = string(last.Kind) + " wake"
		}
	}
	end := last.Steps[len(last.Steps)-1]
	fmt.Fprintf(out, "Last TUN recovery: %s · %s · %q at +%d ms", last.Start.Format(time.RFC3339), reason, end.Event, end.AtMS)
	if end.Status != 0 {
		fmt.Fprintf(out, " · HTTP %d in %d ms", end.Status, end.GETMS)
	}
	fmt.Fprintln(out)
}
