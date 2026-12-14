package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"oretrace/internal/ipc"
	"oretrace/internal/library"
)

func readSwitchIDs(ctx context.Context, in io.Reader, requests chan<- profile, cancel context.CancelFunc) {
	defer cancel()
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 128), 256)
	for scan.Scan() {
		id := scan.Text()
		if id == "" || strings.ContainsAny(id, " \t\r\x00") {
			return
		}
		select {
		case requests <- profile{ID: id}:
		case <-ctx.Done():
			return
		default:
			return
		}
	}
}

func connectCommand(ctx context.Context, cfg runOptions, directory string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	tray := cfg.tun && os.Getenv("ORETRACE_TRAY_SWITCH") == "1"
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if tray {
		requests := make(chan profile, 1)
		cfg.tunSwitch = requests
		go readSwitchIDs(ctx, stdin, requests, cancel)
	}
	if cfg.tun && os.Getenv("ORETRACE_REQUIRE_HELPER") == "1" {
		cfg.requireOwner = true
	}
	p, err := connectProfile(directory, args)
	if err != nil {
		return err
	}
	report, err := connectReporter(cfg, p, stdout, stderr, tray && os.Getenv(ipc.Env) == ipc.Version)
	if err != nil {
		return err
	}
	remembered := false
	return runSession(ctx, cfg, p, func(event sessionEvent) {
		if event.State == tunSwitched {
			if next, err := library.LoadProfileByID(directory, event.Detail); err == nil {
				p = next
				remembered = false
			}
		}
		if report(event) != nil {
			cancel()
			return
		}
		if event.State == online && !remembered {
			remembered = true
			if err := library.RememberProfile(directory, p); err != nil {
				fmt.Fprintln(stderr, "Could not remember the verified profile")
			}
		}
	})
}

func connectProfile(directory string, args []string) (profile, error) {
	if len(args) == 1 && args[0] != "--last" {
		return library.LoadProfileByID(directory, args[0])
	}
	profiles, err := library.LoadProfiles(directory)
	if err != nil {
		return profile{}, err
	}
	if len(args) != 1 {
		return profile{}, errors.New("usage: oretrace connect ID | --last")
	}
	index, err := library.RecentProfile(directory, profiles)
	if errors.Is(err, os.ErrNotExist) {
		return profile{}, errors.New("there is no previously verified profile")
	}
	if err != nil {
		return profile{}, err
	}
	return profiles[index], nil
}
