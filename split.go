package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"oretrace/geo"
	"oretrace/internal/library"
	"oretrace/internal/privatefile"
)

// Independent of subscriptions. Provider routing rules never become local
// exceptions, and the empty policy has no direct outbound at all.
type splitRule struct{ Kind, Value, Action string }
type splitRules []splitRule

const splitFile = ".split-rules"

var domainLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
var geoCode = regexp.MustCompile("^[a-z0-9._!-]+$")

func normalizeSplit(kind, value string) (splitRule, error) {
	fail := func(msg string) (splitRule, error) { return splitRule{}, errors.New(msg) }
	if !utf8.ValidString(value) || len(value) > 4096 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return fail("invalid characters or length")
	}
	switch kind {
	case "geoip", "geosite":
		value = strings.ToLower(value)
		if !geoCode.MatchString(value) {
			return fail("unknown " + kind + " category")
		}
	case "domain":
		value = strings.ToLower(strings.TrimSuffix(value, "."))
		_, ipErr := netip.ParseAddr(value)
		if len(value) > 253 || !strings.Contains(value, ".") || ipErr == nil {
			return fail("expected a domain such as example.org")
		}
		for _, label := range strings.Split(value, ".") {
			if !domainLabel.MatchString(label) {
				return fail("invalid domain · use ASCII or punycode, without a scheme or wildcards")
			}
		}
	case "ip":
		if ip, err := netip.ParseAddr(value); err == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			value = netip.PrefixFrom(ip, ip.BitLen()).String()
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Bits() == 0 || prefix != prefix.Masked() || prefix.Addr().Is4In6() {
			return fail("expected an IP or canonical CIDR, excluding default routes")
		}
		value = prefix.String()
	case "app":
		if !filepath.IsAbs(value) || strings.ContainsAny(value, "\x00\r\n\t") || filepath.Clean(value) != value || value == "/" {
			return fail("expected an absolute .app or executable path")
		}
	default:
		return fail("expected domain, ip, app, geosite or geoip")
	}
	return splitRule{kind, value, "direct"}, nil
}

type splitPolicy struct {
	Preset string
	Ads    bool
	Rules  splitRules
}

func (p splitPolicy) effective() splitRules {
	var rules splitRules
	if p.Ads {
		rules = append(rules, splitRule{"geosite", "category-ads-all", "block"})
	}
	switch p.Preset {
	case "russia":
		rules = append(rules, splitRule{"geosite", "category-ru", "direct"}, splitRule{"geoip", "ru", "direct"})
	case "smart":
		for _, name := range []string{"youtube", "discord", "instagram", "openai"} {
			rules = append(rules, splitRule{"geosite", name, "vpn"})
		}
		for _, name := range []string{"category-bank-ru", "category-gov-ru", "category-ecommerce-ru"} {
			rules = append(rules, splitRule{"geosite", name, "direct"})
		}
	case "custom":
		rules = append(rules, p.Rules...)
	}
	return rules
}

func normalizeRule(r splitRule) (splitRule, error) {
	if r.Action != "direct" && r.Action != "vpn" && r.Action != "block" {
		return splitRule{}, errors.New("choose Direct, VPN or Block")
	}
	normalized, err := normalizeSplit(r.Kind, r.Value)
	normalized.Action = r.Action
	return normalized, err
}

func (p splitPolicy) validated() (splitPolicy, error) {
	switch p.Preset {
	case "full", "russia", "smart", "custom":
	default:
		return splitPolicy{}, errors.New("unknown split preset")
	}
	if len(p.Rules) > 512 {
		return splitPolicy{}, errors.New("limit of 512 custom rules reached")
	}
	seen := map[[2]string]bool{}
	rules := make(splitRules, 0, len(p.Rules))
	for i, r := range p.Rules {
		v, err := normalizeRule(r)
		if err != nil {
			return splitPolicy{}, fmt.Errorf("rule %d: %w", i+1, err)
		}
		k := [2]string{v.Kind, v.Value}
		if seen[k] {
			return splitPolicy{}, fmt.Errorf("rule %d duplicates an earlier rule", i+1)
		}
		seen[k] = true
		rules = append(rules, v)
	}
	p.Rules = rules
	if data, _ := json.Marshal(p); len(data) > 256<<10 {
		return splitPolicy{}, errors.New("split policy exceeds 256 KiB")
	}
	return p, nil
}

