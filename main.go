package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"oretrace/geo"
)

const version = "0.1.0-dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "internal-guard-version" {
		fmt.Print("guard-v1")
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-guard-ready" {
		if !guardReady() {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-split-version" {
		fmt.Print(geo.Version())
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "internal-utun-core" {
		os.Exit(runUTUNWorker())
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	if len(os.Args) == 2 && (os.Args[1] == "internal-tun-session-v1" || os.Args[1] == "internal-tun-session-v2" || os.Args[1] == "internal-tun-session-v3" || os.Args[1] == "internal-tun-check-v1") {
		os.Exit(ownerMain(ctx, os.Args[1] == "internal-tun-check-v1"))
	}
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "oretrace:", err)
		os.Exit(1)
	}
}
