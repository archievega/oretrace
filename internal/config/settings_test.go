package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAndValidate(t *testing.T) {
	dir := t.TempDir()
	defaults, err := Load(dir, "test-agent")
	if err != nil || defaults.Validate() != nil || defaults.SOCKSPort != 11080 || defaults.UserAgent != "test-agent" || defaults.ProbeURL != DefaultProbeURL {
		t.Fatal("bad defaults", err)
	}
	save := func(body string) (Settings, error) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(dir, "test-agent")
	}
	for _, raw := range []string{"{\"tun\":true}", "{\"profileDir\":\"junk\"}", "{\"tunSwitch\":null}", "{} {}"} {
		if _, err := save(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{"{\"socksPort\":65536}", "{\"probeURL\":\"https://user@example.com\"}", "{\"accent\":\"pink\"}"} {
		prefs, err := save(raw)
		if err != nil || prefs.Validate() == nil {
			t.Errorf("wrong validation stage for %s", raw)
		}
	}
	prefs, err := save("{\"probeURL\":\"\",\"socksPort\":5432}")
	defaults.ProbeURL = ""
	defaults.SOCKSPort = 5432
	if err != nil || prefs != defaults {
		t.Fatalf("override changed other settings: %+v", prefs)
	}
}
