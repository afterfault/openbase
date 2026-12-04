// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package stack starts and stops a local OpenBase with Docker Compose: the
// control plane, Postgres and the browser image (openbase up and down).
package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/safefile"

	"github.com/afterfault/openbase/deploy/compose"
	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/version"
)

// Settings are what a stack was started with. They are saved on the first
// openbase up and reused, so a re-run starts the same stack.
type Settings struct {
	Port         int    `json:"port"`
	SMTPPort     int    `json:"smtpPort"`
	Image        string `json:"image"`
	BrowserImage string `json:"browserImage"`
	APIKey       string `json:"apiKey"`
	// Version is the CLI release that last wrote the stack's compose file.
	Version string `json:"version,omitempty"`
	// CustomImage and CustomBrowserImage mark images the user chose with
	// --image or --browser-image; an upgrade keeps them.
	CustomImage        bool `json:"customImage,omitempty"`
	CustomBrowserImage bool `json:"customBrowserImage,omitempty"`
}

// Options select a stack and override its saved settings. Zero values keep
// the saved setting, or the default on the first run.
type Options struct {
	// Name tells stacks apart; "" is the default stack, "openbase".
	Name                string
	Port, SMTPPort      int
	Image, BrowserImage string
	// Volumes makes Down delete the stack's data too.
	Volumes bool
	// Docker is the docker binary; "" finds docker on PATH.
	Docker string
	Out    io.Writer
}

// Result is a started stack.
type Result struct {
	Name, Project, Network       string
	APIURL, DashboardURL, APIKey string
	AdminKey                     string
	Settings                     Settings
	Elapsed                      time.Duration
}

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// names returns the compose project and session network of a stack.
func names(name string) (stack, project, network string, err error) {
	if name == "" {
		name = "openbase"
	}
	if !validName.MatchString(name) {
		return "", "", "", errors.New("a stack name is 1 to 31 lowercase letters, digits and dashes")
	}
	project = "openbase-" + name
	if name == "openbase" {
		project = "openbase"
	}
	// The session network always carries the stack name, so the default
	// stack's network (and down, which removes what is on it) never meets
	// the openbase-sessions network of a compose stack started by hand.
	return name, project, "openbase-sessions-" + name, nil
}

const (
	imageRepo        = "ghcr.io/afterfault/openbase:"
	browserImageRepo = "ghcr.io/afterfault/openbase-browser:"
	upgradeHint      = "curl -fsSL https://github.com/afterfault/openbase/releases/latest/download/install.sh | sh"
)

// Defaults are the images a binary starts: its own release, or latest for a
// development build.
func Defaults() Settings {
	tag := "latest"
	if v := version.Version; strings.HasPrefix(v, "v") {
		tag = v
	}
	return Settings{Port: 8080, SMTPPort: 2525, Image: imageRepo + tag, BrowserImage: browserImageRepo + tag, Version: version.Version}
}

var semverRe = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

// newer reports whether release a is later than release b; false when either
// is not a release tag (a development build).
func newer(a, b string) bool {
	ma, mb := semverRe.FindStringSubmatch(a), semverRe.FindStringSubmatch(b)
	if ma == nil || mb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return x > y
		}
	}
	// A pre-release comes before its release.
	if (ma[4] == "") != (mb[4] == "") {
		return ma[4] == ""
	}
	return ma[4] > mb[4]
}

// ComposeFile is the embedded compose file without its build block, which
// needs a source checkout.
func ComposeFile() []byte {
	var out []string
	skip := false
	for line := range strings.SplitSeq(string(compose.File), "\n") {
		if line == "    build:" {
			skip = true
			continue
		}
		if skip && strings.HasPrefix(line, "      ") {
			continue
		}
		skip = false
		out = append(out, line)
	}
	return []byte(strings.Join(out, "\n"))
}

type runner struct {
	docker  string
	dir     string
	project string
	out     io.Writer
}

