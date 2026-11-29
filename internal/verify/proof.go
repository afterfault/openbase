// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/afterfault/openbase/internal/safefile"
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
	// Cells lists the runs of a check over viewports, a matrix or several
	// check files: each run's folder under cells/ and its result. A run of
	// one check at one size has none and keeps the flat layout.
	Cells []CellSummary `json:"cells,omitempty"`
	// Digests holds the SHA-256 of every other file in the proof, so a
	// changed, added or missing file is caught (openbase verify check-proof).
	Digests map[string]string `json:"digests,omitempty"`
	// Signed names the file holding the manifest's signature, when the run
	// signed it.
	Signed string `json:"signed,omitempty"`
}

// CellSummary is one run of a matrix in the manifest.
type CellSummary struct {
	Name      string  `json:"name"`
	Dir       string  `json:"dir"`
	Check     string  `json:"check"`
	Viewport  string  `json:"viewport"`
	Matrix    string  `json:"matrix,omitempty"`
	Target    string  `json:"target"`
	SessionID string  `json:"sessionId,omitempty"`
	Result    string  `json:"result"`
	TotalMS   float64 `json:"totalMs"`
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
	pngExt   = regexp.MustCompile(`(?i)\.png$`)
)

// Limits on the proof. It is held in memory until it is written.
const (
	maxProofFile  = 200 << 20
	maxProofTotal = 1 << 30
	maxProofFiles = 5000
	// An archive under --confirm-unscanned is opened up to these limits;
	// past them it is refused.
	maxExpand       = 512 << 20
	maxArchiveFiles = 10000
	maxArchiveDepth = 3
)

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

// staging holds the proof in memory until the scan passes. Nothing is
// written under --out until commit, and commit writes the very bytes the
// scan read: a script, or a process it left running, can't change a file
// between the scan and the publish, because no folder it can reach is
// published.
type staging struct {
	mu    sync.Mutex // cells of a run write at once
	out   string
	files map[string][]byte
	size  int64
	// limit caps size (maxProofTotal when zero).
	limit   int64
	reasons []string
	// clean is what the last scan passed: each file's bytes, and how many
	// secrets the scrubber knew then. A later scan checks only what changed.
	clean      map[string][]byte
	cleanKnown int
}

// newStaging checks that out does not exist and that its parent can be
// made. out must stay missing until commit, so a run never writes into, or
// through, something already there.
func newStaging(out string) (*staging, error) {
	out = filepath.Clean(out)
	if _, err := os.Lstat(out); err == nil {
		return nil, fmt.Errorf("%s already exists; give --out a new folder", out)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return nil, err
	}
	return &staging{out: out, files: map[string][]byte{}}, nil
}

// write adds name (a slash path inside the proof). A name is written once,
// and never both as a file and as a folder.
func (st *staging) write(name string, data []byte) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !fs.ValidPath(name) || name == "." || path.Clean(name) != name {
		return fmt.Errorf("bad proof file name %q", name)
	}
	if _, ok := st.files[name]; ok {
		return fmt.Errorf("%s is written twice", name)
	}
	for d := path.Dir(name); d != "."; d = path.Dir(d) {
		if _, ok := st.files[d]; ok {
			return fmt.Errorf("%s is a file, so it can't hold %s", d, name)
		}
	}
	for k := range st.files {
		if strings.HasPrefix(k, name+"/") {
			return fmt.Errorf("%s is a folder", name)
		}
	}
	if len(st.files) >= maxProofFiles {
		return fmt.Errorf("the proof holds more than %d files", maxProofFiles)
	}
	limit := st.limit
	if limit <= 0 {
		limit = maxProofTotal
	}
	if st.size+int64(len(data)) > limit {
		return fmt.Errorf("the proof is over %d MB", limit>>20)
	}
	st.files[name] = data
	st.size += int64(len(data))
	return nil
}

// writeJSON writes v indented, after redacting every string in it.
// refuse notes why the proof can't be published.
func (st *staging) refuse(reason string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.reasons = append(st.reasons, reason)
}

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

// adopt reads the files under dir into the proof, under prefix, and returns
// their names. Each file is read once, through an os.Root so a symlink can't
// point the read outside dir; whatever happens to dir afterwards does not
// reach the proof. Symbolic links and special files are refused.
func (st *staging) adopt(dir, prefix string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var names []string
	err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := path.Join(prefix, rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			st.refuse(name + " is a symbolic link")
			return nil
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			st.refuse(name + " is not a regular file")
			return nil
		}
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if info, err := f.Stat(); err != nil {
			return err
		} else if !info.Mode().IsRegular() {
			st.refuse(name + " is not a regular file")
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(f, maxProofFile+1))
		if err != nil {
			return err
		}
		if len(data) > maxProofFile {
			st.refuse(fmt.Sprintf("%s is over %d MB", name, maxProofFile>>20))
			return nil
		}
		if err := st.write(name, data); err != nil {
			return err
		}
		names = append(names, name)
		return nil
	})
	return names, err
}

