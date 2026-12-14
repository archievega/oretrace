package endpoint

import (
	"errors"
	"strings"
)

func SingleServer(settings map[string]any) (map[string]any, error) {
	server := settings
	_, found := settings["address"]
	for _, key := range []string{"vnext", "servers"} {
		entry, exists := settings[key]
		if !exists {
			continue
		}
		list, ok := entry.([]any)
		if !ok || len(list) != 1 || found {
			return nil, errors.New("tunnel requires one outbound server")
		}
		server, ok = list[0].(map[string]any)
		if !ok {
			return nil, errors.New("invalid tunnel outbound server")
		}
		found = true
	}
	return server, nil
}

// Preserve the HTTP authority and TLS server name that depend on the profile address.
// An explicit configured value keeps precedence over the original address.
func PreserveOriginalName(stream map[string]any, name string) error {
	network, _ := stream["method"].(string)
	if network == "" {
		network, _ = stream["network"].(string)
	}
	security, _ := stream["security"].(string)
	authority := name
	switch strings.ToLower(security) {
	case "", "none":
	case "tls", "reality":
		securitySettings := settingsObject(stream, strings.ToLower(security)+"Settings")
		if configured, _ := securitySettings["serverName"].(string); configured != "" {
			authority = configured
		} else {
			securitySettings["serverName"] = name
		}
	default:
		return errors.New("unsupported tunnel transport security")
	}
	switch strings.ToLower(network) {
	case "", "raw", "tcp", "hysteria":
	case "ws", "websocket":
		settings := settingsObject(stream, "wsSettings")
		headers, _ := settings["headers"].(map[string]any)
		for key := range headers {
			if strings.EqualFold(key, "host") {
				return nil
			}
		}
		setDefaultString(settings, "host", authority)
	case "httpupgrade":
		setDefaultString(settingsObject(stream, "httpupgradeSettings"), "host", authority)
	case "xhttp", "splithttp":
		key := "xhttpSettings"
		if _, present := stream[key]; !present {
			if _, alias := stream["splithttpSettings"]; alias {
				key = "splithttpSettings"
			}
		}
		setDefaultString(settingsObject(stream, key), "host", authority)
	case "grpc":
		setDefaultString(settingsObject(stream, "grpcSettings"), "authority", authority)
	default:
		return errors.New("unsupported tunnel transport")
	}
	return nil
}

func settingsObject(parent map[string]any, key string) map[string]any {
	object, _ := parent[key].(map[string]any)
	if object == nil {
		object = make(map[string]any)
		parent[key] = object
	}
	return object
}

func setDefaultString(settings map[string]any, key, value string) {
	if existing, _ := settings[key].(string); existing == "" {
		settings[key] = value
	}
}
