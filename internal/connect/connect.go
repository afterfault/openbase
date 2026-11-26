package connect

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"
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
	p, err := r.Client.Path(r.Env, r.Project, r.Dir)
	if err != nil {
		return Change{}, err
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
	return c, nil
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
		backup = path + ".openbase-backup-" + now.UTC().Format("20060102T150405Z")
		for i := 2; ; i++ {
			if _, err := os.Lstat(backup); errors.Is(err, fs.ErrNotExist) {
				break
			}
			backup = fmt.Sprintf("%s.openbase-backup-%s-%d", path, now.UTC().Format("20060102T150405Z"), i)
		}
		if err = os.WriteFile(backup, current, mode); err != nil { //nolint:gosec // same permissions as the original
			return "", fmt.Errorf("could not back up %s: %w", c.Path, err)
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a tool's config folder, like ~/.cursor
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".openbase-connect-*")
	if err != nil {
		return backup, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err = tmp.Chmod(mode); err == nil {
		_, err = tmp.Write(c.After)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return backup, err
}

// Lookup reads the named server back from the client's file.
func Lookup(r Request) (Server, string, error) {
	p, err := r.Client.Path(r.Env, r.Project, r.Dir)
	if err != nil {
		return Server{}, "", err
	}
	src, err := os.ReadFile(p) //nolint:gosec // the user's own tool configuration
	if errors.Is(err, fs.ErrNotExist) {
		return Server{}, p, fmt.Errorf("%s does not exist; run openbase connect %s first", p, r.Client.ID)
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
		return Server{}, p, fmt.Errorf("%s has no %q server under %q; run openbase connect %s first", p, r.Name, key, r.Client.ID)
	}
	s, err := r.Client.read(m)
	if err != nil {
		return s, p, fmt.Errorf("%s: %s.%s: %w", p, key, r.Name, err)
	}
	return s, p, nil
}

// Snippet is the entry as it would appear in an otherwise empty file.
func Snippet(c *Client, s Server, project bool, name string) (string, error) {
	if c.TOML {
		e := c.Entry(s, project).(tomlEntry)
		return e.text(c.Key(project), name), nil
	}
	v, err := render(obj{{c.Key(project), obj{{name, c.Entry(s, project)}}}}, "", "  ")
	return v + "\n", err
}