// scan checks every file in the proof: no secret shape or known secret in
// any file (text, media and, with confirmUnscanned, the rest, archives
// opened), no file the scan can't read unless confirmed, and none of the
// problems adopt found. It returns the file names, sorted.
func (st *staging) scan(s *scrubber, confirmUnscanned bool) ([]string, error) {
	reasons := slices.Clone(st.reasons)
	names := slices.Sorted(maps.Keys(st.files))
	known := len(s.list())
	if known != st.cleanKnown {
		st.clean = nil
	}
	// Files are checked at once (a run's traces add up to tens of
	// megabytes); their reasons keep the files' order.
	found := make([][]string, len(names))
	work := make(chan int)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(names)) {
		wg.Go(func() {
			for i := range work {
				found[i] = checkFile(names[i], st.files[names[i]], s, confirmUnscanned)
			}
		})
	}
	for i, name := range names {
		if prev, ok := st.clean[name]; ok && bytes.Equal(prev, st.files[name]) {
			continue
		}
		work <- i
	}
	close(work)
	wg.Wait()
	for _, r := range found {
		reasons = append(reasons, r...)
	}
	if len(reasons) > 0 {
		return nil, &Refusal{Reasons: reasons}
	}
	st.clean, st.cleanKnown = make(map[string][]byte, len(names)), known
	for _, name := range names {
		st.clean[name] = st.files[name]
	}
	return names, nil
}

// scan checks the files in dir as a proof folder; tests use it.
func scan(dir string, s *scrubber, confirmUnscanned bool) ([]string, error) {
	st := &staging{files: map[string][]byte{}}
	if _, err := st.adopt(dir, ""); err != nil {
		return nil, err
	}
	return st.scan(s, confirmUnscanned)
}

// checkFile returns why one file can't go in the proof, if it can't.
func checkFile(name string, data []byte, s *scrubber, confirmUnscanned bool) []string {
	switch kind(name, data[:min(len(data), 512)]) {
	case "text":
		if !utf8.Valid(data) {
			return []string{name + " is not UTF-8 text, so it can't be scanned"}
		}
		return secretReasons(name, data, s)
	case "media":
		if r := secretReasons(name, data, s); len(r) > 0 {
			return r
		}
		if pngExt.MatchString(name) {
			if p := pngProblem(data); p != "" {
				return []string{name + " " + p}
			}
		}
		if zipInside(data) {
			return []string{name + " has an archive inside it"}
		}
		return nil
	}
	if !confirmUnscanned {
		return []string{name + " is neither text nor a picture or video, so it can't be scanned for secrets (traces and archives can hold cookies); check it by hand and pass --confirm-unscanned"}
	}
	return inspect(name, data, s, 0, &budget{bytes: maxExpand, files: maxArchiveFiles})
}

// secretReasons looks for secret shapes and known secrets in data.
func secretReasons(name string, data []byte, s *scrubber) []string {
	text := string(data)
	if k := SecretsIn(text); len(k) > 0 {
		return []string{fmt.Sprintf("%s contains what looks like a %s", name, strings.Join(k, ", "))}
	}
	if s.knownIn(text) {
		return []string{name + " contains a value this run knows is secret (the API key, the session's signing key or a value typed from the environment)"}
	}
	return nil
}

// pngProblem checks a PNG's chunks: the file must end with IEND, and it may
// not hold compressed text chunks, which the scan can't read.
func pngProblem(b []byte) string {
	i := 8
	for i+12 <= len(b) {
		n := int(binary.BigEndian.Uint32(b[i:]))
		typ := string(b[i+4 : i+8])
		end := i + 12 + n
		if n < 0 || end > len(b) || end < i {
			return "is not a complete PNG"
		}
		switch typ {
		case "IEND":
			if end != len(b) {
				return "has bytes after the end of the image"
			}
			return ""
		case "zTXt", "iTXt":
			return "holds compressed text chunks the scan can't read"
		}
		i = end
	}
	return "is not a complete PNG"
}

// zipInside reports a zip archive appended to a file, as a polyglot has.
func zipInside(b []byte) bool {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	return err == nil && len(zr.File) > 0
}

