//go:build !darwin || !cgo

package telemetry

func readCounters(int, string) counters { return counters{} }
