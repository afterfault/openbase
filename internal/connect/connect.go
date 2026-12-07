// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safefile"
)

// Request is one change to one client's configuration.
type Request struct {
	Client  *Client
	Env     Env
	Project bool   // project scope instead of user scope
	Dir     string // the project's root, for project scope
	Name    string // the server's name in the file, usually "openbase"
	Server  Server // what to write; ignored by Remove
	Remove  bool
}

// Change is a planned edit of one file.
type Change struct {
	Path          string
	Before, After []byte
	Existed       bool
	// KeyInBefore is set when the entry in Before carries an API key, so a
	// backup of it does too.
	KeyInBefore bool
}

// Changed reports whether the file would change.
func (c Change) Changed() bool { return !bytes.Equal(c.Before, c.After) }

var validName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidName reports whether name can be a server name in every client.
func ValidName(name string) bool { return validName.MatchString(name) }

// Plan reads the client's file and computes the edit, without writing.
func Plan(r Request) (Change, error) {
	if !ValidName(r.Name) {
		return Change{}, fmt.Errorf("server name %q: use letters, digits, - and _ only", r.Name)
	}
	if !r.Remove && r.Server.HTTP() && r.Client.stdioOnly {
		return Change{}, fmt.Errorf("%s starts only local (stdio) servers from its file; connect it with the default stdio transport", r.Client.Name)
	}
	p, err := r.Client.Path(r.Env, r.Project, r.Dir)
	if err != nil {
		return Change{}, err
	}
	if r.Project {
		if err = insideProject(r.Dir, p); err != nil {
			return Change{Path: p}, err
		}
	}
	c := Change{Path: p}
	c.Before, err = os.ReadFile(p) //nolint:gosec // the user's own tool configuration
	switch {
	case errors.Is(err, fs.ErrNotExist):
		c.Before = nil
	case err != nil:
		return c, err
	default:
		c.Existed = true
	}
	key := r.Client.Key(r.Project)
	if r.Client.TOML {
		var e *tomlEntry
		if !r.Remove {
			x := r.Client.Entry(r.Server, r.Project).(tomlEntry)
			e = &x
		}
		c.After, err = setTOML(c.Before, key, r.Name, e)
	} else {
		var v any
		if !r.Remove {
			v = r.Client.Entry(r.Server, r.Project)
		}
		c.After, err = setJSON(c.Before, key, r.Name, v)
	}
	if err != nil {
		return c, fmt.Errorf("%s: %w; nothing was changed", p, err)
	}
	c.KeyInBefore = holdsKey(c.Before, r.Client, key, r.Name)
	return c, nil
}

// insideProject refuses a project file that resolves (through a symlink in
// the project) to a place outside the project's root.
// A dangling symlink counts as where it points, since writing would create
// its target (safefile.Inside).
func insideProject(dir, p string) error {
	if err := safefile.Inside(dir, p); errors.Is(err, safefile.ErrOutside) {
		return fmt.Errorf("%s leads outside the project %s; openbase connect does not follow it there, nothing was changed", p, dir)
	} else if err != nil {
		return err
	}
	return nil
}

// holdsKey reports whether the named entry in src carries an OpenBase API
// key (in its env or an Authorization header).
func holdsKey(src []byte, c *Client, key, name string) bool {
	if len(src) == 0 {
		return false
	}
	var m map[string]any
	var err error
	if c.TOML {
		m, err = getTOML(src, key, name)
	} else {
		m, err = getJSON(src, key, name)
	}
	if err != nil || m == nil {
		return keyPattern.Match(src)
	}
	s, err := c.read(m)
	if err != nil {
		return keyPattern.Match(src)
	}
	return s.Env["OPENBASE_API_KEY"] != "" || s.Headers["Authorization"] != "" || keyPattern.Match(src)
}

// keyPattern is the shape of an OpenBase API key (internal/auth).
var keyPattern = regexp.MustCompile(`ob_live_[A-Za-z0-9]{32}`)

// Redact replaces the given keys, and anything shaped like an OpenBase API
// key, with <OPENBASE_API_KEY>, for output that may land in a transcript.
//
// A key of any length is replaced where an entry holds it: quoted as a
// value, or after "Bearer ". A key of 8 characters or more is replaced
// everywhere. A short key (a bootstrap key such as "devkey") is not
// replaced inside other words, which it could match by chance.
func Redact(text string, keys ...string) string {
	const mask = "<OPENBASE_API_KEY>"
	for _, k := range keys {
		switch {
		case k == "":
		case len(k) >= 8:
			text = strings.ReplaceAll(text, k, mask)
		default:
			for _, q := range []string{`"`, `'`} {
				text = strings.ReplaceAll(text, q+k+q, q+mask+q)
				text = strings.ReplaceAll(text, q+"Bearer "+k+q, q+"Bearer "+mask+q)
			}
		}
	}
	return keyPattern.ReplaceAllString(text, "<OPENBASE_API_KEY>")
}

// KeyOf is the API key a server entry carries, or "".
func KeyOf(s Server) string {
	if k := s.Env["OPENBASE_API_KEY"]; k != "" {
		return k
	}
	return strings.TrimPrefix(s.Headers["Authorization"], "Bearer ")
}

