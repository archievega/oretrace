package netwatch

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestDarkToLidInvalidatesBackgroundCheckOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var slept time.Duration
		var kind atomic.Value
		kind.Store(WakeUnknown)
		m := watch(ctx,
			func() (time.Duration, bool) { return slept, true },
			func() (Path, bool) { return Path{Available: true}, true }, nil,
			func() WakeKind { return kind.Load().(WakeKind) })
		synctest.Wait()
		slept = minDetectedSleep
		if v := m.Sample(); v.WakeKind != WakeUnknown {
			t.Fatal(v)
		}
		kind.Store(WakeDark)
		first := m.Sample()
		if first.Wakes != 1 || first.WakeKind != WakeDark {
			t.Fatal(first)
		}
		<-m.Events
		kind.Store(WakeLid)
		if m.Verify(first.Generation) {
			t.Fatal("background result accepted")
		}
		if v := m.Sample(); v.Wakes != 2 || v.WakeKind != WakeLid || v.Paths != 0 {
			t.Fatal(v)
		}
		<-m.Events
		time.Sleep(4 * PollInterval)
		if m.Sample().Wakes != 2 || len(m.Events) != 0 {
			t.Fatal("duplicate promotion")
		}
	})
}
