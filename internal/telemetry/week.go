// Package telemetry records local, bounded TUN statistics. Only the owner of
// the macOS network lease writes them. No profile, host or error text is stored.
package telemetry

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"oretrace/internal/netwatch"
	"oretrace/internal/privatefile"
)

const filename = "tun-week.json"

var errMalformed = errors.New("malformed local TUN statistics")

type distribution struct {
	Count, TotalMS, MaxMS int64
}

func (d *distribution) add(elapsed time.Duration) {
	ms := max(0, elapsed.Milliseconds())
	d.Count++
	d.TotalMS += ms
	d.MaxMS = max(d.MaxMS, ms)
}

type Recovery struct {
	Verified    distribution
	Interrupted int64
}

type Day struct {
	UTC                                                     int64
	Connect, Switch, GET                                    distribution
	ConnectFailed, Stopped, SwitchFailed                    int64
	CoreStarts, Restarts, FastRestarts                      int64
	DNS, Timeout, Reset, Bypass, Rejected, Other, Discarded int64
	NoRoute, RouteUnknown                                   int64
	Dark, Lid, Foreground, Unknown, Network                 Recovery
	OfflineMS, UnverifiedMS                                 int64
	Samples, CPUTimeNS, SampleTimeNS, PeakRSS               int64
	TrafficSamples, Received, Sent                          int64
}

// A fixed-size value allows a consistent asynchronous snapshot with no
// locks on the recovery path. Index by UTC day, including across restarts.
type Week struct {
	Updated int64
	Days    [7]Day
}

func dayNumber(t time.Time) int64 { return t.Unix() / 86400 }

func (w *Week) prune(now time.Time) {
	today := dayNumber(now)
	for i, d := range w.Days {
		if d.UTC <= today-7 || d.UTC > today || d.UTC%7 != int64(i) {
			w.Days[i] = Day{}
		}
	}
}

func read(dir string, now time.Time) (Week, error) {
	var w Week
	data, err := privatefile.Read(filepath.Join(dir, filename))
	if errors.Is(err, os.ErrNotExist) {
		return w, nil
	}
	if err != nil {
		return Week{}, errors.New("cannot read private TUN statistics")
	}
	if json.Unmarshal(data, &w) != nil {
		return Week{}, errMalformed
	}
	w.prune(now)
	return w, nil
}

type Recorder struct {
	week                                  Week
	write                                 chan Week
	done                                  chan struct{}
	lastWrite                             time.Time
	verified, startedCore                 bool
	recoveryStart, offlineStart, gapStart time.Time
	kind                                  netwatch.WakeKind
	resources                             sampler
}

func Open(dir string) *Recorder {
	if dir == "" {
		return nil
	}
	week, err := read(dir, time.Now())
	if err != nil && !errors.Is(err, errMalformed) {
		return nil
	}
	r := &Recorder{week: week, write: make(chan Week, 1), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		for snapshot := range r.write {
			_ = privatefile.WriteJSON(dir, filename, snapshot)
		}
	}()
	return r
}

func (r *Recorder) day(now time.Time) *Day {
	n := dayNumber(now)
	d := &r.week.Days[n%7]
	if d.UTC != n {
		*d = Day{UTC: n}
	}
	return d
}

func (r *Recorder) flush(now time.Time, force bool) {
	if r.write == nil || !force && now.Sub(r.lastWrite) < 5*time.Minute {
		return
	}
	r.week.prune(now)
	r.week.Updated = now.Unix()
	// Supersede queued snapshots, never wait on fsync during recovery.
	select {
	case <-r.write:
	default:
	}
	r.write <- r.week
	r.lastWrite = now
}

func (r *Recorder) Close() {
	if r == nil {
		return
	}
	now := time.Now()
	r.finish(now, false)
	r.flush(now, true)
	close(r.write)
	<-r.done
}

