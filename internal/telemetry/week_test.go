package telemetry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"oretrace/internal/netwatch"
)

func TestWeekPersistsAcrossOwnersWithoutRawData(t *testing.T) {
	dir := t.TempDir()
	for range 2 {
		r := Open(dir)
		if r == nil {
			t.Fatal("disabled")
		}
		r.Connect(true, false, time.Second)
		for range 124 {
			r.Probe("verified", 31*time.Millisecond)
		}
		r.Probe("private-host-subscription-url", time.Second)
		r.Switch(false, time.Second)
		r.Probe("verified", 3*time.Second)
		r.Close()
	}
	path := filepath.Join(dir, filename)
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "private-host") || len(data) > 16000 {
		t.Fatal(err, len(data))
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe stats file")
	}
	var report strings.Builder
	if err := Print(&report, dir); err != nil || !strings.Contains(report.String(), "GET 250") || !strings.Contains(report.String(), "other 2") {
		t.Fatal(err, report.String())
	}
}

func TestSevenDaysAndPrivateRead(t *testing.T) {
	dir := t.TempDir()
	r := Open(dir)
	now := time.Now()
	for i := 9; i >= 0; i-- {
		when := now.AddDate(0, 0, -i)
		r.day(when).GET.add(time.Duration(i) * time.Second)
		r.flush(when, true)
	}
	r.Close()
	week, err := read(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range week.Days {
		if d.GET.Count != 1 || d.GET.MaxMS > 6000 {
			t.Fatal(d)
		}
	}
	future, err := read(dir, now.Add(8*24*time.Hour))
	if err != nil || future.Days != [7]Day{} {
		t.Fatal("stale statistics")
	}
	path := filepath.Join(dir, filename)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if Open(dir) != nil {
		t.Fatal("accepted unsafe permissions")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "missing"), path); err != nil {
		t.Fatal(err)
	}
	if Open(dir) != nil {
		t.Fatal("accepted symlink")
	}
}

func TestTimelineGapsAndRepeatedWakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &Recorder{}
		r.Probe("verified", time.Second)
		path := netwatch.Snapshot{PathReadable: true, WakeKind: netwatch.WakeDark}
		r.Change(time.Now(), true, path)
		time.Sleep(3 * time.Second)
		r.Change(time.Now(), true, path)
		time.Sleep(4 * time.Second)
		path.WakeKind = netwatch.WakeLid
		r.Change(time.Now(), true, path)
		time.Sleep(5 * time.Second)
		path.PathAvailable = true
		r.Change(time.Now(), false, path)
		for range 4 {
			time.Sleep(5 * time.Second)
			r.Probe("dns failure", time.Second)
		}
		r.Probe("discarded", time.Second)
		time.Sleep(time.Second)
		r.Probe("verified", time.Second)
		d := r.day(time.Now())
		if d.Dark.Interrupted != 2 || d.Lid.Verified.MaxMS != 26000 || d.OfflineMS != 12000 || d.UnverifiedMS != 33000 || d.DNS != 4 || d.Discarded != 1 {
			t.Fatal(*d)
		}
		r.Change(time.Now(), false, path)
		r.Probe("timeout", time.Second)
		time.Sleep(2 * time.Second)
		r.Switch(true, time.Second)
		if d.Network.Verified.Count != 1 || d.UnverifiedMS != 35000 {
			t.Fatal(*d)
		}
		r.Retry()
		time.Sleep(time.Second)
		r.Retry()
		time.Sleep(3 * time.Second)
		r.Probe("verified", time.Second)
		if d.UnverifiedMS != 39000 {
			t.Fatal(*d)
		}
	})
}

func TestResourceDeltasAreBoundToOneCore(t *testing.T) {
	d, s := Day{}, sampler{}
	start := time.Now()
	for i, c := range []counters{
		{1, 100, 10, 20, true, true},
		{1001, 200, 30, 30, true, true},
		{2, 110, 5, 8, true, true}, // counters reset
		{},                         // unobservable
		{6000, 180, 90, 90, true, true},
	} {
		s.update(&d, start.Add(time.Duration(i)*time.Second), c)
	}
	if d.Samples != 4 || d.CPUTimeNS != 1000 || d.SampleTimeNS != 1e9 || d.PeakRSS != 200 || d.TrafficSamples != 1 || d.Received != 20 || d.Sent != 10 {
		t.Fatal(d)
	}
}

func TestTruncatedWeekCanRecoverAndCountEarlyCoreFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, filename)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	r := Open(dir)
	if r == nil {
		t.Fatal("disabled after truncated snapshot")
	}
	r.Core(0, "", false)()
	r.Core(0, "", true)()
	r.Connect(false, false, time.Second)
	r.Close()
	w, err := read(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	d := w.Days[dayNumber(time.Now())%7]
	if d.CoreStarts != 2 || d.Restarts != 1 || d.FastRestarts != 1 || d.ConnectFailed != 1 {
		t.Fatal(d)
	}
}