func loadPolicy(directory string) (splitPolicy, error) {
	initial := splitPolicy{Preset: "full", Rules: splitRules{}}
	dir, err := library.Directory(directory, false)
	if errors.Is(err, os.ErrNotExist) {
		return initial, nil
	}
	if err != nil {
		return splitPolicy{}, err
	}
	data, err := privatefile.Read(filepath.Join(dir, splitFile))
	if errors.Is(err, os.ErrNotExist) {
		return initial, nil
	}
	if err != nil {
		return splitPolicy{}, errors.New("cannot read private split settings")
	}
	var obj struct {
		splitPolicy
		Direct *[]struct{ Kind, Value string }
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&obj) != nil || d.Decode(new(any)) != io.EOF {
		return splitPolicy{}, errors.New("invalid split settings")
	}
	if obj.Direct != nil {
		if obj.Preset != "" || obj.Rules != nil || obj.Ads {
			return splitPolicy{}, errors.New("mixed split formats")
		}
		obj.Preset = "custom"
		for _, v := range *obj.Direct {
			obj.Rules = append(obj.Rules, splitRule{v.Kind, v.Value, "direct"})
		}
	}
	return obj.splitPolicy.validated()
}

func loadSplit(directory string) (splitRules, error) {
	p, err := loadPolicy(directory)
	if err != nil {
		return nil, err
	}
	return p.activeRules()
}

// Keep a removed category editable after an index update. Refuse to start
// or activate a policy whose actions we can no longer enforce.
func (p splitPolicy) activeRules() (splitRules, error) {
	rules := p.effective()
	for _, r := range rules {
		if (r.Kind == "geoip" || r.Kind == "geosite") && geo.Counts()[r.Kind+":"+r.Value] == 0 {
			return nil, fmt.Errorf("unknown %s category %q", r.Kind, r.Value)
		}
	}
	return rules, nil
}

func (p splitPolicy) revision() string {
	data, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func changePolicy(ctx context.Context, directory string, edit func(*splitPolicy) error) (splitPolicy, error) {
	dir, err := library.Directory(directory, true)
	if err != nil {
		return splitPolicy{}, err
	}
	var updated splitPolicy
	err = privatefile.WithLock(ctx, dir, func() error {
		p, e := loadPolicy(directory)
		if e != nil {
			return e
		}
		if e = edit(&p); e != nil {
			return e
		}
		updated, e = p.validated()
		if e != nil {
			return e
		}
		if _, e = updated.activeRules(); e != nil {
			return e
		}
		if e = privatefile.WriteJSON(dir, splitFile, updated); e != nil {
			return errors.New("could not save split settings")
		}
		return nil
	})
	return updated, err
}

func splitCommand(ctx context.Context, directory string, args []string, w io.Writer) error {
	if len(args) == 1 && args[0] == "reset" {
		dir, err := library.Directory(directory, true)
		if err != nil {
			return err
		}
		return privatefile.WithLock(ctx, dir, func() error {
			backup, err := os.MkdirTemp(dir, ".split-backup-")
			if err != nil {
				return err
			}
			if err = os.Rename(filepath.Join(dir, splitFile), filepath.Join(backup, splitFile)); err != nil {
				os.Remove(backup)
				return err
			}
			fmt.Fprintln(w, "Full VPN on next connection · previous settings saved in", backup)
			return nil
		})
	}
	if len(args) == 0 || len(args) == 1 && args[0] == "list" {
		p, err := loadPolicy(directory)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "Next TUN · %s · block ads %t · fallback VPN\n", p.Preset, p.Ads)
		for _, r := range p.effective() {
			fmt.Fprintf(w, "%s\t%s\t%s\n", r.Action, r.Kind, r.Value)
		}
		if p.Preset != "custom" && len(p.Rules) > 0 {
			fmt.Fprintf(w, "%d custom rules saved (inactive)\n", len(p.Rules))
		}
		return nil
	}
	_, err := changePolicy(ctx, directory, func(p *splitPolicy) error {
		switch {
		case len(args) == 2 && args[0] == "preset":
			p.Preset = args[1]
		case len(args) == 2 && args[0] == "ads" && (args[1] == "on" || args[1] == "off"):
			p.Ads = args[1] == "on"
		case len(args) == 3 && args[0] == "remove", (len(args) == 3 || len(args) == 4) && args[0] == "add":
			action := "direct"
			if len(args) == 4 {
				action = args[3]
			}
			rule, err := normalizeRule(splitRule{args[1], args[2], action})
			if err != nil {
				return err
			}
			index := slices.IndexFunc(p.Rules, func(s splitRule) bool { return s.Kind == rule.Kind && s.Value == rule.Value })
			if args[0] == "remove" {
				if index < 0 {
					return errors.New("no matching custom rule")
				}
				p.Rules = slices.Delete(p.Rules, index, index+1)
			} else {
				if p.Preset != "custom" && (p.Preset != "full" || len(p.Rules) > 0) {
					return errors.New("select 'oretrace split preset custom' first to enable your saved rules")
				}
				if index < 0 {
					p.Rules = append(p.Rules, rule)
				} else {
					p.Rules[index] = rule
				}
				p.Preset = "custom"
			}
		default:
			return errors.New("usage: oretrace split list | preset full|russia|smart|custom | ads on|off | add KIND VALUE [direct|vpn|block] | remove KIND VALUE")
		}
		return nil
	})
	if err == nil {
		fmt.Fprintln(w, "Saved · applies at the next TUN start")
	}
	return err
}

