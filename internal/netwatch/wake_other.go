//go:build !darwin

package netwatch

import "time"

const minDetectedSleep = 500 * time.Millisecond

func SleepClock() func() (time.Duration, bool) {
	start := time.Now()
	return func() (time.Duration, bool) {
		now := time.Now()
		return now.Round(0).Sub(start.Round(0)) - now.Sub(start), true
	}
}

func NewPathReader() func() (Path, bool) {
	return func() (Path, bool) { return Path{Available: true}, true }
}