func (r runner) cmd(ctx context.Context, args ...string) *exec.Cmd {
	// r.docker came from Preflight: the docker the operator chose, or the
	// one on their PATH (exec.LookPath), made absolute. A zero Program runs
	// nothing.
	prog, _ := safeexec.Abs(r.docker)
	c := prog.Command(ctx, args...)
	c.Dir = r.dir
	return c
}

// output runs docker and returns its trimmed stdout; the error carries stderr.
func (r runner) output(ctx context.Context, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	c := r.cmd(ctx, args...)
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("docker %s: %s", strings.Join(args[:min(len(args), 2)], " "), msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// stream runs docker with its output shown to the user.
func (r runner) stream(ctx context.Context, args ...string) error {
	c := r.cmd(ctx, args...)
	c.Stdout, c.Stderr = r.out, r.out
	if err := c.Run(); err != nil {
		return fmt.Errorf("docker %s failed: %w", strings.Join(args[:min(len(args), 3)], " "), err)
	}
	return nil
}

func (r runner) compose(args ...string) []string {
	return append([]string{"compose", "--project-name", r.project, "--file", "docker-compose.yml", "--env-file", ".env"}, args...)
}

// Preflight checks that Docker and Compose v2 are installed and the daemon
// answers, and explains how to fix it when they are not.
func Preflight(ctx context.Context, docker string) (string, error) {
	if docker == "" {
		docker = "docker"
	}
	// The docker the operator chose (or "docker" on PATH); runner.cmd runs
	// it through safeexec.Abs, so it must resolve to an absolute path.
	path, err := exec.LookPath(docker)
	if err == nil && !filepath.IsAbs(path) {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return "", errors.New("docker is not installed. Install Docker Desktop (macOS, Windows), OrbStack or colima (macOS), " +
			"or Docker Engine (Linux: https://docs.docker.com/engine/install/), then run openbase up again")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r := runner{docker: path, out: io.Discard}
	if _, err := r.output(ctx, "info", "--format", "{{.ServerVersion}}"); err != nil {
		msg := strings.ToLower(err.Error())
		switch {
		case strings.Contains(msg, "permission denied"):
			return "", errors.New("docker is installed but this user may not use it (permission denied on the Docker socket). " +
				"On Linux add yourself to the docker group (sudo usermod -aG docker $USER, then log in again)")
		case ctx.Err() != nil:
			return "", errors.New("docker did not answer within 20 s. Check that Docker Desktop, OrbStack or colima has finished starting")
		default:
			return "", errors.New("docker is installed but not running. Start Docker Desktop or OrbStack, run colima start, " +
				"or on Linux sudo systemctl start docker; then run openbase up again")
		}
	}
	if _, err := r.output(ctx, "compose", "version", "--short"); err != nil {
		return "", errors.New("openbase up needs Docker Compose v2 (the docker compose plugin). Docker Desktop and OrbStack include it; " +
			"on Linux install docker-compose-plugin")
	}
	return path, nil
}

func dir(name string) (string, error) {
	home, err := config.Home()
	return filepath.Join(home, "stacks", name), err
}

func loadSettings(d string) (Settings, bool, error) {
	var s Settings
	b, err := os.ReadFile(filepath.Join(d, "stack.json")) //nolint:gosec // the user's own stack directory
	if errors.Is(err, fs.ErrNotExist) {
		return s, false, nil
	}
	if err != nil {
		return s, false, err
	}
	if err = json.Unmarshal(b, &s); err != nil || s.APIKey == "" {
		return s, false, fmt.Errorf("%s is not valid; remove the directory to start over", filepath.Join(d, "stack.json"))
	}
	return s, true, nil
}

func writePrivate(path string, data []byte) error { return safefile.WriteSecret(path, data) }

// env is the compose .env: everything a re-run needs to recreate the stack
// unchanged. The signing secret and admin key are generated in the data
// volume by the image's entrypoint and survive down and up. Two browsers wait
// ready in a warm pool, so a create seldom waits for a cold start; a shell
// variable of the same name overrides it (0 turns the pool off).
func env(s Settings, network string) []byte {
	var b strings.Builder
	for _, kv := range [][2]string{
		{"OPENBASE_IMAGE", s.Image}, {"OPENBASE_BROWSER_IMAGE", s.BrowserImage},
		{"OPENBASE_PORT", strconv.Itoa(s.Port)}, {"OPENBASE_SMTP_PORT", strconv.Itoa(s.SMTPPort)},
		{"OPENBASE_SESSION_NETWORK", network}, {"OPENBASE_BOOTSTRAP_API_KEY", s.APIKey},
		{"OPENBASE_WARM_POOL_SIZE", strconv.Itoa(warmPoolSize)},
	} {
		fmt.Fprintf(&b, "%s=%s\n", kv[0], kv[1])
	}
	return []byte(b.String())
}

// warmPoolSize is how many ready browsers a stack keeps.
const warmPoolSize = 2

func validImage(s string) error {
	if s == "" || strings.ContainsAny(s, " \t\n\r$\"'\\") {
		return fmt.Errorf("invalid image reference %q", s)
	}
	return nil
}

func validPort(p int) bool { return p > 0 && p < 65536 }

// upgrade moves a stack saved by another CLI release to this one: the
// compose file is this release's, so the images the user never chose follow
// it. A stack saved by a newer CLI is refused rather than run with an older
// compose file.
func upgrade(s Settings, out io.Writer) (Settings, error) {
	if s.Version == version.Version {
		return s, nil
	}
	if newer(s.Version, version.Version) {
		return s, fmt.Errorf("this stack was set up by openbase %s, which is newer than this CLI (%s). Upgrade the CLI: %s", s.Version, version.Version, upgradeHint)
	}
	from := s.Version
	if from == "" {
		from = "an earlier release"
	}
	def := Defaults()
	// Stacks saved before images were marked custom count an image as the
	// default when it comes from the release repository.
	legacy := s.Version == "" && !s.CustomImage && !s.CustomBrowserImage
	if !s.CustomImage && (!legacy || strings.HasPrefix(s.Image, imageRepo)) {
		s.Image = def.Image
	} else {
		s.CustomImage = true
	}
	if !s.CustomBrowserImage && (!legacy || strings.HasPrefix(s.BrowserImage, browserImageRepo)) {
		s.BrowserImage = def.BrowserImage
	} else {
		s.CustomBrowserImage = true
	}
	_, _ = fmt.Fprintf(out, "This stack was set up by openbase %s; moving it to %s (images %s, %s).\n", from, version.Version, s.Image, s.BrowserImage)
	s.Version = version.Version
	return s, nil
}

func (o Options) settings(saved Settings, ok bool) (Settings, error) {
	s := saved
	if !ok {
		s = Defaults()
	} else {
		var err error
		if s, err = upgrade(s, o.Out); err != nil {
			return s, err
		}
	}
	if o.Port != 0 {
		s.Port = o.Port
	}
	if o.SMTPPort != 0 {
		s.SMTPPort = o.SMTPPort
	}
	if o.Image != "" {
		s.Image, s.CustomImage = o.Image, true
	}
	if o.BrowserImage != "" {
		s.BrowserImage, s.CustomBrowserImage = o.BrowserImage, true
	}
	if !validPort(s.Port) || !validPort(s.SMTPPort) || s.Port == s.SMTPPort {
		return s, errors.New("ports must be two different numbers between 1 and 65535")
	}
	for _, img := range []string{s.Image, s.BrowserImage} {
		if err := validImage(img); err != nil {
			return s, err
		}
	}
	if s.APIKey == "" {
		key, err := auth.NewAPIKey()
		if err != nil {
			return s, err
		}
		s.APIKey = key
	}
	return s, nil
}

func free(port int) bool {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// Up starts the stack, or leaves it running when it already is, and saves the
// API URL and key as the CLI's credentials.
func Up(ctx context.Context, o Options) (Result, error) {
	start := time.Now()
	if o.Out == nil {
		o.Out = io.Discard
	}
	name, project, network, err := names(o.Name)
	if err != nil {
		return Result{}, err
	}
	docker, err := Preflight(ctx, o.Docker)
	if err != nil {
		return Result{}, err
	}
	d, err := dir(name)
	if err != nil {
		return Result{}, err
	}
	if err = os.MkdirAll(d, 0o700); err != nil {
		return Result{}, err
	}
	saved, ok, err := loadSettings(d)
	if err != nil {
		return Result{}, err
	}
	s, err := o.settings(saved, ok)
	if err != nil {
		return Result{}, err
	}
	r := runner{docker: docker, dir: d, project: project, out: o.Out}
	running, _ := r.output(ctx, r.compose("ps", "--quiet", "--status", "running", "openbase")...)
	// A running stack holds its own ports; only new ones must be free.
	for _, p := range []int{s.Port, s.SMTPPort} {
		own := running != "" && (!ok || p == saved.Port || p == saved.SMTPPort)
		if !own && !free(p) {
			return Result{}, fmt.Errorf("port %d on 127.0.0.1 is in use; pass --port and --smtp-port to pick free ones", p)
		}
	}
	data, err := json.MarshalIndent(s, "", "  ") // #nosec G117 -- stack.json is 0600 in the user's own directory
	if err != nil {
		return Result{}, err
	}
	for _, f := range []struct {
		name string
		data []byte
	}{{"docker-compose.yml", ComposeFile()}, {".env", env(s, network)}, {"stack.json", append(data, '\n')}} {
		if err = writePrivate(filepath.Join(d, f.name), f.data); err != nil {
			return Result{}, err
		}
	}
	if err = writeSearXNGSettings(d); err != nil {
		return Result{}, err
	}
	// The control plane pulls the browser image before it listens; pulling
	// here shows progress and fails early with a clear message.
	if err = r.pullImages(ctx, s.Image, s.BrowserImage); err != nil {
		return Result{}, err
	}
	if err = r.stream(ctx, r.compose("up", "--detach", "--wait", "--wait-timeout", "180", "--remove-orphans")...); err != nil {
		logs, _ := r.output(ctx, r.compose("logs", "--no-color", "--tail", "30", "openbase")...)
		return Result{}, fmt.Errorf("%w\nlast control plane logs:\n%s", err, logs)
	}
	res := Result{Name: name, Project: project, Network: network, Settings: s, APIKey: s.APIKey,
		APIURL: "http://127.0.0.1:" + strconv.Itoa(s.Port)}
	res.DashboardURL = res.APIURL + "/dashboard/"
	if res.AdminKey, err = r.output(ctx, r.compose("exec", "-T", "openbase", "cat", "/var/lib/openbase/admin-key")...); err != nil {
		res.AdminKey = ""
	}
	if err = check(ctx, res.APIURL, s.APIKey); err != nil {
		return res, err
	}
	if err = config.SaveCredentials(config.Credentials{URL: res.APIURL, APIKey: s.APIKey}); err != nil {
		return res, fmt.Errorf("the stack is up but its credentials could not be saved: %w", err)
	}
	res.Elapsed = time.Since(start)
	return res, nil
}

// dockerArch is an architecture name as Docker reports it (amd64, arm64).
var dockerArch = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

// pullImages pulls each image the daemon does not have for its own
// architecture. The images are published for linux/amd64 and linux/arm64 and
// docker pull takes the daemon's, so on Apple Silicon (Docker Desktop,
// OrbStack, colima) or a Graviton host they run natively. A copy already
// present for another architecture (pulled when only an amd64 build existed,
// and run under emulation) is pulled again for the daemon's; when the
// registry has no build for it, that copy is kept.
func (r runner) pullImages(ctx context.Context, images ...string) error {
	arch, err := r.output(ctx, "version", "--format", "{{.Server.Arch}}")
	if err != nil || !dockerArch.MatchString(arch) {
		arch = "" // unknown: any local copy will do
	}
	for _, img := range images {
		have, err := r.output(ctx, "image", "inspect", "--format", "{{.Architecture}}", img)
		if err != nil {
			_, _ = fmt.Fprintf(r.out, "Pulling %s\n", img)
			if err := r.stream(ctx, "pull", img); err != nil {
				return fmt.Errorf("could not pull %s: %w", img, err)
			}
			continue
		}
		if arch == "" || have == arch {
			continue
		}
		_, _ = fmt.Fprintf(r.out, "Pulling %s for linux/%s (the local copy is for %q)\n", img, arch, have)
		if err := r.stream(ctx, "pull", "--platform", "linux/"+arch, img); err != nil {
			_, _ = fmt.Fprintf(r.out, "No linux/%s build of %s; keeping the local copy, which Docker runs under emulation\n", arch, img)
		}
	}
	return nil
}

// writeSearXNGSettings writes the settings the compose file's searxng
// service mounts from ./searxng. SearXNG reads them as its own user inside
// the container, so the folder and file are readable by all; they hold no
// secret (SearXNG's secret comes from its environment).
func writeSearXNGSettings(d string) error {
	sd := filepath.Join(d, "searxng")
	if err := os.MkdirAll(sd, 0o755); err != nil { //nolint:gosec // read by the container's searxng user; no secret
		return err
	}
	if err := os.Chmod(sd, 0o755); err != nil { //nolint:gosec // MkdirAll applies the umask; as above
		return err
	}
	return safefile.WriteAtomic(filepath.Join(sd, "settings.yml"), compose.SearXNGSettings, 0o644)
}

// check waits until the API accepts the key.
func check(ctx context.Context, base, key string) error {
	deadline := time.Now().Add(60 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/projects", nil)
		if err != nil {
			return err
		}
		req.Header.Set("X-BB-API-Key", key)
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode == 200 {
				return nil
			}
			last = fmt.Errorf("GET /v1/projects: HTTP %d", res.StatusCode)
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("the control plane did not accept its API key: %w", last)
}

// Down stops the stack. Sessions and job containers it started are removed;
// Postgres, saved contexts and settings stay unless Volumes is set.
func Down(ctx context.Context, o Options) error {
	if o.Out == nil {
		o.Out = io.Discard
	}
	name, project, network, err := names(o.Name)
	if err != nil {
		return err
	}
	docker, err := Preflight(ctx, o.Docker)
	if err != nil {
		return err
	}
	d, err := dir(name)
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(d, "docker-compose.yml")); err != nil {
		return fmt.Errorf("no stack named %s was started on this machine (%s)", name, d)
	}
	r := runner{docker: docker, dir: d, project: project, out: o.Out}
	// Stop the control plane first so it cannot start new sessions, then
	// remove what it started on the stack's session network.
	if err = r.stream(ctx, r.compose("stop", "--timeout", "20", "openbase")...); err != nil {
		return err
	}
	ids, err := r.output(ctx, "ps", "--all", "--quiet", "--filter", "label=openbase.network="+network)
	if err != nil {
		return err
	}
	if f := strings.Fields(ids); len(f) > 0 {
		if _, err = r.output(ctx, append([]string{"rm", "--force", "--volumes"}, f...)...); err != nil {
			return err
		}
	}
	args := []string{"down", "--remove-orphans"}
	if o.Volumes {
		args = append(args, "--volumes")
	}
	if err = r.stream(ctx, r.compose(args...)...); err != nil {
		return err
	}
	// Each session ran on a network of its own, which the control plane
	// removes as the session ends; these are the ones it left.
	nets, err := r.output(ctx, "network", "ls", "--quiet", "--filter", "label=openbase.network="+network)
	if err != nil {
		return err
	}
	if f := strings.Fields(nets); len(f) > 0 {
		if _, err = r.output(ctx, append([]string{"network", "rm"}, f...)...); err != nil {
			return err
		}
	}
	if o.Volumes {
		vols, err := r.output(ctx, "volume", "ls", "--quiet", "--filter", "label=openbase.network="+network)
		if err != nil {
			return err
		}
		if f := strings.Fields(vols); len(f) > 0 {
			if _, err = r.output(ctx, append([]string{"volume", "rm", "--force"}, f...)...); err != nil {
				return err
			}
		}
		// The next up starts from scratch with a new key.
		if err = os.Remove(filepath.Join(d, "stack.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
