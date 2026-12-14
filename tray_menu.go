package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"time"
)

const trayMenuWriteTimeout = 2 * time.Second

type trayMenuWrite struct {
	data    []byte
	written chan struct{}
}

// The session owns the menu, not the other way around. Each incarnation has
// separate pipes and command queues so late replies cannot cross a restart.
type trayMenu struct {
	path     string
	args     []string
	commands <-chan trayMenuCommand
	messages chan<- trayMenuWrite
	cancel   context.CancelFunc
	done     <-chan struct{}

	started  time.Time
	failures int
	retry    <-chan time.Time
	pending  string
	written  <-chan struct{}
}

func (m *trayMenu) start(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, m.path, m.args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		stdin.Close()
		return err
	}
	// Swift normally exits on stdin EOF. Bound shutdown even if its UI
	// is hung, and interrupt any outstanding read of the command pipe.
	cmd.Cancel = func() error {
		stdout.Close()
		return stdin.Close()
	}
	cmd.WaitDelay = 500 * time.Millisecond
	if err = cmd.Start(); err != nil {
		cancel()
		return err
	}

	commands := make(chan trayMenuCommand, 4)
	messages := make(chan trayMenuWrite, 16)
	writerDone := make(chan struct{})
	done := make(chan struct{})
	m.commands, m.messages, m.cancel, m.done = commands, messages, cancel, done
	m.started = time.Now()
	go func() {
		defer close(writerDone)
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-messages:
				// A large first snapshot alone can fill the pipe. Do not rely
				// on another event arriving to detect an unresponsive reader.
				timer := time.AfterFunc(trayMenuWriteTimeout, cancel)
				_, err := stdin.Write(msg.data)
				timer.Stop()
				if err != nil {
					cancel()
					return
				}
				if msg.written != nil {
					close(msg.written)
				}
			}
		}
	}()
	go func() {
		defer close(done)
		defer close(commands)
		defer func() { <-writerDone }()
		defer cmd.Wait()
		defer cancel()
		scanner := bufio.NewScanner(stdout)
		// A full custom policy may exceed Scanner's default 64 KiB.
		scanner.Buffer(make([]byte, 4096), 2<<20)
		for scanner.Scan() {
			var request trayMenuCommand
			if json.Unmarshal(scanner.Bytes(), &request) == nil {
				select {
				case commands <- request:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return nil
}

// Never let a stalled menu block the tunnel's event loop. A full queue
// retires this menu and the next one receives a fresh complete snapshot.
func (m *trayMenu) Write(data []byte) (int, error) {
	if !m.enqueue(trayMenuWrite{data: bytes.Clone(data)}) {
		return 0, io.ErrClosedPipe
	}
	return len(data), nil
}

func (m *trayMenu) enqueue(msg trayMenuWrite) bool {
	if m.messages == nil {
		return false
	}
	select {
	case m.messages <- msg:
		return true
	default:
		m.cancel()
		return false
	}
}

// Keep the latest open request until its complete line reaches the pipe.
// Merely queuing it behind a blocked snapshot is not delivery.
func (m *trayMenu) publish(msg trayMenuMessage, action string) {
	if action == "" {
		m.send(msg)
		return
	}
	m.pending, m.written = action, nil
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	written := make(chan struct{})
	if m.enqueue(trayMenuWrite{data: append(data, '\n'), written: written}) {
		m.written = written
	}
}

func (m *trayMenu) send(msg any) {
	_ = json.NewEncoder(m).Encode(msg)
}

func (m *trayMenu) stop() {
	if m.cancel != nil {
		m.cancel()
		<-m.done
	}
	select {
	case <-m.written:
		m.pending = ""
	default:
	}
	m.written = nil
	m.commands, m.messages, m.cancel, m.done = nil, nil, nil, nil
}

// A manual open/panel request can still start a fresh menu after a crash
// loop. Do not retry forever when the installed binary is broken.
func (m *trayMenu) scheduleRestart() {
	if !m.started.IsZero() && time.Since(m.started) >= time.Minute {
		m.failures = 0
	}
	m.started = time.Time{}
	delays := [...]time.Duration{250 * time.Millisecond, time.Second, 4 * time.Second}
	if m.failures < len(delays) {
		m.retry = time.After(delays[m.failures])
		m.failures++
	}
}