func (rules splitRules) assets() (sites, ips bool) {
	for _, r := range rules {
		sites = sites || r.Kind == "geosite"
		ips = ips || r.Kind == "geoip"
	}
	return
}

func (r splitRule) match() (string, string) {
	switch r.Kind {
	case "geosite", "domain":
		return "domain", r.Kind + ":" + r.Value
	case "geoip":
		return "ip", "geoip:" + r.Value
	case "app":
		path := r.Value
		if strings.HasSuffix(path, ".app") {
			path += "/"
		}
		return "process", path
	default:
		return "ip", r.Value
	}
}

func (rules splitRules) apply(config *sessionConfig, tun map[string]any, target string, initial bool) error {
	if len(rules) == 0 {
		return nil
	}
	// Match HTTP Host/TLS SNI/QUIC for routing only. Keep the original IP
	// destination. Unknown domains and ambiguous processes stay on the VPN.
	tun["sniffing"] = map[string]any{"enabled": true, "destOverride": []string{"http", "tls", "quic"}, "routeOnly": true}
	list := config.Routing.Rules
	fallback := list[len(list)-1]
	list = list[:len(list)-1]
	// Protect verification and DNS even under broad app or network exceptions.
	protect := func(key string, value any) {
		rule := maps.Clone(fallback)
		rule[key] = value
		list = append(list, rule)
	}
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" {
		return errors.New("invalid verification URL")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
		protect("ip", []string{ip.String()})
	} else {
		protect("domain", []string{"full:" + strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))})
	}
	protect("port", "53,853")
	needsDirect := false
	// Preserve first-match order. Merge only adjacent alternatives of the same type.
	for i := 0; i < len(rules); {
		r := rules[i]
		key, value := r.match()
		values := []string{value}
		i++
		for i < len(rules) && rules[i].Action == r.Action {
			k, v := rules[i].match()
			if k != key {
				break
			}
			values = append(values, v)
			i++
		}
		rule := maps.Clone(fallback)
		rule["inboundTag"] = []string{"oretrace-tun"}
		rule[key] = values
		switch r.Action {
		case "direct", "block":
			delete(rule, "balancerTag")
			if r.Action == "direct" {
				needsDirect = true
				rule["outboundTag"] = "local-direct"
			} else {
				rule["outboundTag"] = "deny-unmatched"
			}
		case "vpn": // Keep the active outbound or balancer from the catch-all.
		default:
			return errors.New("invalid split action")
		}
		list = append(list, rule)
	}
	config.Routing.Rules = append(list, fallback)
	if initial && needsDirect {
		config.Outbounds = append(config.Outbounds, map[string]string{"protocol": "freedom", "tag": "local-direct"})
	}
	return nil
}
