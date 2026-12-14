// Package library imports, validates and stores profiles and subscriptions.
package library

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/xtls/libxray/share"
)

const subscriptionLimit = 2 << 20

// Profile holds a standalone outbound or a validated outbound pool.
type Profile struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Group        string          `json:"group"`
	Protocol     string          `json:"protocol"`
	Transport    string          `json:"transport"`
	Security     string          `json:"security"`
	Endpoint     string          `json:"endpoint,omitempty"`
	Outbound     json.RawMessage `json:"outbound"`
	Pool         *RoutePool      `json:"pool,omitempty"`
	CollectionID string          `json:"-"`
	Refreshable  bool            `json:"-"`
}

func boundedRead(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, subscriptionLimit+1))
	if err != nil {
		return nil, errors.New("could not read subscription")
	}
	if len(body) > subscriptionLimit {
		return nil, errors.New("subscription exceeds 2 MiB")
	}
	return body, nil
}

type subscriptionResponse struct {
	title       string
	body        []byte
	etag        string
	notModified bool
}

func fetchSubscription(ctx context.Context, address string, headers http.Header, etag string) (subscriptionResponse, error) {
	var result subscriptionResponse
	u, err := SubscriptionURL(address)
	if err != nil {
		return result, err
	}
	redirected := false
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req.URL.Scheme != u.Scheme || !strings.EqualFold(req.URL.Host, u.Host) || req.URL.User != nil {
				return http.ErrUseLastResponse
			}
			redirected = true
			req.Header.Del("If-None-Match")
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return result, errors.New("invalid subscription URL")
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	if validSubscriptionETag(etag) {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		return result, errors.New("subscription request failed or timed out")
	}
	defer resp.Body.Close()
	// A provider can return an importable placeholder even on HTTP 200.
	switch {
	case resp.Header.Get("X-Hwid-Max-Devices-Reached") == "true" || resp.Header.Get("X-Hwid-Limit") == "true":
		return result, errors.New("provider reports that the subscription has reached its device limit")
	case resp.Header.Get("X-Hwid-Not-Supported") == "true":
		return result, errors.New("provider expects a device ID; configure hwid for this import")
	case resp.StatusCode == http.StatusNotModified && !redirected && req.Header.Get("If-None-Match") != "":
		return subscriptionResponse{notModified: true}, nil
	case resp.StatusCode != http.StatusOK:
		return result, fmt.Errorf("provider returned HTTP %d", resp.StatusCode)
	}
	if tag := resp.Header.Get("ETag"); !redirected && validSubscriptionETag(tag) {
		result.etag = tag
	}
	result.title = subscriptionTitle(resp.Header.Get("Profile-Title"))
	result.body, err = boundedRead(resp.Body)
	return result, err
}

func validSubscriptionETag(etag string) bool {
	tag := strings.TrimPrefix(etag, "W/")
	if len(tag) < 2 || len(tag) > 1024 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for _, c := range tag[1 : len(tag)-1] {
		if c < 0x21 || c == '"' || c > 0x7e {
			return false
		}
	}
	return true
}

func SubscriptionURL(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil ||
		(u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname()))) {
		return nil, errors.New("use an HTTPS subscription URL or a local test endpoint")
	}
	return u, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

// ParseProfiles returns unique profiles in input order and a count of skipped entries.
func ParseProfiles(body []byte, group string) ([]Profile, int, error) {
	data := bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(body), []byte("\xef\xbb\xbf")))
	if len(data) == 0 || data[0] == '<' {
		return nil, 0, errors.New("expected a subscription payload with share links or Xray JSON")
	}
	var profiles []Profile
	seen := map[string]bool{}
	add := func(p Profile) {
		identity, err := p.identityJSON()
		if err != nil {
			return
		}
		p.ID = shortHash(group + "\x00" + p.Name + "\x00" + string(identity))
		if !seen[p.ID] {
			profiles = append(profiles, p)
			seen[p.ID] = true
		}
	}
	skipped := 0
	switch data[0] {
	case '{':
		skipped = importXrayDocument(data, group, add)
	case '[':
		var documents []json.RawMessage
		if json.Unmarshal(data, &documents) != nil {
			return nil, 0, errors.New("invalid Xray JSON")
		}
		for _, document := range documents {
			skipped += importXrayDocument(document, group, add)
		}
	default:
		skipped = importShareLinks(data, group, add)
	}
	if len(profiles) == 0 {
		return nil, skipped, errors.New("no usable standalone Xray profiles found")
	}
	return profiles, skipped, nil
}

