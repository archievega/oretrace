// Package ipc describes the private, versioned connect-to-tray event stream.
// Never put raw profile data, endpoints, credentials or arbitrary errors here.
package ipc

import (
	"encoding/hex"
	"encoding/json"
	"io"
)

const (
	Env     = "ORETRACE_TRAY_EVENTS"
	Version = "1"
	Prefix  = "oretrace-events/"
	Header  = Prefix + Version
)

type Kind string

const (
	Preparing    Kind = "preparing"
	Checking     Kind = "checking"
	Online       Kind = "online"
	Recovering   Kind = "recovering"
	Degraded     Kind = "degraded"
	Unreachable  Kind = "unreachable"
	Failed       Kind = "failed"
	SwitchReady  Kind = "switch_ready"
	Switched     Kind = "switched"
	SwitchFailed Kind = "switch_failed"
)

// Each process has its own ordered stream. A process exit is the final
// boundary: the tray drains this pipe before starting a replacement.
type Event struct {
	Kind      Kind   `json:"kind"`
	ProfileID string `json:"profileId,omitempty"`
	LatencyMS *int   `json:"latencyMs,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (e Event) Valid() bool {
	if e.LatencyMS != nil && (e.Kind != Online || *e.LatencyMS < 0 || *e.LatencyMS > 600000) {
		return false
	}
	switch e.Kind {
	case Switched, SwitchFailed:
		if len(e.ProfileID) != 16 || e.Reason != "" {
			return false
		}
		_, err := hex.DecodeString(e.ProfileID)
		return err == nil
	case SwitchReady, Online:
		return e.ProfileID == "" && e.Reason == ""
	case Preparing, Checking, Recovering, Degraded, Unreachable, Failed:
		return e.ProfileID == ""
	}
	return false
}

func Decode(line []byte) (Event, bool) {
	var e Event
	if json.Unmarshal(line, &e) != nil || !e.Valid() {
		return Event{}, false
	}
	return e, true
}

func Start(out io.Writer) (*json.Encoder, error) {
	if _, err := io.WriteString(out, Header+"\n"); err != nil {
		return nil, err
	}
	return json.NewEncoder(out), nil
}
