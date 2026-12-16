package dotenv

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadString(t *testing.T, body string, have map[string]string) (Loaded, map[string]string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	set := map[string]string{}
	got, err := load(path,
		func(k string) (string, bool) { v, ok := have[k]; return v, ok },
		func(k, v string) error { set[k] = v; return nil })
	return got, set, err
}

func TestLoad(t *testing.T) {
	body := "# a comment\n\nA=one\nexport B = two \nC=\"three # kept\"\nD='four'\nE=five # dropped\nEMPTY=\nHAVE=file\n"
	got, set, err := loadString(t, body, map[string]string{"HAVE": "environment"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "one", "B": "two", "C": "three # kept", "D": "four", "E": "five"}
	if !reflect.DeepEqual(set, want) {
		t.Errorf("set %v, want %v", set, want)
	}
	if names := []string{"A", "B", "C", "D", "E"}; !reflect.DeepEqual(got.Names, names) {
		t.Errorf("names %v, want %v", got.Names, names)
	}
	if got.Open {
		t.Error("a 0600 file reported as open to others")
	}
}

func TestLoadMissingFileIsNothing(t *testing.T) {
	got, err := Load(filepath.Join(t.TempDir(), ".env"))
	if err != nil || len(got.Names) != 0 {
		t.Errorf("got %v, %v", got, err)
	}
}

// A bad line is reported by number, never by content: it may be a key pasted on its own.
func TestLoadErrorKeepsTheLineToItself(t *testing.T) {
	_, _, err := loadString(t, "A=one\nsk-pasted-by-mistake\n", nil)
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("err = %v, want one naming line 2", err)
	}
	if strings.Contains(err.Error(), "sk-pasted") {
		t.Errorf("the error repeats the line: %v", err)
	}
}

func TestLoadSaysWhenOthersCanRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("A=one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := load(path, func(string) (string, bool) { return "", false }, func(string, string) error { return nil })
	if err != nil || !got.Open {
		t.Errorf("got %+v, %v; want Open", got, err)
	}
}
