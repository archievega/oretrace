package library

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// Only the outbound pool crosses the trust boundary. Listener, routing rules,
// DNS, log files and observatory destinations belong to the local client.
type RoutePool struct {
	Skipped  int               `json:"skipped,omitempty"`
	Members  []json.RawMessage `json:"members"`
	Fallback int               `json:"fallback"`
}

func (p Profile) CheckOutbound() json.RawMessage {
	if p.Pool == nil {
		return p.Outbound
	}
	return p.Pool.Members[p.Pool.Fallback]
}

func (p Profile) identityJSON() ([]byte, error) {
	if p.Pool == nil {
		return p.Outbound, nil
	}
	return json.Marshal(p.Pool)
}

func restoreProfile(stored Profile) (Profile, bool) {
	p, ok := MakeProfile(stored.Outbound, CleanLabel(stored.Group))
	pool := stored.Pool
	if !ok || pool == nil {
		return p, ok
	}
	if pool.Fallback < 0 || pool.Fallback >= len(pool.Members) {
		return Profile{}, false
	}
	for i, raw := range pool.Members {
		// The store normally repeats the first member as the main outbound.
		// Reuse its validated form only for byte-identical input.
		if i == 0 && bytes.Equal(raw, stored.Outbound) {
			pool.Members[i] = p.Outbound
			continue
		}
		member, ok := MakeProfile(raw, p.Group)
		if !ok {
			return Profile{}, false
		}
		if i == 0 {
			p = member
		}
		pool.Members[i] = member.Outbound
	}
	p.Pool = pool
	return p, true
}

type xrayDocument struct {
	Remarks   string
	Protocol  string
	Outbounds []json.RawMessage
	Routing   struct {
		Rules     []struct{ Network, OutboundTag, BalancerTag string }
		Balancers []struct {
			Tag, FallbackTag string
			Selector         []string
			Strategy         struct{ Type string }
		}
	}
}

func importXrayDocument(raw json.RawMessage, group string, add func(Profile)) int {
	var doc xrayDocument
	if json.Unmarshal(raw, &doc) != nil {
		return 1
	}
	if doc.Protocol != "" {
		if p, ok := MakeProfile(raw, group); ok {
			add(p)
			return 0
		}
		return 1
	}
	var target, balancer string
	if rules := doc.Routing.Rules; len(rules) > 0 {
		last := rules[len(rules)-1]
		if last.Network == "tcp,udp" || last.Network == "udp,tcp" {
			target, balancer = last.OutboundTag, last.BalancerTag
		}
	}
	var selectors []string
	var fallback string
	if balancer == "" && len(doc.Routing.Balancers) > 0 && target == "" {
		// Ambiguous routing must never expand a provider pool into individual rows.
		return 1
	}
	if balancer != "" {
		for _, b := range doc.Routing.Balancers {
			if b.Tag == balancer && strings.EqualFold(b.Strategy.Type, "leastLoad") {
				selectors, fallback = b.Selector, b.FallbackTag
				break
			}
		}
		if len(selectors) == 0 || len(selectors) > 1024 {
			return 1
		}
	}
	var candidates []Profile
	skipped, fallbackIndex := 0, 0
	for _, outbound := range doc.Outbounds {
		var meta struct{ Tag, Protocol string }
		if json.Unmarshal(outbound, &meta) != nil {
			skipped++
			continue
		}
		if target != "" && meta.Tag != target {
			continue
		}
		if balancer != "" && !slices.ContainsFunc(selectors, func(s string) bool { return s != "" && strings.HasPrefix(meta.Tag, s) }) {
			continue
		}
		switch meta.Protocol {
		case "freedom", "blackhole", "dns":
			continue
		}
		p, ok := MakeProfile(outbound, group)
		if !ok {
			skipped++
			continue
		}
		if fallback != "" && meta.Tag == fallback {
			fallbackIndex = len(candidates)
		}
		candidates = append(candidates, p)
	}
	if len(candidates) == 0 || target != "" && len(candidates) != 1 {
		return max(1, skipped)
	}
	if balancer == "" && len(candidates) > 1 {
		for _, p := range candidates {
			add(p)
		}
		return skipped
	}
	p := candidates[0]
	if name := CleanLabel(doc.Remarks); name != "" {
		p.Name = name
	}
	if balancer != "" {
		members := make([]json.RawMessage, len(candidates))
		for i := range candidates {
			members[i] = candidates[i].Outbound
		}
		p.Pool = &RoutePool{Fallback: fallbackIndex, Skipped: skipped, Members: members}
	}
	add(p)
	return skipped
}

// Limit optional stream settings to known scalar parameters. In particular,
// never accept custom socket options or references to a provider's dialer.
func safeStreamSettings(raw json.RawMessage) bool {
	var stream map[string]any
	if json.Unmarshal(raw, &stream) != nil || stream == nil {
		return false
	}
	if opts, ok := stream["sockopt"]; ok {
		if !scalarOptions(opts, "domainStrategy", "tcpNoDelay", "tcpFastOpen", "tcpKeepAliveIdle", "tcpKeepAliveInterval", "tcpUserTimeout") {
			return false
		}
		delete(stream, "sockopt")
	}
	if mask, ok := stream["finalmask"]; ok {
		fields, ok := mask.(map[string]any)
		if !ok || len(fields) != 1 {
			return false
		}
		if params, ok := fields["quicParams"]; ok {
			if !scalarOptions(params, "congestion", "debug") {
				return false
			}
		} else {
			tcp, ok := fields["tcp"].([]any)
			if !ok || len(tcp) == 0 || len(tcp) > 8 {
				return false
			}
			for _, entry := range tcp {
				item, ok := entry.(map[string]any)
				if !ok || len(item) != 2 || item["type"] != "fragment" {
					return false
				}
				params, ok := item["settings"].(map[string]any)
				if !ok {
					return false
				}
				for _, key := range []string{"delays", "lengths"} {
					if values, ok := params[key].([]any); ok {
						for _, v := range values {
							if _, ok := v.(string); !ok {
								return false
							}
						}
						delete(params, key)
					}
				}
				if !scalarOptions(params, "delays", "lengths", "packets", "maxSplit") {
					return false
				}
			}
		}
		delete(stream, "finalmask")
	}
	return safeSettings(stream)
}

func scalarOptions(value any, keys ...string) bool {
	opts, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for k, v := range opts {
		if !slices.Contains(keys, k) {
			return false
		}
		switch v.(type) {
		case string, bool, float64:
		default:
			return false
		}
	}
	return true
}
