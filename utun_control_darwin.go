package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"

	"oretrace/internal/netwatch"
)

// Ignore scoped Apple service routes. A competing VPN can own either
// a global default or two half-defaults, even when Wi-Fi is still up.
func checkUTUNRoutes() error {
	raw, err := route.FetchRIB(unix.AF_UNSPEC, route.RIBTypeRoute, 0)
	if err != nil {
		return errors.New("cannot inspect macOS routes before TUN")
	}
	messages, err := route.ParseRIB(route.RIBTypeRoute, raw)
	if err != nil {
		return errors.New("cannot inspect macOS routes before TUN")
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return errors.New("cannot inspect macOS interfaces before TUN")
	}
	for _, iface := range interfaces {
		if !strings.HasPrefix(iface.Name, "utun") {
			continue
		}
		for _, msg := range messages {
			if r, ok := msg.(*route.RouteMessage); ok && r.Index == iface.Index && coversInternet(r) {
				return errors.New("another VPN owns the default route · disconnect it before TUN")
			}
		}
	}
	return nil
}

func coversInternet(r *route.RouteMessage) bool {
	if r.Flags&unix.RTF_UP == 0 || r.Flags&(unix.RTF_HOST|unix.RTF_IFSCOPE|unix.RTF_REJECT|unix.RTF_BLACKHOLE) != 0 || len(r.Addrs) <= unix.RTAX_DST {
		return false
	}
	if len(r.Addrs) <= unix.RTAX_NETMASK || r.Addrs[unix.RTAX_NETMASK] == nil {
		return netwatch.ZeroRouteAddress(r.Addrs[unix.RTAX_DST])
	}
	switch mask := r.Addrs[unix.RTAX_NETMASK].(type) {
	case *route.Inet4Addr:
		return mask.IP == [4]byte{} || mask.IP == [4]byte{128}
	case *route.Inet6Addr:
		return mask.IP == [16]byte{} || mask.IP == [16]byte{128}
	}
	return false
}

// The admin prompt runs only the bundled, fixed-function device helper. The
// private channel carries one FD, lifecycle codes and an optional 80-bit policy digest.
const authorizeUTUN = `on run argv
 set tool to quoted form of (item 1 of argv)
 set pipePath to quoted form of (item 2 of argv)
 set ownerID to quoted form of (item 3 of argv)
 set ownerPID to quoted form of (item 4 of argv)
 do shell script "exec " & tool & " " & pipePath & " " & ownerID & " " & ownerPID with administrator privileges with prompt "Oretrace needs to create a temporary TUN interface, routes and DNS until disconnect."
end run`

type utunDevice struct {
	guardIP net.IP
	conn    *net.UnixConn
	file    *os.File
	name    string
	done    chan struct{}
	active  bool
}

func (d *utunDevice) close() {
	d.file.Close()
	if d.done == nil {
		d.conn.Close()
		return
	}
	// Signal EOF, then let the helper release DNS and the device before
	// another profile attempts to install its routes.
	_ = d.conn.CloseWrite()
	defer d.conn.Close()
	select {
	case <-d.done:
	case <-time.After(3 * time.Second):
	}
}

func openUTUN(ctx context.Context, installed bool) (*utunDevice, error) {
	if os.Geteuid() == 0 {
		return nil, errors.New("run Oretrace as your normal user, without sudo")
	}
	if installed {
		conn, err := serviceRequest(ctx, 'O')
		if err != nil {
			return nil, err
		}
		return receiveDevice(conn, nil)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, err
	}
	helper := filepath.Join(filepath.Dir(path), "oretrace-utun")
	info, err := os.Lstat(helper)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("missing or unsafe oretrace-utun · run macos/utun/build.sh")
	}
	dir, err := os.MkdirTemp("/tmp", "oretrace-tun-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(dir)
	addr := &net.UnixAddr{Name: filepath.Join(dir, "control"), Net: "unix"}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, err
	}
	defer listener.Close()
	cmd := exec.Command("/usr/bin/osascript", "-e", authorizeUTUN, helper, addr.Name, strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getpid()))
	cmd.SysProcAttr = &unix.SysProcAttr{Setpgid: true}
	if err = cmd.Start(); err != nil {
		return nil, errors.New("could not request macOS authorization")
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done); listener.Close() }()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	listener.SetDeadline(time.Now().Add(2 * time.Minute))
	conn, err := listener.AcceptUnix()
	if err != nil {
		_ = cmd.Process.Kill()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("TUN authorization cancelled or helper unavailable")
	}
	if !rootPeer(conn) {
		conn.Close()
		return nil, errors.New("invalid macOS tunnel helper identity")
	}
	return receiveDevice(conn, done)
}

func receiveDevice(conn *net.UnixConn, done chan struct{}) (*utunDevice, error) {
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	file, err := receiveUTUN(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	name, err := unix.GetsockoptString(int(file.Fd()), 2, 2) // SYSPROTO_CONTROL, UTUN_OPT_IFNAME
	if err != nil {
		file.Close()
		conn.Close()
		return nil, errors.New("helper did not provide a macOS utun device")
	}
	conn.SetDeadline(time.Time{})
	return &utunDevice{conn: conn, file: file, name: name, done: done}, nil
}

func receiveUTUN(c *net.UnixConn) (*os.File, error) {
	var code [1]byte
	control := make([]byte, unix.CmsgSpace(4))
	n, size, flags, _, err := c.ReadMsgUnix(code[:], control)
	if err != nil || n != 1 || code[0] != 'F' || flags&unix.MSG_CTRUNC != 0 {
		return nil, utunError(code[0])
	}
	messages, err := unix.ParseSocketControlMessage(control[:size])
	if err != nil || len(messages) != 1 {
		return nil, errors.New("missing TUN descriptor")
	}
	fds, err := unix.ParseUnixRights(&messages[0])
	if err != nil || len(fds) != 1 {
		for _, fd := range fds {
			unix.Close(fd)
		}
		return nil, errors.New("invalid TUN descriptor")
	}
	unix.CloseOnExec(fds[0])
	return os.NewFile(uintptr(fds[0]), "utun"), nil
}

func (d *utunDevice) activate() error {
	if d.active {
		return nil
	}
	d.conn.SetDeadline(time.Now().Add(10 * time.Second))
	defer d.conn.SetDeadline(time.Time{})
	packet := []byte{'A'}
	if len(d.guardIP) > 0 {
		if len(d.guardIP) != 16 {
			return errGuardPolicy
		}
		packet = append([]byte{'G'}, d.guardIP[6:]...)
	}
	if _, err := d.conn.Write(packet); err != nil {
		return errors.New("TUN helper stopped before activation")
	}
	var code [1]byte
	if _, err := io.ReadFull(d.conn, code[:]); err != nil || code[0] != 'Y' {
		return utunError(code[0])
	}
	if d.done == nil {
		d.done = make(chan struct{})
		go func() {
			var closed [1]byte
			_, _ = d.conn.Read(closed[:])
			close(d.done)
		}()
	}
	d.active = true
	return nil
}

func utunError(code byte) error {
	switch code {
	case 'X':
		return errors.New("TUN helper rejected this build · run oretrace helper install")
	case 'U':
		return errors.New("macOS could not create utun")
	case 'I':
		return errors.New("macOS could not configure tunnel addresses")
	case 'R':
		return errors.New("could not add TUN routes · check for another active VPN")
	case 'D':
		return errors.New("could not publish temporary TUN DNS")
	}
	return errors.New("macOS TUN helper stopped unexpectedly")
}
