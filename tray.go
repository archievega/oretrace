package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"oretrace/internal/library"
)

type trayRequest struct {
	Action string
	ID     string
}

// Closing this channel's transport only detaches a view. Only explicit
// requests can change the lifetime of the tunnel.
type trayView struct {
	net.Conn
	reader   *json.Decoder
	requests chan trayRequest
}

func (v *trayView) send(req trayRequest) error {
	_ = v.SetWriteDeadline(time.Now().Add(time.Second))
	return json.NewEncoder(v).Encode(req)
}

func trayCommand(ctx context.Context, cfg settings, directory string, args []string, in io.Reader, out io.Writer) error {
	if runtime.GOOS != "darwin" {
		return errors.New("the menu bar requires macOS")
	}
	action := "open"
	if len(args) > 1 {
		return errors.New("expected at most one menu command")
	}
	if len(args) == 1 {
		action = args[0]
	}
	switch action {
	case "open", "panel", "serve", "attach", "status", "disconnect", "quit":
	default:
		return errors.New("usage: oretrace-tray [panel | open | attach | status | disconnect | quit]")
	}
	root, err := sessionStateDirectory()
	if err != nil {
		return err
	}
	socket := filepath.Join(root, "tray.sock")
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if action == "serve" {
		lock, err := lockSessionResource(ctx, "tray.lock", "menu bar")
		if err != nil {
			return err
		}
		defer lock.Close()
		return serveTray(ctx, socket, exe, directory, cfg.Xray)
	}
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if (action == "open" || action == "panel") && (errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)) {
		cmd := exec.Command(exe, "--config-dir", directory, "--xray", cfg.Xray, "tray", "serve")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err = cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			time.Sleep(50 * time.Millisecond)
			conn, err = net.DialTimeout("unix", socket, 500*time.Millisecond)
			if err == nil {
				break
			}
		}
	}
	if err != nil || conn == nil {
		return errors.New("menu bar unavailable · run oretrace-tray to start it")
	}
	defer conn.Close()
	v := &trayView{Conn: conn, reader: json.NewDecoder(conn)}
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	if err = v.send(trayRequest{Action: action}); err != nil {
		return err
	}
	var initial traySnapshot
	if err = v.reader.Decode(&initial); err != nil {
		if action == "panel" && errors.Is(err, io.EOF) {
			return errors.New("menu bar closed the request · quit the previous tray version before switching")
		}
		return errors.New("menu bar did not respond")
	}
	if action == "attach" {
		_ = conn.SetReadDeadline(time.Time{})
		profiles, err := library.LoadProfiles(directory)
		if err != nil {
			return err
		}
		cfg.tun = true
		stopSender := v.startSender()
		defer stopSender()
		return runTUIView(ctx, cfg, directory, profiles, in, out, v, initial)
	}
	if action == "status" {
		fmt.Fprintln(out, strings.TrimSpace((settings{tun: true}).sessionLabel(initial.Event.State)+" "+initial.Active.Name))
	}
	return nil
}

type trayInput struct {
	trayRequest
	conn net.Conn
}

func readTrayClient(ctx context.Context, c net.Conn, requests chan<- trayInput) {
	send := func(req trayRequest) bool {
		select {
		case requests <- trayInput{req, c}:
			return true
		case <-ctx.Done():
			return false
		}
	}
	defer send(trayRequest{Action: "detach"})
	_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
	scanner := bufio.NewScanner(c)
	scanner.Buffer(make([]byte, 1024), 1024)
	attached := false
	for scanner.Scan() {
		var req trayRequest
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			return
		}
		if !attached {
			switch req.Action {
			case "attach":
				attached = true
				_ = c.SetReadDeadline(time.Time{})
			case "status", "open", "panel", "disconnect", "quit":
				send(req)
				return
			default:
				return
			}
		} else if req.Action != "connect" && req.Action != "disconnect" {
			return
		}
		if !send(req) {
			return
		}
	}
}

func serveTray(ctx context.Context, socket, exe, directory, xray string) error {
	// The exclusive tray lock is held for the entire socket lifetime.
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("unexpected file at tray socket")
		}
		if err = os.Remove(socket); err != nil {
			return err
		}
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	client := filepath.Join(filepath.Dir(exe), "..", "oretrace", "oretrace")
	if info, err := os.Stat(client); err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return errors.New("missing installed Oretrace client")
	}
	menu := exec.Command(filepath.Join(filepath.Dir(exe), "oretrace-menu"), exe, directory, xray)
	stdin, err := menu.StdinPipe()
	if err != nil {
		return err
	}
	defer stdin.Close()
	stdout, err := menu.StdoutPipe()
	if err != nil {
		return err
	}
	if err = menu.Start(); err != nil {
		return err
	}
	commands := make(chan trayMenuCommand, 4)
	go func() {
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
		_ = menu.Wait()
		close(commands)
	}()
	signals, unsubscribe := subscribeConnectionChanges()
	defer unsubscribe()
	network := trayNetwork{signals: signals, read: newNetworkPathReader(), helper: serviceInstalled}
	return trayLoop(ctx, listener, directory, client, commands, stdin, time.Now, network)
}

type trayMenuCommand struct {
	Action, ID string
	Minutes    int
	WiFi       *wifiRequest
	Policy     *splitPolicy
	Revision   string
}

type trayMenuMessage struct {
	Label, Name, ID, Detail, Next               string
	Since, ResumeAt                             int64
	Library                                     *trayLibrary
	Running, Verified, Problem, Open, ShowPanel bool
}