// KeyBackups lists the backups of the client's file that still hold an
// OpenBase API key.
func KeyBackups(r Request) ([]string, error) {
	p, err := r.Client.Path(r.Env, r.Project, r.Dir)
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, d := range entries {
		if !d.IsDir() && strings.HasPrefix(d.Name(), filepath.Base(p)+".openbase-backup-") {
			matches = append(matches, filepath.Join(filepath.Dir(p), d.Name()))
		}
	}
	var out []string
	for _, b := range matches {
		src, err := os.ReadFile(b) //nolint:gosec // our own backup of the user's file
		if err != nil {
			continue
		}
		if holdsKey(src, r.Client, r.Client.Key(r.Project), r.Name) {
			out = append(out, b)
		}
	}
	return out, nil
}

// Matches explains why a stored entry is not the one openbase connect writes
// for want, or returns nil when it is. want's Env lists the variables the
// entry may set.
func Matches(got, want Server) error {
	switch {
	case got.HTTP():
		return fmt.Errorf("it connects to %s over HTTP, and openbase connect writes only the stdio bridge into project files", got.URL)
	case got.Command != want.Command:
		return fmt.Errorf("it starts %q, not %q", got.Command, want.Command)
	case !reflect.DeepEqual(args(got.Args), args(want.Args)):
		return fmt.Errorf("its arguments are %q, not %q", got.Args, want.Args)
	}
	for _, k := range sortedKeys(got.Env) {
		if w, ok := want.Env[k]; !ok || w != got.Env[k] {
			return fmt.Errorf("it sets %s=%q, which openbase connect does not write", k, got.Env[k])
		}
	}
	return nil
}

// Apply writes a planned change: it backs the old file up next to it, then
// replaces it atomically, keeping its permissions (0600 for a new file that
// holds a key). It returns the backup's path, or "" when there was no file.
func Apply(c Change, secret bool, now time.Time) (string, error) {
	if !c.Changed() {
		return "", nil
	}
	path := c.Path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved // edit the file a symlinked config points at
	}
	mode := fs.FileMode(0o644)
	if secret {
		mode = 0o600
	}
	backup := ""
	if c.Existed {
		st, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		mode = st.Mode().Perm()
		if secret {
			mode &^= 0o077
		}
		current, err := os.ReadFile(path) //nolint:gosec // the user's own tool configuration
		if err != nil {
			return "", err
		}
		if !bytes.Equal(current, c.Before) {
			return "", fmt.Errorf("%s changed while openbase connect was running; run it again", c.Path)
		}
		if backup, err = safefile.Backup(path, ".openbase-backup-", current, mode, now); err != nil {
			return "", fmt.Errorf("could not back up %s: %w", c.Path, err)
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a tool's config folder, like ~/.cursor
		return "", err
	}
	return backup, safefile.WriteAtomic(path, c.After, mode)
}

// NotConfiguredError is Lookup's error when the file or the entry does not
// exist, as opposed to a file that is there but cannot be read.
type NotConfiguredError struct{ msg string }

func (e *NotConfiguredError) Error() string { return e.msg }

// Lookup reads the named server back from the client's file.
func Lookup(r Request) (Server, string, error) {
	p, err := r.Client.Path(r.Env, r.Project, r.Dir)
	if err != nil {
		return Server{}, "", err
	}
	if r.Project {
		if err = insideProject(r.Dir, p); err != nil {
			return Server{}, p, err
		}
	}
	src, err := os.ReadFile(p) //nolint:gosec // the user's own tool configuration
	if errors.Is(err, fs.ErrNotExist) {
		return Server{}, p, &NotConfiguredError{fmt.Sprintf("%s does not exist; run openbase connect %s first", p, r.Client.ID)}
	}
	if err != nil {
		return Server{}, p, err
	}
	key := r.Client.Key(r.Project)
	var m map[string]any
	if r.Client.TOML {
		m, err = getTOML(src, key, r.Name)
	} else {
		m, err = getJSON(src, key, r.Name)
	}
	if err != nil {
		return Server{}, p, fmt.Errorf("%s: %w", p, err)
	}
	if m == nil {
		return Server{}, p, &NotConfiguredError{fmt.Sprintf("%s has no %q server under %q; run openbase connect %s first", p, r.Name, key, r.Client.ID)}
	}
	s, err := r.Client.read(m)
	if err != nil {
		return s, p, fmt.Errorf("%s: %s.%s: %w", p, key, r.Name, err)
	}
	return s, p, nil
}

// Snippet is the entry as it would appear in an otherwise empty file.
func Snippet(c *Client, s Server, project bool, name string) (string, error) {
	if s.HTTP() && c.stdioOnly {
		return "", fmt.Errorf("%s starts only local (stdio) servers from its file; use the default stdio transport", c.Name)
	}
	if c.TOML {
		e := c.Entry(s, project).(tomlEntry)
		return e.text(c.Key(project), name), nil
	}
	v, err := render(obj{{c.Key(project), obj{{name, c.Entry(s, project)}}}}, "", "  ")
	return v + "\n", err
}
