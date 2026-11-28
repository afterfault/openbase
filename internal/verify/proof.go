// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Manifest is manifest.json, in the pr-proof convention: {sha, ran,
// environment, commands, claims, timings, notShown}. The fields after
// NotShown are OpenBase's own.
type Manifest struct {
	SHA         string   `json:"sha"`
	Ran         string   `json:"ran"`
	Environment string   `json:"environment"`
	Commands    []string `json:"commands"`
	Claims      []Claim  `json:"claims"`
	Timings     string   `json:"timings"`
	NotShown    []string `json:"notShown"`
	// UnscannedChecked is pr-proof's confirmation that files the scan
	// can't read (archives, traces) were checked by hand; set only by
	// --confirm-unscanned.
	UnscannedChecked bool `json:"unscannedChecked,omitempty"`

	Check     string     `json:"check"`
	Target    string     `json:"target"`
	SessionID string     `json:"sessionId,omitempty"`
	Recording *Recording `json:"recording,omitempty"`
	Files     []string   `json:"files"`
}

// Claim is one thing the run shows true or false.
type Claim struct {
	Claim    string   `json:"claim"`
	Result   string   `json:"result"`
	Evidence []string `json:"evidence"`
	// Error says why a failed claim failed.
	Error string `json:"error,omitempty"`
}

// Recording points at the session's recording: the dashboard page that
// shows it, and the exported events when --export-recording was given.
type Recording struct {
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
}

// ErrRefused is returned when the proof folder was not written because a
// file in it looks like it holds a secret, or can't be checked.
var ErrRefused = errors.New("proof refused")

// Refusal lists why a proof folder was refused. It names files and secret
// kinds, never the values.
type Refusal struct{ Reasons []string }

func (r *Refusal) Error() string {
	return "the proof folder was not written: " + strings.Join(r.Reasons, "; ")
}

func (r *Refusal) Unwrap() error { return ErrRefused }

var (
	textExt  = regexp.MustCompile(`(?i)\.(json|ndjson|txt|log|har|md|csv|ya?ml|html?|xml|js|mjs|ts)$`)
	imageExt = regexp.MustCompile(`(?i)\.(png|jpe?g|gif|webp)$`)
	videoExt = regexp.MustCompile(`(?i)\.(webm|mp4|mov)$`)
)

// maxProofFile caps one file in the proof folder.
const maxProofFile = 200 << 20

// kind sorts a proof file: "text" is scanned for secrets, "media" is a
// picture or video a reviewer looks at, and anything else is "unscanned"
// and needs --confirm-unscanned. The content decides as much as the name:
// a .png that isn't a PNG is not media.
func kind(name string, head []byte) string {
	switch {
	case imageExt.MatchString(name) || videoExt.MatchString(name):
		if isMedia(head) {
			return "media"
		}
		return "unscanned"
	case textExt.MatchString(name) && utf8.Valid(head) && !bytes.ContainsRune(head, 0):
		return "text"
	}
	return "unscanned"
}

func isMedia(b []byte) bool {
	for _, magic := range [][]byte{
		{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, {0xff, 0xd8, 0xff}, []byte("GIF87a"), []byte("GIF89a"),
		{0x1a, 0x45, 0xdf, 0xa3}, // WebM / Matroska
	} {
		if bytes.HasPrefix(b, magic) {
			return true
		}
	}
	// WebP: RIFF....WEBP; MP4 and QuickTime: ....ftyp
	return (len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP") || (len(b) >= 8 && string(b[4:8]) == "ftyp")
}

// scan checks every file under dir: no symlinks or special files, nothing
// over the size cap, no secret shape or known secret in a text file, and no
// file the scan can't read unless confirmed. It returns the files' slash
// paths, sorted.
func scan(dir string, s *scrubber, confirmUnscanned bool) ([]string, error) {
	var files, reasons []string
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	// Walk and read through the root, so a file swapped for a symlink
	// mid-scan can't point the read outside the folder.
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			reasons = append(reasons, rel+" is a symbolic link")
			return nil
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			reasons = append(reasons, rel+" is not a regular file")
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxProofFile {
			reasons = append(reasons, fmt.Sprintf("%s is over %d MB", rel, maxProofFile>>20))
			return nil
		}
		data, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		files = append(files, rel)
		switch kind(rel, data[:min(len(data), 512)]) {
		case "media":
		case "text":
			if !utf8.Valid(data) {
				reasons = append(reasons, rel+" is not UTF-8 text, so it can't be scanned")
			} else if k := SecretsIn(string(data)); len(k) > 0 {
				reasons = append(reasons, fmt.Sprintf("%s contains what looks like a %s", rel, strings.Join(k, ", ")))
			} else if s.knownIn(string(data)) {
				reasons = append(reasons, rel+" contains a value this run knows is secret (the API key, the session's signing key or a value typed from the environment)")
			}
		default:
			if !confirmUnscanned {
				reasons = append(reasons, rel+" is neither text nor a picture or video, so it can't be scanned for secrets (traces and archives can hold cookies); check it by hand and pass --confirm-unscanned")
			} else if s.knownIn(string(data)) {
				reasons = append(reasons, rel+" contains a value this run knows is secret")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(reasons) > 0 {
		return nil, &Refusal{Reasons: reasons}
	}
	slices.Sort(files)
	return files, nil
}

// staging is the folder a run writes into before the scan; it becomes the
// proof folder only when the scan passes.
type staging struct {
	root *os.Root
	dir  string
}

// newStaging makes an empty folder next to out. out itself must not exist,
// so a run never writes into, or through, something already there.
func newStaging(out string) (*staging, error) {
	out = filepath.Clean(out)
	if _, err := os.Lstat(out); err == nil {
		return nil, fmt.Errorf("%s already exists; give --out a new folder", out)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	parent := filepath.Dir(out)
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, ".openbase-verify-")
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &staging{root: root, dir: dir}, nil
}

// write creates name (a slash path inside the folder) and fails if it
// exists. os.Root keeps the write inside the folder even through symlinks.
func (st *staging) write(name string, data []byte) error {
	if !fs.ValidPath(name) || path.Clean(name) != name {
		return fmt.Errorf("bad proof file name %q", name)
	}
	if d := path.Dir(name); d != "." {
		if err := st.root.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	f, err := st.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err = io.Copy(f, bytes.NewReader(data)); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// writeJSON writes v indented, after redacting every string in it.
func (st *staging) writeJSON(name string, v any, s *scrubber) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var generic any
	if err = json.Unmarshal(raw, &generic); err != nil {
		return err
	}
	out, err := json.MarshalIndent(s.json(generic), "", "  ")
	if err != nil {
		return err
	}
	return st.write(name, append(out, '\n'))
}

// commit renames the staging folder to out, which must still not exist.
func (st *staging) commit(out string) error {
	if err := st.root.Close(); err != nil {
		return err
	}
	return renameNew(st.dir, out)
}

// renameChecked is the fallback where the system has no rename that refuses
// to replace: it checks first, leaving a short window.
func renameChecked(from, to string) error {
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("%s appeared while the check ran; the proof is not written", to)
	}
	return os.Rename(from, to)
}

// discard removes the staging folder.
func (st *staging) discard() {
	_ = st.root.Close()
	_ = os.RemoveAll(st.dir)
}
