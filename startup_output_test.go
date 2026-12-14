package main

import (
	"strings"
	"testing"
)

func TestStartupOutput(t *testing.T) {
	ready := make(chan struct{})
	out := &startupOutput{started: ready}
	write := func(s string) {
		t.Helper()
		if n, err := out.Write([]byte(s)); err != nil || n != len(s) {
			t.Fatalf("write: %d, %v", n, err)
		}
	}
	write("unrelated message started\ncore: Xray failed\n")
	write(strings.Repeat("x", 1024) + "\ncore: X")
	write("ray test started\r")
	select {
	case <-ready:
		t.Fatal("accepted incomplete line")
	default:
	}
	write("\ncore: Xray test started\n")
	select {
	case <-ready:
	default:
		t.Fatal("missed startup")
	}
	write("core: Xray test started\n")
}

func BenchmarkCoreAfterStartup(b *testing.B) {
	out := &startupOutput{started: make(chan struct{})}
	out.Write([]byte("core: Xray test started\n"))
	line := []byte(strings.Repeat("log line\n", 64))
	for b.Loop() {
		out.Write(line)
	}
}
