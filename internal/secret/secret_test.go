package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("mail_password", "hunter2-hunter2\n"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("pin", "1234"); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"Mail": "x", "../x": "x", "": "x", "empty": "\n"} {
		if err := s.Set(name, value); err == nil {
			t.Errorf("Set(%q, %q) should be refused", name, value)
		}
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Errorf("directory mode = %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(filepath.Join(dir, "mail_password")); st.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v", st.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "mail_password")); string(b) != "hunter2-hunter2" {
		t.Errorf("stored %q", b)
	}

	// A value is replaced wherever it turns up; one too short to tell from ordinary text isn't.
	if got := s.Scrub("login failed for hunter2-hunter2 at 1234"); got != "login failed for [credential mail_password removed] at 1234" {
		t.Errorf("Scrub = %q", got)
	}

	// It is all still there after a restart, and a list never holds a value.
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	list := s.List()
	if len(list) != 2 || list[0].Name != "mail_password" || list[0].Changed.IsZero() || !s.Has("pin") {
		t.Errorf("List = %+v", list)
	}

	// Sharing gives a program what it was granted and takes back what it no longer is.
	share := filepath.Join(t.TempDir(), "granted")
	if err := s.Share(share, []string{"mail_password", "pin", "not_saved"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Share(share, []string{"mail_password"}); err != nil {
		t.Fatal(err)
	}
	if names := ls(t, share); names != "mail_password" {
		t.Errorf("shared: %s", names)
	}
	if err := s.Delete("mail_password"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("mail_password"); err == nil {
		t.Error("deleting what isn't there should say so")
	}
	if err := s.Share(share, []string{"mail_password"}); err != nil || ls(t, share) != "" {
		t.Errorf("after deleting: %q %v", ls(t, share), err)
	}
}

func ls(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

func TestScrubRemovesTheLongerCredentialWhole(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("short", "hunter2hunter2"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("long", "hunter2hunter2-and-the-rest"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ { // map order varies
		if got := s.Scrub("it is hunter2hunter2-and-the-rest."); strings.Contains(got, "the-rest") {
			t.Fatalf("part of a credential was left: %q", got)
		}
	}
}
