//go:build darwin && cgo

package main

/*
#include <stddef.h>
*/
import "C"

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	pin "oretrace/internal/endpoint"
	"os"
	"strconv"
	"strings"
	"unsafe"

	xray "github.com/xtls/libxray/xray"
	"golang.org/x/sys/unix"
)

const (
	packetMTU   = 1280
	maxOutbound = 2 << 20
	tunFDEnv    = "xray.tun.fd"
)

// OretraceCoreStart starts exactly one embedded core in the provider process.
// The NetworkExtension packet adapter retains ownership of fd. Xray duplicates it.
//
//export OretraceCoreStart
func OretraceCoreStart(fd C.int, outbound *C.uchar, count C.size_t, endpoint *C.char) C.int {
	if fd < 0 || outbound == nil || count == 0 || count > maxOutbound || endpoint == nil {
		return 1
	}
	socketType, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || socketType != unix.SOCK_DGRAM {
		return 1
	}
	raw := C.GoBytes(unsafe.Pointer(outbound), C.int(count))
	config, err := makeTunnelConfig(int(fd), raw, C.GoString(endpoint))
	if err != nil {
		return 1
	}
	previousFD, hadPreviousFD := os.LookupEnv(tunFDEnv)
	err = xray.RunXray(string(config))
	if hadPreviousFD {
		_ = os.Setenv(tunFDEnv, previousFD)
	} else {
		_ = os.Unsetenv(tunFDEnv)
	}
	if err != nil {
		return 2
	}
	return 0
}

//export OretraceCoreStop
func OretraceCoreStop() {
	_ = xray.StopXray()
}

//export OretraceCoreRunning
func OretraceCoreRunning() C.int {
	if xray.GetXrayState() {
		return 1
	}
	return 0
}

func main() {}

type outboundConfig struct {
	Protocol string         `json:"protocol"`
	Settings map[string]any `json:"settings"`
	Stream   map[string]any `json:"streamSettings,omitempty"`
}

func makeTunnelConfig(fd int, raw []byte, endpoint string) ([]byte, error) {
	ip, err := netip.ParseAddr(endpoint)
	if err != nil || ip.Zone() != "" || ip.Is4In6() || ip.IsUnspecified() || ip.IsMulticast() {
		return nil, errors.New("invalid tunnel endpoint")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	var outbound outboundConfig
	if decoder.Decode(&outbound) != nil || decoder.Decode(new(any)) != io.EOF || outbound.Settings == nil ||
		!safeTunnelValue(outbound.Settings) || !safeTunnelValue(outbound.Stream) {
		return nil, errors.New("unsupported tunnel outbound")
	}
	for key := range outbound.Stream {
		if strings.EqualFold(key, "address") || strings.EqualFold(key, "port") {
			return nil, errors.New("tunnel transport must use the pinned endpoint")
		}
	}
	switch outbound.Protocol {
	case "vless", "vmess", "trojan", "shadowsocks", "hysteria":
	default:
		return nil, errors.New("unsupported tunnel protocol")
	}
	server, err := pin.SingleServer(outbound.Settings)
	if err != nil {
		return nil, err
	}
	name, ok := server["address"].(string)
	if !ok || name == "" {
		return nil, errors.New("tunnel outbound requires a server address")
	}
	if original, err := netip.ParseAddr(name); err == nil && original.Unmap() != ip {
		return nil, errors.New("tunnel endpoint does not match the outbound address")
	}
	if err := pin.PreserveOriginalName(outbound.Stream, name); err != nil {
		return nil, err
	}
	server["address"] = ip.String()
	return json.Marshal(map[string]any{
		"env": map[string]string{tunFDEnv: strconv.Itoa(fd)},
		"log": map[string]string{"loglevel": "none"},
		"inbounds": []map[string]any{{
			"protocol": "tun", "tag": "oretrace-tun",
			"settings": map[string]any{"name": "oretrace-packet-flow", "mtu": packetMTU},
		}},
		"outbounds": []outboundConfig{outbound},
	})
}

// The app supplies one standalone outbound. Reject fields that could create a
// secondary dial path, access local files, bind sockets, or alter the packet flow.
func safeTunnelValue(value any) bool {
	switch object := value.(type) {
	case map[string]any:
		for key, item := range object {
			switch strings.ToLower(key) {
			case "masterkeylog", "keylog", "keyfile", "certificatefile", "ocspfile",
				"pinnedpeercertificatechainsha256", "dialerproxy", "proxysettings", "sockopt",
				"reverse", "finalmask", "tun", "unix", "script", "lua", "downloadsettings",
				"target", "dest", "echsocketsettings":
				return false
			case "allowinsecure", "show":
				if enabled, ok := item.(bool); !ok || enabled {
					return false
				}
			case "echconfiglist":
				if list, ok := item.(string); !ok || strings.Contains(list, "://") {
					return false
				}
			}
			if !safeTunnelValue(item) {
				return false
			}
		}
	case []any:
		for _, item := range object {
			if !safeTunnelValue(item) {
				return false
			}
		}
	}
	return true
}
