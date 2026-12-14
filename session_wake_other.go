//go:build !darwin

package main

import "time"

func sleepClock() func() (time.Duration, bool) {
	start := time.Now()
	return func() (time.Duration, bool) {
		now := time.Now()
		return now.Round(0).Sub(start.Round(0)) - now.Sub(start), true
	}
}

func newNetworkPathReader() func() (networkPath, bool) {
	return func() (networkPath, bool) { return networkPath{available: true}, true }
}
