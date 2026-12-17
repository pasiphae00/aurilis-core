// Package secret keeps the owner's credentials (RFC 0012): passwords, tokens and keys
// that tools use to act for them.
//
// A credential is a file, readable by the daemon's user alone. It is never in the
// database, the log, a reply on the control socket, or anything the model reads.
package secret

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// MaxValue is the longest credential kept: enough for a private key.
const MaxValue = 16 << 10

// minScrub is the shortest value Scrub looks for. Anything shorter would be found in
// ordinary text by accident.
const minScrub = 8

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// ValidName reports whether name can name a credential.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// Info is a credential as it may be shown: never its value.
type Info struct {
	Name    string    `json:"name"`
	Changed time.Time `json:"changed"`
}

// Store is the credentials in one directory.
type Store struct {
	dir string

	mu     sync.Mutex
	values map[string]string
}

// Open reads the store in dir, creating it if it isn't there.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("secret: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("secret: %w", err)
	}
	s := &Store{dir: dir, values: map[string]string{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("secret: %w", err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !ValidName(e.Name()) {
			continue
		}
		// One copied in by hand, or left by a looser umask, is tightened here.
		if err := os.Chmod(filepath.Join(dir, e.Name()), 0o600); err != nil {
			return nil, fmt.Errorf("secret: %w", err)
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("secret: %s can't be read: %w", e.Name(), err)
		}
		s.values[e.Name()] = string(b)
	}
	return s, nil
}

// Set saves a credential, replacing any before it. Line ends after the value are dropped:
// they come from how it was typed or piped, not from the credential.
func (s *Store) Set(name, value string) error {
	value = strings.TrimRight(value, "\r\n")
	switch {
	case !ValidName(name):
		return errors.New("a credential's name is a lower-case word: letters, digits and _, at most 40")
	case value == "":
		return errors.New("the credential is empty")
	case len(value) > MaxValue:
		return fmt.Errorf("the credential is longer than %d bytes", MaxValue)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := write(filepath.Join(s.dir, name), value); err != nil {
		return err
	}
	s.values[name] = value
	return nil
}

// write puts value at path so that a reader sees the old file or the new one, never half.
func write(path, value string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return fmt.Errorf("secret: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err == nil {
		_, err = tmp.WriteString(value)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("secret: %w", err)
	}
	return nil
}

// Delete forgets a credential.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.values[name]; !ok {
		return fmt.Errorf("there is no credential %q", name)
	}
	if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("secret: %w", err)
	}
	delete(s.values, name)
	return nil
}

// Has reports whether a credential is saved.
func (s *Store) Has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.values[name]
	return ok
}

// List is every credential, by name. Never a value.
func (s *Store) List() []Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Info, 0, len(s.values))
	for name := range s.values {
		info := Info{Name: name}
		if st, err := os.Stat(filepath.Join(s.dir, name)); err == nil {
			info.Changed = st.ModTime()
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Share makes dir hold exactly the named credentials that are saved, one file each, and
// nothing else. It is how a program that was granted some gets them, and stops having them.
func (s *Store) Share(dir string, names []string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("secret: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	want := map[string]bool{}
	for _, n := range names {
		if v, ok := s.values[n]; ok {
			want[n] = true
			if err := write(filepath.Join(dir, n), v); err != nil {
				return err
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("secret: %w", err)
	}
	for _, e := range entries {
		if !want[e.Name()] {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return fmt.Errorf("secret: %w", err)
			}
		}
	}
	return nil
}

// Scrub replaces every saved credential found in text with its name. It is a net under the
// rule that nothing hands the model a credential, for the tool that prints one in an error
// or the owner who pastes one into the conversation. It can't catch one that was encoded.
func (s *Store) Scrub(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.values))
	for name, v := range s.values {
		if len(v) >= minScrub && strings.Contains(text, v) {
			names = append(names, name)
		}
	}
	// Longest first: when one credential holds another, removing the shorter first would
	// leave the rest of the longer one behind.
	sort.Slice(names, func(i, j int) bool {
		if a, b := len(s.values[names[i]]), len(s.values[names[j]]); a != b {
			return a > b
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		text = strings.ReplaceAll(text, s.values[name], "[credential "+name+" removed]")
	}
	return text
}
