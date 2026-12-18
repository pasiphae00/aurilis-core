package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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
	// The file's modes join the built-in ones; one of the same name replaces it whole.
	if err != nil || c.Modes["smart"].Lapse.D() != 24*time.Hour || c.Modes["smart"].Effort != "" || c.Modes["fast"].Speed != "fast" || len(c.Modes) != 3 || c.Guard.Policy.Enabled || !c.Guard.Facts.Enabled {
		t.Fatalf("file: %+v %v", c, err)
	}
	if c, err := load(t, "[modes.fast]\ndisabled = true"); err != nil || len(c.Modes) != 2 || c.Modes["smart"].Model != "claude-fable-5-2" {
		t.Fatalf("a built-in mode taken away: %+v %v", c.Modes, err)
	}
	for body, want := range map[string]string{
		"[assistant]\nnmae = \"x\"":                             "unknown setting: assistant.nmae",
		"[assistant]\ntimezone = \"Mars/Olympus\"":              "timezone",
		"[assistant]\ndefault_mode = \"turbo\"":                 "default_mode",
		"[modes.standard]\ndisabled = true":                     "default_mode",
		"[modes.standard]\nmodel = \"m\"\nlapse = \"1h\"":       "can't have a lapse",
		"[modes.standard]\nmodel = \"m\"\neffort = \"extreme\"": "effort",
	} {
		if _, err := load(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", body, err, want)
		}
	}
}

func TestExtensions(t *testing.T) {
	c, err := load(t, `
[extensions.mail]
command = ["/usr/local/bin/mail-extension", "--quiet"]
pass_env = ["MAIL_TOKEN"]
timeout = "20s"
[extensions.mail.tools.search]
acts = false
approval = "never"
[extensions.mail.tools.send]
owner_only = true
`)
	if err != nil {
		t.Fatal(err)
	}
	m := c.Extensions["mail"]
	if search := m.Tools["search"]; search.DoesAct() || !search.IsPrivate() || search.Approval != "never" {
		t.Errorf("search = %+v", search)
	}
	// What the owner didn't say stays strict.
	if send := m.Tools["send"]; !send.DoesAct() || !send.IsPrivate() || send.Approval != "" || !send.OwnerOnly {
		t.Errorf("send = %+v", send)
	}
	for body, want := range map[string]string{
		"[extensions.Mail]\ncommand = [\"/x\"]":                                                     "lower-case word",
		"[extensions.mail]\ncommand = [\"mail-extension\"]":                                         "absolute path",
		"[extensions.mail]\ncommand = [\"/x\"]\npass_env = [\"ANTHROPIC_API_KEY\"]":                 "stay with the daemon",
		"[extensions.mail]\ncommand = [\"/x\"]\n[extensions.mail.tools.send]\napproval = \"never\"": "a tool that acts always asks",
		"[extensions.mail]\ncommand = [\"/x\"]\n[extensions.mail.tools.send]\napproval = \"maybe\"": "approval must be",
	} {
		if _, err := load(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", body, err, want)
		}
	}
}

// The example file is the documentation of the configuration, so it is held to the code:
// what it shows as a default is the default, and it mentions every setting there is.
func TestExampleShowsEverySettingAndTheRealDefaults(t *testing.T) {
	example := filepath.Join("..", "..", "config.example.toml")
	text, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	none, err := Load(func(k string) string { return map[string]string{"AURILIS_HOME": home}[k] })
	if err != nil {
		t.Fatal(err)
	}
	shown, err := Load(func(k string) string { return map[string]string{"AURILIS_HOME": home, "AURILIS_CONFIG": example}[k] })
	if err != nil {
		t.Fatalf("the example doesn't load: %v", err)
	}
	if !reflect.DeepEqual(none, shown) {
		t.Errorf("the example's uncommented lines aren't the defaults:\n file: %+v\n none: %+v", shown, none)
	}

	var keys func(reflect.Type, map[string]bool)
	keys = func(rt reflect.Type, out map[string]bool) {
		for rt.Kind() == reflect.Pointer || rt.Kind() == reflect.Map || rt.Kind() == reflect.Slice {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct {
			return
		}
		for i := range rt.NumField() {
			f := rt.Field(i)
			if tag := f.Tag.Get("toml"); tag != "" && tag != "-" {
				out[tag] = true
				keys(f.Type, out)
			}
		}
	}
	all := map[string]bool{}
	keys(reflect.TypeOf(Config{}), all)
	for key := range all {
		setting := regexp.MustCompile(`(?m)^#? ?(` + regexp.QuoteMeta(key) + ` = |\[(\w+\.)*` + regexp.QuoteMeta(key) + `[.\]])`)
		if !setting.Match(text) {
			t.Errorf("config.example.toml says nothing about %q", key)
		}
	}
}
