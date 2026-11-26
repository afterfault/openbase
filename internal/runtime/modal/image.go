// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package modal

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ImageName is the Modal image name the build publishes under; its tag is a
// content hash of everything that goes into the image.
const ImageName = "openbase-browser"

// Recipe is the Modal build of the browser image, read from
// images/browser/Dockerfile: Modal builds the registry base and the RUN
// steps itself, and the build sandbox copies in the files Modal cannot take
// from a local build context (the agent binary, entrypoint and policy).
type Recipe struct {
	// Base is the runtime stage's FROM reference (a pinned registry image).
	Base string
	// Commands are the runtime stage's ARG, ENV and RUN instructions, in order.
	Commands []string
	// Files are the final stage's COPY instructions, resolved to local paths.
	Files []File
	// Env is the final stage's ENV, which a filesystem snapshot does not keep;
	// the driver passes it to every sandbox.
	Env map[string]string
	// Entrypoint is the image's ENTRYPOINT in exec form.
	Entrypoint []string
}

// File is one file the build sandbox copies into the image.
type File struct {
	Local, Remote string
	Mode          os.FileMode
}

var (
	copyFlag  = regexp.MustCompile(`^--([a-z]+)=(\S+)$`)
	execForm  = regexp.MustCompile(`^\[.*\]$`)
	quotedArg = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
)

// ParseDockerfile reads the browser Dockerfile. stage names the runtime
// stage (the one the final stage builds on); build artifacts that the final
// stage copies with --from=<other stage> come from artifacts, keyed by their
// path in that stage, and context files from root.
func ParseDockerfile(r io.Reader, root, stage string, artifacts map[string]string) (Recipe, error) {
	lines, err := instructions(r)
	if err != nil {
		return Recipe{}, err
	}
	var rec Recipe
	rec.Env = map[string]string{}
	current, final := "", false
	for _, line := range lines {
		op, rest, _ := strings.Cut(line, " ")
		rest = strings.TrimSpace(rest)
		switch strings.ToUpper(op) {
		case "FROM":
			f := strings.Fields(rest)
			current = ""
			if len(f) == 3 && strings.EqualFold(f[1], "AS") {
				current = f[2]
			}
			switch {
			case current == stage:
				rec.Base = f[0]
			case len(f) == 1 && f[0] == stage:
				final = true
			default:
				final = false
			}
			continue
		}
		if current != stage && !final {
			continue
		}
		switch strings.ToUpper(op) {
		case "ARG", "RUN":
			if final {
				return Recipe{}, fmt.Errorf("modal image: %s in the final stage is not supported", op)
			}
			rec.Commands = append(rec.Commands, line)
		case "ENV":
			k, v, ok := strings.Cut(rest, "=")
			if !ok {
				return Recipe{}, fmt.Errorf("modal image: ENV %q must be KEY=value", rest)
			}
			rec.Env[k] = strings.Trim(v, `"`)
			if !final {
				rec.Commands = append(rec.Commands, line)
			}
		case "USER", "EXPOSE", "WORKDIR", "LABEL":
			// The driver runs the agent as the browser user itself (setpriv);
			// Modal has no exposed ports, only tunnels; labels (such as the
			// image license) are image metadata Modal does not keep.
		case "COPY":
			f, err := copyFile(rest, root, artifacts)
			if err != nil {
				return Recipe{}, err
			}
			rec.Files = append(rec.Files, f)
		case "ENTRYPOINT":
			if !execForm.MatchString(rest) {
				return Recipe{}, errors.New("modal image: ENTRYPOINT must use the exec form")
			}
			rec.Entrypoint = nil
			for _, m := range quotedArg.FindAllStringSubmatch(rest, -1) {
				rec.Entrypoint = append(rec.Entrypoint, m[1])
			}
		default:
			return Recipe{}, fmt.Errorf("modal image: unsupported instruction %s", op)
		}
	}
	if rec.Base == "" || !final || len(rec.Entrypoint) == 0 {
		return Recipe{}, fmt.Errorf("modal image: no stage %q with a final stage built on it", stage)
	}
	return rec, nil
}

func copyFile(rest, root string, artifacts map[string]string) (File, error) {
	f := File{Mode: 0o644}
	from := ""
	fields := strings.Fields(rest)
	var paths []string
	for _, x := range fields {
		if m := copyFlag.FindStringSubmatch(x); m != nil {
			switch m[1] {
			case "from":
				from = m[2]
			case "chmod":
				var mode uint32
				if _, err := fmt.Sscanf(m[2], "%o", &mode); err != nil {
					return f, fmt.Errorf("modal image: COPY --chmod=%s", m[2])
				}
				f.Mode = os.FileMode(mode)
			default:
				return f, fmt.Errorf("modal image: COPY --%s is not supported", m[1])
			}
			continue
		}
		paths = append(paths, x)
	}
	if len(paths) != 2 {
		return f, fmt.Errorf("modal image: COPY %q must copy one file", rest)
	}
	f.Remote = paths[1]
	if from != "" {
		local, ok := artifacts[paths[0]]
		if !ok {
			return f, fmt.Errorf("modal image: no local build of %s from stage %s (pass it as an artifact)", paths[0], from)
		}
		f.Local = local
		f.Mode = 0o755
	} else {
		local, err := contextFile(root, paths[0])
		if err != nil {
			return f, err
		}
		f.Local = local
	}
	return f, nil
}