// budget bounds how much an archive may expand to.
type budget struct {
	bytes int64
	files int
}

// otherCompression names compressed formats the scan can't open.
func otherCompression(b []byte) string {
	for _, f := range []struct {
		magic, name string
	}{
		{"BZh", "bzip2"}, {"\xfd7zXZ\x00", "xz"}, {"\x28\xb5\x2f\xfd", "zstd"}, {"7z\xbc\xaf\x27\x1c", "7-Zip"},
		{"Rar!\x1a\x07", "RAR"}, {"\x04\x22\x4d\x18", "LZ4"}, {"\x1f\x9d", "compress"}, {"LZIP", "lzip"},
	} {
		if bytes.HasPrefix(b, []byte(f.magic)) {
			return f.name
		}
	}
	return ""
}

// inspect checks a file the user confirmed: its bytes as they are, and,
// when it is a zip, gzip or tar archive, every file inside it, nested up to
// maxArchiveDepth. A format the scan can't open is refused.
func inspect(name string, data []byte, s *scrubber, depth int, b *budget) []string {
	if r := secretReasons(name, data, s); len(r) > 0 {
		return r
	}
	refuse := func(why string) []string {
		return []string{name + " " + why + ", so it is refused even with --confirm-unscanned"}
	}
	isZip := bytes.HasPrefix(data, []byte("PK\x03\x04")) || bytes.HasPrefix(data, []byte("PK\x05\x06")) || zipInside(data)
	isGzip := bytes.HasPrefix(data, []byte{0x1f, 0x8b})
	isTar := len(data) >= 262 && string(data[257:262]) == "ustar"
	if !isZip && !isGzip && !isTar {
		if f := otherCompression(data); f != "" {
			return refuse("is compressed with " + f + ", which the scan can't open")
		}
		return nil
	}
	if depth >= maxArchiveDepth {
		return refuse(fmt.Sprintf("nests archives more than %d deep", maxArchiveDepth))
	}
	read := func(r io.Reader) ([]byte, string) {
		out, err := io.ReadAll(io.LimitReader(r, b.bytes+1))
		if int64(len(out)) > b.bytes {
			return nil, fmt.Sprintf("expands past %d MB", maxExpand>>20)
		}
		if err != nil {
			return nil, "can't be read whole (" + err.Error() + ")"
		}
		b.bytes -= int64(len(out))
		return out, ""
	}
	var reasons []string
	entry := func(inner string, r io.Reader) bool {
		b.files--
		if b.files < 0 {
			reasons = append(reasons, refuse(fmt.Sprintf("holds more than %d files", maxArchiveFiles))...)
			return false
		}
		content, why := read(r)
		if why != "" {
			reasons = append(reasons, refuse(inner+" "+why)...)
			return false
		}
		reasons = append(reasons, inspect(name+"!"+inner, content, s, depth+1, b)...)
		return true
	}
	switch {
	case isZip:
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return refuse("looks like a zip the scan can't open")
		}
		for _, f := range zr.File {
			if f.Flags&1 != 0 {
				return refuse("holds an encrypted file")
			}
			if strings.HasSuffix(f.Name, "/") {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return refuse("holds a file the scan can't open (" + err.Error() + ")")
			}
			ok := entry(f.Name, rc)
			_ = rc.Close()
			if !ok {
				break
			}
		}
	case isGzip:
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return refuse("looks like a gzip file the scan can't open")
		}
		entry("(gunzipped)", zr)
	case isTar:
		tr := tar.NewReader(bytes.NewReader(data))
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return refuse("looks like a tar file the scan can't read")
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			if !entry(h.Name, tr) {
				break
			}
		}
	}
	return reasons
}

// commit writes the proof into a new folder beside out, from the bytes in
// memory, and renames it to out, which must still not exist.
func (st *staging) commit() (err error) {
	dir, err := os.MkdirTemp(filepath.Dir(st.out), ".openbase-verify-")
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = os.RemoveAll(dir)
		}
	}()
	// Each file is created with O_EXCL inside an os.Root, so nothing in the
	// new folder is followed out of it or overwritten.
	root, err := safefile.OpenRoot(dir)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(st.files)) {
		if err = root.Create(name, st.files[name], 0o644); err != nil {
			_ = root.Close()
			return err
		}
	}
	if err = root.Close(); err != nil {
		return err
	}
	if err = safefile.RenameNew(dir, st.out); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s appeared while the check ran; the proof is not written", st.out)
	} else if err != nil {
		return err
	}
	done = true
	return nil
}