func (s *traySession) menuMessage(action string) trayMenuMessage {
	state := s.Event.State
	target := s.Active
	if state == trayPaused {
		target = s.Paused
	}
	return trayMenuMessage{
		Label: (settings{tun: true}).sessionLabel(state), ID: target.ID, Name: target.Name,
		Detail: s.Event.Detail, Next: s.Next.Name, Since: s.Since, ResumeAt: s.ResumeAt,
		Running: s.process != nil || s.retries > 0, Verified: state == online,
		Problem: state == failed || state == unreachable || state == degraded,
		Open:    action == "open", ShowPanel: action == "panel",
	}
}

// Only arm after teardown. Recalculate from the wall clock on wake, since
// the monotonic timer may have stopped while macOS was asleep.
type pauseTimer struct {
	timer *time.Timer
	tick  <-chan time.Time
}

func (p *pauseTimer) stop() {
	if p.timer != nil {
		p.timer.Stop()
	}
	*p = pauseTimer{}
}
func (p *pauseTimer) sync(s *traySession, now func() time.Time) {
	if s.sleeping || s.Event.State != trayPaused {
		p.stop()
		return
	}
	if p.timer == nil {
		p.timer = time.NewTimer(time.Unix(s.ResumeAt, 0).Sub(now()))
		p.tick = p.timer.C
	}
}

func trayLoop(ctx context.Context, listener net.Listener, directory, client string, commands <-chan trayMenuCommand, menu io.Writer, now func() time.Time, network trayNetwork) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	requests := make(chan trayInput)
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				cancel()
				return
			}
			go readTrayClient(ctx, c, requests)
		}
	}()
	var library trayLibrary
	s := traySession{directory: directory, client: client, updates: make(chan trayUpdate, 8), network: network, library: &library}
	s.Event.State = offline
	views := map[net.Conn]bool{}
	defer func() {
		for c := range views {
			c.Close()
		}
	}()
	reply := func(c net.Conn) {
		_ = c.SetWriteDeadline(time.Now().Add(250 * time.Millisecond))
		if json.NewEncoder(c).Encode(s.traySnapshot) != nil {
			delete(views, c)
			c.Close()
		}
	}
	library.load(directory)
	var resumeTimer pauseTimer
	defer resumeTimer.stop()
	var login wifiLogin
	defer login.stop()
	publish := func(action string, includeLibrary bool) {
		msg := s.menuMessage(action)
		if includeLibrary {
			msg.Library = &library
		}
		if json.NewEncoder(menu).Encode(msg) != nil {
			cancel()
		}
	}
	publish("", true)
	for {
		before := s.traySnapshot
		libraryChanged := false
		quit := false
		select {
		case <-ctx.Done():
			quit = true
		case <-s.retry:
			s.checkReconnect()
		case <-network.signals:
			s.checkReconnect()
			if s.process != nil || s.retries > 0 || login.id != "" {
				if json.NewEncoder(menu).Encode(wifiReply{Result: "network"}) != nil {
					quit = true
				}
			}
		case result := <-login.replies:
			s.wifiResult(result.Result)
			if result.Result != "login" {
				login.stop()
			}
			if json.NewEncoder(menu).Encode(result) != nil {
				quit = true
			}
		case <-resumeTimer.tick:
			resumeTimer.stop()
			if now().Unix() >= s.ResumeAt {
				s.resume()
			}
		case command, ok := <-commands:
			if !ok {
				quit = true
				break
			}
			switch command.Action {
			case "split-read", "split-save":
				if command.Action == "split-save" {
					if err := checkSplitSupport(ctx, client); err != nil {
						if json.NewEncoder(menu).Encode(splitReply{SplitID: command.ID, ProblemText: err.Error()}) != nil {
							quit = true
						}
						break
					}
				}
				if err := replySplit(ctx, directory, command, menu); err != nil {
					quit = true
				}
			case "wifi":
				if command.WiFi != nil && command.WiFi.ID != "" && !s.sleeping {
					s.wifiResult("checking")
					login.start(ctx, *command.WiFi)
				}
			case "wifi-stop":
				if command.ID == login.id {
					login.stop()
					s.wifiResult("closed")
				}
			case "quit":
				quit = true
			case "library":
				library.load(directory)
				libraryChanged = true
			case "favorite":
				library.favorite(directory, command.ID)
				libraryChanged = true
			case "connect":
				s.connect(command.ID)
			case "disconnect":
				if command.ID != "" && (command.ID == s.Active.ID || command.ID == s.Paused.ID) {
					s.stop()
				}
			case "pause":
				s.pause(command.ID, command.Minutes, now())
			case "resume":
				if command.ID == s.Paused.ID {
					s.resume()
				}
			case "sleep":
				login.stop()
				s.wifiResult("closed")
				s.sleeping = true
				s.retry = nil
			case "wake":
				resumeTimer.stop()
				s.wake()
			}
		case u := <-s.updates:
			s.update(u)
		case r := <-requests:
			switch r.Action {
			case "detach":
				delete(views, r.conn)
				r.conn.Close()
				continue
			case "attach":
				views[r.conn] = true
				reply(r.conn)
				continue
			case "connect":
				s.connect(r.ID)
			case "disconnect":
				s.stop()
			case "open", "panel":
				publish(r.Action, false)
			case "quit":
				quit = true
			}
			if !views[r.conn] {
				reply(r.conn)
			}
		}
		resumeTimer.sync(&s, now)
		if before.Event.State != online && s.Event.State == online {
			libraryChanged = library.verified(directory, s.Active.ID)
		}
		if before != s.traySnapshot {
			for c := range views {
				reply(c)
			}
		}
		if before != s.traySnapshot || libraryChanged {
			publish("", libraryChanged)
		}
		if quit {
			s.stop()
			for s.process != nil {
				s.update(<-s.updates)
			}
			return nil
		}
	}
}