func (r *Recorder) Connect(ok, stopped bool, elapsed time.Duration) {
	if r == nil {
		return
	}
	now := time.Now()
	d := r.day(now)
	switch {
	case ok:
		d.Connect.add(elapsed)
	case stopped:
		d.Stopped++
	default:
		d.ConnectFailed++
	}
	r.flush(now, true)
}

func (r *Recorder) Switch(ok bool, elapsed time.Duration) {
	if r == nil {
		return
	}
	now := time.Now()
	d := r.day(now)
	if ok {
		d.Switch.add(elapsed)
		r.finish(now, true)
		r.verified = true
	} else {
		d.SwitchFailed++
	}
	r.flush(now, true)
}

func (d *Day) recovery(kind netwatch.WakeKind) *Recovery {
	switch kind {
	case netwatch.WakeDark:
		return &d.Dark
	case netwatch.WakeLid:
		return &d.Lid
	case netwatch.WakeForeground:
		return &d.Foreground
	case "":
		return &d.Network
	default:
		return &d.Unknown
	}
}

// Charge each completed window to its end date. Do not bridge two wakes,
// a manual stop or two different processes with an invented outage.
func (r *Recorder) finish(now time.Time, ok bool) {
	d := r.day(now)
	if !r.recoveryStart.IsZero() {
		bucket := d.recovery(r.kind)
		if ok {
			bucket.Verified.add(now.Sub(r.recoveryStart))
		} else {
			bucket.Interrupted++
		}
		r.recoveryStart = time.Time{}
	}
	r.account(now)
	r.offlineStart, r.gapStart = time.Time{}, time.Time{}
}

func (r *Recorder) account(now time.Time) {
	d := r.day(now)
	if !r.offlineStart.IsZero() {
		d.OfflineMS += now.Sub(r.offlineStart).Milliseconds()
		r.offlineStart = now
	}
	if !r.gapStart.IsZero() {
		d.UnverifiedMS += now.Sub(r.gapStart).Milliseconds()
		r.gapStart = now
	}
}

func (r *Recorder) Change(now time.Time, wake bool, path netwatch.Snapshot) {
	if r == nil {
		return
	}
	if wake {
		r.finish(now, false)
	}
	if r.recoveryStart.IsZero() {
		r.recoveryStart, r.kind = now, ""
		if wake {
			r.kind = path.WakeKind
			if r.kind == "" {
				r.kind = netwatch.WakeUnknown
			}
		}
	}
	r.account(now)
	d := r.day(now)
	switch {
	case !path.PathReadable:
		d.RouteUnknown++
	case !path.PathAvailable:
		d.NoRoute++
		r.offlineStart = now
		if r.verified && r.gapStart.IsZero() {
			r.gapStart = now
		}
		return
	}
	r.offlineStart = time.Time{}
}

// A dead worker can cancel the current check before it reports a failure.
func (r *Recorder) Retry() {
	if r != nil && r.verified && r.gapStart.IsZero() {
		r.gapStart = time.Now()
	}
}

// Observe all health probes, even if the UI suppressed a repeated event.
// A successful switch has its own post-commit GET and is counted separately.
func (r *Recorder) Probe(outcome string, elapsed time.Duration) {
	if r == nil {
		return
	}
	now := time.Now()
	d := r.day(now)
	r.resources.sample(d, now, false)
	r.account(now)
	urgent := false
	switch outcome {
	case "verified":
		d.GET.add(elapsed)
		urgent = !r.recoveryStart.IsZero() || !r.gapStart.IsZero()
		r.finish(now, true)
		r.verified = true
	case "discarded":
		d.Discarded++
	default:
		switch outcome {
		case "dns failure":
			d.DNS++
		case "timeout":
			d.Timeout++
		case "reset":
			d.Reset++
		case "bypass":
			d.Bypass++
		case "rejected":
			d.Rejected++
		default:
			d.Other++
		}
		if r.verified && r.gapStart.IsZero() {
			r.gapStart = now
			urgent = true
		}
	}
	r.flush(now, urgent)
}