func importShareLinks(data []byte, group string, add func(Profile)) int {
	skipped := 0
	if !bytes.Contains(data, []byte("://")) {
		encoded := strings.Join(strings.Fields(string(data)), "")
		for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if plain, err := encoding.DecodeString(encoded); err == nil {
				data = plain
				break
			}
		}
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		converted, err := share.ConvertShareLinksToXrayJson(line, "")
		var config struct {
			Outbounds []json.RawMessage `json:"outbounds"`
		}
		if err != nil || json.Unmarshal(converted, &config) != nil || len(config.Outbounds) != 1 {
			skipped++
			continue
		}
		if p, ok := MakeProfile(config.Outbounds[0], group); ok {
			add(p)
		} else {
			skipped++
		}
	}
	return skipped
}

// MakeProfile validates a single Xray outbound and strips provider-owned metadata.
func MakeProfile(entry json.RawMessage, group string) (Profile, bool) {
	var raw struct {
		Protocol       string          `json:"protocol"`
		Tag            string          `json:"tag"`
		Settings       json.RawMessage `json:"settings"`
		StreamSettings json.RawMessage `json:"streamSettings"`
		ProxySettings  json.RawMessage `json:"proxySettings"`
	}
	if json.Unmarshal(entry, &raw) != nil || len(raw.ProxySettings) != 0 {
		return Profile{}, false
	}
	switch raw.Protocol {
	case "vless", "vmess", "trojan", "shadowsocks", "hysteria", "socks", "http":
	default:
		return Profile{}, false
	}
	type server struct {
		Address string `json:"address"`
		Port    uint16 `json:"port"`
	}
	var fields struct {
		server
		Vnext   []server `json:"vnext"`
		Servers []server `json:"servers"`
	}
	var stream struct {
		Network  string `json:"network"`
		Method   string `json:"method"`
		Security string `json:"security"`
	}
	if json.Unmarshal(raw.Settings, &fields) != nil || !standaloneSettings(raw.Settings) {
		return Profile{}, false
	}
	if len(raw.StreamSettings) != 0 && (json.Unmarshal(raw.StreamSettings, &stream) != nil || !safeStreamSettings(raw.StreamSettings)) {
		return Profile{}, false
	}
	if fields.Address == "" && len(fields.Vnext) > 0 {
		fields.server = fields.Vnext[0]
	}
	if fields.Address == "" && len(fields.Servers) > 0 {
		fields.server = fields.Servers[0]
	}
	endpoint := ""
	if fields.Address != "" && fields.Port > 0 {
		endpoint = net.JoinHostPort(CleanLabel(fields.Address), strconv.Itoa(int(fields.Port)))
	}
	name := cmp.Or(CleanLabel(raw.Tag), endpoint)
	if name == "" {
		name = strings.ToUpper(raw.Protocol)
	}
	outbound, err := json.Marshal(struct {
		Protocol       string          `json:"protocol"`
		Settings       json.RawMessage `json:"settings"`
		StreamSettings json.RawMessage `json:"streamSettings,omitempty"`
	}{raw.Protocol, raw.Settings, raw.StreamSettings})
	if err != nil {
		return Profile{}, false
	}
	transport := CleanLabel(stream.Network)
	if transport == "" {
		transport = CleanLabel(stream.Method)
	}
	if transport == "" || transport == "raw" {
		transport = "tcp"
	}
	security := cmp.Or(CleanLabel(stream.Security), "none")
	return Profile{
		Name: name, Group: group, Protocol: raw.Protocol, Transport: transport,
		Security: security, Endpoint: endpoint, Outbound: outbound,
	}, true
}

func standaloneSettings(data json.RawMessage) bool {
	var value map[string]any
	return json.Unmarshal(data, &value) == nil && value != nil && safeSettings(value)
}

func safeSettings(value any) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch strings.ToLower(key) {
			case "masterkeylog", "keylog", "keyfile", "certificatefile", "ocspfile",
				"pinnedpeercertificatechainsha256", "dialerproxy", "proxysettings",
				"sockopt", "reverse", "finalmask", "tun", "unix", "script", "lua":
				return false
			}
			if !safeSettings(child) {
				return false
			}
		}
	case []any:
		for _, child := range typed {
			if !safeSettings(child) {
				return false
			}
		}
	}
	return true
}

func CleanLabel(value string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, value))
}

func shortHash(s string) string {
	digest := sha256.Sum256([]byte(s))
	return hex.EncodeToString(digest[:8])
}