// contextFile resolves a COPY source inside the build context, as docker
// build does: an absolute path, a path that climbs out of root, or a
// symlink whose target lies outside it is refused, so a Dockerfile line can
// never copy a build-host file (a Modal token, an SSH key) into the image.
func contextFile(root, src string) (string, error) {
	if filepath.IsAbs(src) || strings.HasPrefix(src, "/") {
		return "", fmt.Errorf("modal image: COPY source %s must be a path inside the build context", src)
	}
	local := filepath.Join(root, filepath.FromSlash(src))
	if !within(root, local) {
		return "", fmt.Errorf("modal image: COPY source %s is outside the build context", src)
	}
	resolved, err := filepath.EvalSymlinks(local)
	if errors.Is(err, os.ErrNotExist) {
		return local, nil // reading it fails later with the path
	}
	if err != nil {
		return "", fmt.Errorf("modal image: COPY source %s: %w", src, err)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("modal image: build context: %w", err)
	}
	if !within(realRoot, resolved) {
		return "", fmt.Errorf("modal image: COPY source %s links outside the build context", src)
	}
	return resolved, nil
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// instructions joins continuation lines and drops comments.
func instructions(r io.Reader) ([]string, error) {
	var out []string
	var cur strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") || (line == "" && cur.Len() == 0) {
			continue
		}
		if s, ok := strings.CutSuffix(line, "\\"); ok {
			cur.WriteString(s)
			continue
		}
		cur.WriteString(line)
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, strings.TrimSpace(cur.String()))
	}
	return out, sc.Err()
}

// Tag is the content hash that names a build: the recipe and the bytes of
// every copied file, so any change to either publishes a new image.
func (r Recipe) Tag() (string, error) {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "base %s\n", r.Base)
	for _, c := range r.Commands {
		_, _ = fmt.Fprintf(h, "cmd %s\n", c)
	}
	keys := make([]string, 0, len(r.Env))
	for k := range r.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		_, _ = fmt.Fprintf(h, "env %s=%s\n", k, r.Env[k])
	}
	_, _ = fmt.Fprintf(h, "entrypoint %q\n", r.Entrypoint)
	for _, f := range r.Files {
		_, _ = fmt.Fprintf(h, "file %s %o\n", f.Remote, f.Mode)
		fh, err := os.Open(f.Local)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, fh)
		_ = fh.Close()
		if err != nil {
			return "", err
		}
	}
	return "v" + hex.EncodeToString(h.Sum(nil))[:20], nil
}

// Builder is the part of the Modal client the image build needs.
type Builder interface {
	// LookupImage returns the published image's ID, or "" when there is none.
	LookupImage(ctx context.Context, ref string) (string, error)
	// BuildBase builds base plus commands and returns the image ID.
	BuildBase(ctx context.Context, base string, commands []string) (string, error)
	// Assemble starts a build sandbox on image, copies the files in, snapshots
	// its filesystem without expiry and returns the new image ID.
	Assemble(ctx context.Context, image string, files []File) (string, error)
	// PublishImage names an image so sandboxes can use it by name.
	PublishImage(ctx context.Context, image, ref string) error
}

// BuildImage builds and publishes the recipe unless an image with the same
// content hash exists. It returns the published reference and image ID.
func BuildImage(ctx context.Context, b Builder, r Recipe, force bool) (ref, id string, built bool, err error) {
	tag, err := r.Tag()
	if err != nil {
		return "", "", false, err
	}
	ref = ImageName + ":" + tag
	if !force {
		if id, err = b.LookupImage(ctx, ref); err != nil || id != "" {
			return ref, id, false, err
		}
	}
	base, err := b.BuildBase(ctx, r.Base, r.Commands)
	if err != nil {
		return "", "", false, fmt.Errorf("modal image: base build: %w", err)
	}
	if id, err = b.Assemble(ctx, base, r.Files); err != nil {
		return "", "", false, fmt.Errorf("modal image: assemble: %w", err)
	}
	if err = b.PublishImage(ctx, id, ref); err != nil {
		return "", "", false, fmt.Errorf("modal image: publish: %w", err)
	}
	return ref, id, true, nil
}

// ImageEnv is the browser image's environment (the final stage's ENV), which
// the driver passes to every sandbox because a filesystem snapshot does not
// keep it. A test checks it against images/browser/Dockerfile.
var ImageEnv = map[string]string{"PATH": "/usr/lib/chromium:/usr/local/bin:/usr/bin:/bin"}
