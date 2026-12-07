// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package safefile is the one place OpenBase creates or replaces files.
// Reviews kept finding the same mistakes in hand-written versions: a write
// that follows a symlink out of the folder it was meant for, a
// check-then-write race, a half-written file left behind by a crash, and a
// file holding a key that others can read. Every function here closes one of
// those:
//
//   - WriteAtomic and WriteSecret replace a file through a temporary file
//     and a rename, so readers see the old bytes or the new ones, never
//     part of either, and a symlink at the path is replaced, not followed;
//   - Create and CreateFile use O_EXCL, so they never write through a file
//     or symlink that is already there;
//   - Backup picks a fresh name with O_EXCL;
//   - Root confines writes to one folder (os.Root), and Inside refuses a
//     path that resolves outside a root.
//
// Anything that holds a secret is written with SecretMode (0600).
//
// The lint rules (.golangci.yml, forbidigo) ban os.WriteFile, os.Create and
// os.OpenFile everywhere else; see docs/guardrails.md.
package safefile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// SecretMode is the mode of every file that holds a key, token, cookie or
// other secret: readable and writable by its owner only.
const SecretMode fs.FileMode = 0o600

// ErrOutside is returned when a path resolves outside the root it must stay in.
var ErrOutside = errors.New("the path leads outside the folder it must stay in")

// WriteAtomic replaces path with data. It writes a temporary file in the
// same folder (created with O_EXCL and mode), syncs it and renames it over
// path, so a reader or a crash never sees a partial file. If path is a
// symbolic link, the link is replaced, not followed: resolve it first if the
// target is what should change.
func WriteAtomic(path string, data []byte, mode fs.FileMode) error {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	// CreateTemp makes the file 0600; Chmod sets exactly mode, without umask.
	if err = tmp.Chmod(mode.Perm()); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return syncDir(dir)
}

// syncDir makes a rename in dir durable: without it a crash can lose the
// rename on ext4 and XFS. Windows cannot sync a folder, and some file
// systems refuse to (EINVAL); the rename itself is done either way.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir) //nolint:gosec // the folder just written to
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, syscall.EINVAL) {
		return nil
	}
	return err
}

// WriteSecret is WriteAtomic with SecretMode, for files that hold a secret.
func WriteSecret(path string, data []byte) error { return WriteAtomic(path, data, SecretMode) }

// Create creates path, which must not exist, and writes data to it. O_EXCL
// makes it fail, rather than write through, when a file or a symbolic link
// is already at path.
func Create(path string, data []byte, mode fs.FileMode) error {
	f, err := CreateFile(path, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// CreateFile creates path for writing, failing when anything (a file, a
// symbolic link) is already there. The caller closes the file.
func CreateFile(path string, mode fs.FileMode) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm()) //nolint:gosec // O_EXCL: never follows or replaces an existing path
}

// OpenLock opens the lock file at path, made owner-only when missing, for
// an advisory lock. A symbolic link planted at path cannot lead it out of
// path's folder (an os.Root), and it writes nothing.
func OpenLock(path string) (*os.File, error) {
	r, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	f, err := r.OpenFile(filepath.Base(path), os.O_RDWR|os.O_CREATE, SecretMode)
	_ = r.Close() // the open file stays usable
	return f, err
}

// beforeCreate is a test hook, called with each backup name just before it
// is created.
var beforeCreate func(name string)

// Backup saves data next to path, as path+infix+"<UTC time>" (with "-2",
// "-3" and so on when that name is taken), and returns the name it used.
// Each name is created with O_EXCL, so a file or symbolic link planted at a
// candidate name is skipped, never written through. Use SecretMode when data
// holds a secret.
func Backup(path, infix string, data []byte, mode fs.FileMode, now time.Time) (string, error) {
	stamp := path + infix + now.UTC().Format("20060102T150405Z")
	for i := 1; i < 1000; i++ {
		name := stamp
		if i > 1 {
			name = fmt.Sprintf("%s-%d", stamp, i)
		}
		if beforeCreate != nil {
			beforeCreate(name)
		}
		err := Create(name, data, mode)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return name, nil
	}
	return "", errors.New("too many backups with the same time")
}

// Inside returns nil when path, with every symbolic link in it resolved,
// stays inside root (also resolved). A path that does not exist yet is
// judged by its deepest existing parent. Use it before writing into a
// folder that someone else controls, such as a cloned repository.
func Inside(root, path string) error {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	target, err := resolve(path, 0)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(r, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%s leads to %s, outside %s: %w", path, target, root, ErrOutside)
	}
	return nil
}

// resolve follows the symbolic links in p as far as p exists, and appends
// the part that does not exist yet. A dangling symbolic link is followed to
// where it points: writing to it would create its target.
func resolve(p string, depth int) (string, error) {
	if depth > 64 {
		return "", fmt.Errorf("%s: too many levels of symbolic links", p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if st, lerr := os.Lstat(p); lerr == nil && st.Mode()&fs.ModeSymlink != 0 {
		dest, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dest) {
			// The kernel reads a relative target from the link's real
			// folder, so resolve that first: under a symlinked folder,
			// ".." leaves from where the folder points, not from its name.
			parent, err := resolve(filepath.Dir(p), depth+1)
			if err != nil {
				return "", err
			}
			dest = filepath.Join(parent, dest)
		}
		return resolve(dest, depth+1)
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	rp, err := resolve(parent, depth+1)
	if err != nil {
		return "", err
	}
	return filepath.Join(rp, filepath.Base(p)), nil
}

// Root writes inside one folder only. It is an os.Root: no name, symbolic
// link or ".." can reach outside the folder.
type Root struct{ r *os.Root }

// OpenRoot opens dir for confined writes.
func OpenRoot(dir string) (*Root, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Root{r: r}, nil
}

// Close releases the folder.
func (r *Root) Close() error { return r.r.Close() }

// Create creates name (a slash-separated path inside the root, with its
// parent folders), which must not exist, and writes data to it.
func (r *Root) Create(name string, data []byte, mode fs.FileMode) error {
	if d := filepath.Dir(filepath.FromSlash(name)); d != "." {
		if err := r.r.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	f, err := r.r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = r.r.Remove(name)
	}
	return err
}
