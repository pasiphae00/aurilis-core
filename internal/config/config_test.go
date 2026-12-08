package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, body string) (Config, error) {
	t.Helper()
	dir := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Load(func(k string) string {
		if k == "AURILIS_HOME" {
			return dir
		}
		return ""
	})
}

func TestLoad(t *testing.T) {
	if c, err := load(t, ""); err != nil || c.Assistant.Name != "Aurilis" || !strings.HasSuffix(c.Control.Socket, "control.sock") {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c, err := load(t, `
[assistant]
name = "Juno"
timezone = "America/New_York"
[modes.standard]
model = "claude-sonnet-5-5"
advisor = "claude-opus-5-5"
[modes.smart]
model = "claude-opus-5-5"
lapse = "24h"
[guard.policy]
enabled = false
`)
	if err != nil || c.Modes["smart"].Lapse.D() != 24*time.Hour || len(c.Modes) != 2 || c.Guard.Policy.Enabled || !c.Guard.Facts.Enabled {
		t.Fatalf("file: %+v %v", c, err)
	}
	for body, want := range map[string]string{
		"[assistant]\nnmae = \"x\"":                             "unknown setting: assistant.nmae",
		"[assistant]\ntimezone = \"Mars/Olympus\"":              "timezone",
		"[assistant]\ndefault_mode = \"turbo\"":                 "default_mode",
		"[modes.standard]\nmodel = \"m\"\nlapse = \"1h\"":       "can't have a lapse",
		"[modes.standard]\nmodel = \"m\"\neffort = \"extreme\"": "effort",
	} {
		if _, err := load(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", body, err, want)
		}
	}
}
