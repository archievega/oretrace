// Package config owns settings.json. Network mode, live channels, and
// temporary paths belong to a single run and are never decoded here.
package config

import (
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
)

const DefaultProbeURL = "https://www.gstatic.com/generate_204"

type Settings struct {
	Xray         string `json:"xray"`
	SOCKSPort    int    `json:"socksPort"`
	ProbeURL     string `json:"probeURL"`
	Accent       string `json:"accent"`
	UserAgent    string `json:"userAgent"`
	ProxyHelper  string `json:"proxyHelper"`
	TunnelHelper string `json:"tunnelHelper"`
	MinecraftJar string `json:"minecraftJar"`
}

func Load(directory, defaultAgent string) (Settings, error) {
	cfg := Settings{
		Xray: "xray", SOCKSPort: 11080, ProbeURL: DefaultProbeURL,
		Accent: "#52E4B0", UserAgent: defaultAgent, ProxyHelper: "oretrace-macos-proxy",
		TunnelHelper: "oretrace-macos-tunnel",
	}
	file, err := os.Open(filepath.Join(directory, "settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	defer file.Close()
	d := json.NewDecoder(file)
	d.DisallowUnknownFields()
	if d.Decode(&cfg) != nil || d.Decode(new(any)) != io.EOF {
		return Settings{}, errors.New("invalid settings.json")
	}
	return cfg, nil
}

func (s Settings) Validate() error {
	if s.Xray == "" || s.SOCKSPort < 1 || s.SOCKSPort > 65535 {
		return errors.New("configure an Xray executable and a SOCKS5 port between 1 and 65535")
	}
	if s.ProbeURL != "" {
		u, err := url.Parse(s.ProbeURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
			return errors.New("probeURL must be an HTTP(S) URL or an empty string")
		}
	}
	if s.Accent != "" && !hexColor.MatchString(s.Accent) {
		return errors.New("accent must be a #RRGGBB color or an empty string")
	}
	return nil
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
