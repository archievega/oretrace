package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"

	"golang.org/x/sys/unix"
)

var errSessionResourceBusy = errors.New("another Oretrace session owns this network resource")

// All macOS network modes and helper installation share one lease.
func lockMacOSNetwork(ctx context.Context) (*os.File, error) {
	return lockSessionResource(ctx, "macos-network-mode.lock", "Oretrace macOS networking")
}

// lockSOCKSPort serializes Oretrace sessions for this account and port. The
// listener itself still has to bind successfully alongside unrelated programs.
func lockSOCKSPort(ctx context.Context, port int) (*os.File, error) {
	return lockSessionResource(ctx, fmt.Sprintf("socks-%d.lock", port), fmt.Sprintf("SOCKS5 port %d", port))
}

func lockSessionResource(ctx context.Context, name, resource string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	directory, err := sessionStateDirectory()
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create Oretrace session lock directory: %w", err)
	}
	root, err := unix.Open(directory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open Oretrace session lock directory: %w", err)
	}
	defer unix.Close(root)
	uid := uint32(os.Geteuid())
	var info unix.Stat_t
	if err := unix.Fstat(root, &info); err != nil || info.Uid != uid || info.Mode&07777 != 0700 {
		return nil, errors.New("Oretrace session lock directory must be owned by this account with permissions 0700")
	}

	fd, err := unix.Openat(root, name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, fmt.Errorf("open Oretrace session lock: %w", err)
	}
	locked := false
	defer func() {
		if !locked {
			_ = unix.Close(fd)
		}
	}()
	if err := unix.Fstat(fd, &info); err != nil || info.Uid != uid || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&07777 != 0600 || info.Nlink != 1 {
		return nil, errors.New("Oretrace session lock must be a regular file owned by this account with permissions 0600")
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return nil, fmt.Errorf("%w: %s", errSessionResourceBusy, resource)
	}
	if err != nil {
		return nil, fmt.Errorf("lock Oretrace session: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	locked = true
	return os.NewFile(uintptr(fd), name), nil
}

func sessionStateDirectory() (string, error) {
	account, err := user.Current()
	if err != nil || !filepath.IsAbs(account.HomeDir) {
		return "", errors.New("could not find the account home directory for Oretrace session state")
	}
	return filepath.Join(account.HomeDir, ".oretrace-session-locks"), nil
}
