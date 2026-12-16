// Package dotenv reads a .env file: the local convention for giving a program its
// credentials without exporting them in every shell.
//
// The file is NAME=value lines. It is read, never run. What the environment already holds
// wins, so a service manager's settings and a one-off `NAME=x aurilisd` are not overridden.
// Nothing here prints or returns a value: a credential's value never reaches a log line or
// an error (RFC 0012).
package dotenv

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Loaded says what a file gave.
type Loaded struct {
	Names []string // set from the file, in the file's order
	Open  bool     // the file can be read by users other than its owner
}

// Load reads path and sets each name the environment doesn't already have. A file that
// isn't there is not an error: Loaded is then empty.
func Load(path string) (Loaded, error) {
	return load(path, os.LookupEnv, os.Setenv)
}

func load(path string, lookup func(string) (string, bool), set func(string, string) error) (Loaded, error) {
	var got Loaded
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return got, nil
	}
	if err != nil {
		return got, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil {
		if st.IsDir() {
			return got, nil
		}
		got.Open = st.Mode().Perm()&0o077 != 0
	}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		name, value, ok := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		if !ok || !validName(name) {
			// The line is not quoted back: it may be a value pasted on its own.
			return got, fmt.Errorf("%s line %d: want NAME=value", path, n)
		}
		value = unquote(strings.TrimSpace(value))
		if value == "" {
			continue // NAME= is a placeholder, as in .env.example
		}
		if _, have := lookup(name); have {
			continue
		}
		if err := set(name, value); err != nil {
			return got, fmt.Errorf("%s line %d: can't set %s", path, n, name)
		}
		got.Names = append(got.Names, name)
	}
	if err := sc.Err(); err != nil {
		return got, fmt.Errorf("%s: %w", path, err)
	}
	return got, nil
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		letter := r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z')
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// unquote takes one pair of matching quotes off a value. An unquoted value loses a
// trailing " # comment".
func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	if i := strings.Index(v, " #"); i >= 0 {
		return strings.TrimSpace(v[:i])
	}
	return v
}
