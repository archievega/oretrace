package telemetry

import (
	"fmt"
	"io"
	"time"
)

func Print(out io.Writer, dir string) error {
	now := time.Now()
	w, err := read(dir, now)
	if err != nil {
		return err
	}
	return w.print(out, now)
}

func (d distribution) String() string {
	if d.Count <= 0 {
		return "0"
	}
	return fmt.Sprintf("%d (avg %d / max %d ms)", d.Count, d.TotalMS/d.Count, d.MaxMS)
}

func (w Week) print(out io.Writer, now time.Time) error {
	if w.Updated == 0 || dayNumber(time.Unix(w.Updated, 0)) <= dayNumber(now)-7 {
		_, err := fmt.Fprintln(out, "No local TUN statistics for the past seven UTC days.")
		return err
	}
	fmt.Fprintf(out, "Local TUN · seven UTC days · saved %s\n", time.Unix(w.Updated, 0).UTC().Format(time.RFC3339))
	fmt.Fprintln(out, "Verified counts include mean and maximum duration. Gaps run from a failed check or a missing route or core until verification, a new wake or stop.")
	today := dayNumber(now)
	for n := today - 6; n <= today; n++ {
		d := w.Days[n%7]
		if d.UTC != n {
			continue
		}
		fmt.Fprintf(out, "\n%s UTC · GET %s · discarded %d\n", time.Unix(n*86400, 0).UTC().Format(time.DateOnly), d.GET, d.Discarded)
		fmt.Fprintf(out, "  Connect %s · failed %d · stopped %d · switch %s · switch failed %d\n", d.Connect, d.ConnectFailed, d.Stopped, d.Switch, d.SwitchFailed)
		fmt.Fprintf(out, "  Core starts %d · restarts %d (fast %d) · unverified %s · no route %s (%d events) · unknown route %d\n", d.CoreStarts, d.Restarts, d.FastRestarts, time.Duration(d.UnverifiedMS)*time.Millisecond, time.Duration(d.OfflineMS)*time.Millisecond, d.NoRoute, d.RouteUnknown)
		fmt.Fprintf(out, "  Failed GETs · DNS %d · timeout %d · reset %d · bypass %d · rejected %d · other %d\n", d.DNS, d.Timeout, d.Reset, d.Bypass, d.Rejected, d.Other)
		for _, item := range []struct {
			name  string
			value Recovery
		}{
			{"Lid open", d.Lid}, {"Foreground", d.Foreground}, {"Background", d.Dark}, {"Unknown wake", d.Unknown}, {"Network change", d.Network},
		} {
			if item.value.Verified.Count+item.value.Interrupted > 0 {
				fmt.Fprintf(out, "  %s · recovered %s · interrupted %d\n", item.name, item.value.Verified, item.value.Interrupted)
			}
		}
		if d.SampleTimeNS > 0 {
			fmt.Fprintf(out, "  Core CPU %.2f%% · peak sampled RSS %.1f MiB (%d samples)\n", 100*float64(d.CPUTimeNS)/float64(d.SampleTimeNS), float64(d.PeakRSS)/(1<<20), d.Samples)
		}
		if d.TrafficSamples > 0 {
			fmt.Fprintf(out, "  TUN received %.2f MiB · sent %.2f MiB\n", float64(d.Received)/(1<<20), float64(d.Sent)/(1<<20))
		}
	}
	return nil
}
