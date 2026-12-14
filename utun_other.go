//go:build !darwin

package main

import (
	"context"
	"errors"
	"io"
)

func ownerMain(context.Context, bool) int             { return 1 }
func runUTUNWorker() int                              { return 1 }
func guardReady() bool                                { return false }
func serviceInstalled() (bool, error)                 { return false, nil }
func checkSplitSupport(context.Context, string) error { return nil }
func superviseUTUN(context.Context, runOptions, profile, func(sessionEvent)) error {
	return errors.New("native utun requires macOS")
}

func serviceCommand(context.Context, []string, io.Writer) error {
	return errors.New("the TUN helper requires macOS")
}
