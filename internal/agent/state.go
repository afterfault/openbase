// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/safefile"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
)

const (
	uploadDir     = "/tmp/.uploads"
	profileLimit  = 2 << 30
	profileFiles  = 100000
	uploadLimit   = 2 << 30
	downloadsName = "downloads"
)

// state holds what the state endpoints share with the supervisor.
type state struct {
	// orphaned: the watchdog stopped the sandbox because its session is
	// gone or the control plane stopped answering.
	orphaned  atomic.Bool
	cfg       config.Agent
	work      string
	profile   string
	downloads string
	chrome    atomic.Pointer[child]
	exporting atomic.Bool
	scan      sync.Mutex
	sent      map[string]stamp
	log       *slog.Logger
	egress    *egress
	recorder  atomic.Pointer[recorder]
	reported  atomic.Pointer[string] // last usage report body sent
	tunnels   *tunnels
	// onDownloadLimit runs when the control plane refuses a download because
	// the session reached its download caps.
	onDownloadLimit func()
	// ident replaces cfg's identity once a pooled agent is claimed.
	ident atomic.Pointer[identity]
	// violations reports refused destinations; nil without the egress proxy.
	violations *violations
	// navLost is signalled when navigation enforcement stops; the session ends.
	navLost chan struct{}
	refused map[string]bool // downloads already reported as refused
	// pinned is the session's resource map, nil without one.
	pinned atomic.Pointer[pinned]
	// timer measures client commands when wire timing is on.
	timer atomic.Pointer[cdpTimer]
	// methods keeps recent CDP method names for crash reports.
	methods methodRing
	// began is when the session's browser began serving it (Unix nanoseconds):
	// Chromium's start, or the claim for a pooled sandbox. browserVersion is
	// its product string; oomBase the cgroup's OOM-kill count before the
	// session began.
	began          atomic.Int64
	browserVersion atomic.Pointer[string]
	oomBase        atomic.Int64
	// safe holds state-changing requests in safe-action mode; nil otherwise.
	safe atomic.Pointer[safeHold]
	// challenges detects CAPTCHAs and bot challenges (challenge.go).
	challenges atomic.Pointer[challenges]
}

type stamp struct {
	size int64
	mod  time.Time
}

func newState(cfg config.Agent, work string) *state {
	return &state{cfg: cfg, work: work, profile: filepath.Join(work, "profile"),
		downloads: filepath.Join(work, downloadsName), sent: map[string]stamp{}, refused: map[string]bool{}, log: slog.New(slog.DiscardHandler)}
}

// controlURL accepts only URLs on the control plane the agent was configured with.
func (st *state) controlURL(raw string) (string, error) {
	u, err := st.cfg.Control.Parse(raw)
	if err != nil || raw == "" || u.Scheme != st.cfg.Control.Scheme || !strings.EqualFold(u.Host, st.cfg.Control.Host) || u.User != nil {
		return "", errors.New("state URL must belong to the control plane")
	}
	return u.String(), nil
}

// restoreProfile unpacks a saved profile into the empty profile directory.
func (st *state) restoreProfile(ctx context.Context) error {
	if err := os.MkdirAll(st.profile, 0700); err != nil {
		return err
	}
	ref := st.cfg.Browser.Context
	// No archive: a context whose only state is a cookie checkpoint, taken
	// before a session that never saved cleanly was killed.
	if ref == nil || ref.ArchiveURL == "" {
		return nil
	}
	target, err := st.controlURL(ref.ArchiveURL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("context download failed")
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("context download returned HTTP %d", resp.StatusCode)
	}
	return untar(resp.Body, st.profile)
}

func untar(src io.Reader, dest string) error {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	tr := tar.NewReader(src)
	var total int64
	for n := 0; ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil || n >= profileFiles {
			return errors.New("invalid or oversized context archive")
		}
		name := strings.TrimSuffix(h.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00") {
			return errors.New("unsafe context archive entry")
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0700); err != nil {
				return err
			}
		case tar.TypeReg:
			if h.Size < 0 || h.Size > profileLimit-total {
				return errors.New("context archive exceeds the size limit")
			}
			total += h.Size
			if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
				return err
			}
			w, err := root.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, copyErr := io.CopyN(w, tr, h.Size)
			if err := errors.Join(copyErr, w.Close()); err != nil {
				return err
			}
		default:
			// Links and devices are never part of a saved profile.
		}
	}
}

// keepTop and keepDefault are the profile entries a saved context stores: a
// keep-list, so files a new Chromium adds (component downloads, models,
// shader caches) are left out until they are named here. Everything else is
// rebuilt on launch. Directories keep their contents, minus skipProfile.
var (
	keepTop     = set("Local State", "First Run", "Default", sessionCookies)
	keepDefault = set(
		// Cookies: the profile root on Linux (Chromium 156), Network/ on
		// other platforms. Network state: HSTS, network hints, trust
		// tokens, reporting and NEL.
		"Network", "Cookies", "Cookies-journal", "TransportSecurity", "Network Persistent State",
		"Trust Tokens", "Trust Tokens-journal", "Reporting and NEL", "Reporting and NEL-journal",
		// Site storage.
		"Local Storage", "Session Storage", "IndexedDB", "WebStorage", "Service Worker", "File System", "databases",
		"shared_proto_db", "Local Extension Settings", "Sync Extension Settings", "Extension State",
		// Settings, saved logins and form data, history and the open tabs.
		"Preferences", "Secure Preferences", "Login Data", "Login Data-journal",
		"Login Data For Account", "Login Data For Account-journal", "Web Data", "Web Data-journal",
		"History", "History-journal", "Favicons", "Favicons-journal", "Sessions", "Sessions_Encrypted", "Bookmarks",
	)
)

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// keepProfile reports whether rel, relative to the user-data-dir, is on the
// keep-list (or inside a kept directory).
func keepProfile(rel string) bool {
	top, rest, nested := strings.Cut(rel, "/")
	if !keepTop[top] {
		return false
	}
	if top != "Default" || !nested {
		return true
	}
	first, _, _ := strings.Cut(rest, "/")
	return keepDefault[first]
}

// skipProfile names profile entries that are caches, locks or per-process
// state. They are rebuilt on launch and would only bloat the saved context.
// ScriptCache is not one of them: it holds the scripts of the registered
// service workers, and a registration restored without its script has no
// worker until Chromium drops it, a session later.
func skipProfile(rel string, d fs.DirEntry) bool {
	base := d.Name()
	switch {
	case strings.HasPrefix(base, "Singleton"), base == "DevToolsActivePort", base == "lockfile", base == "LOCK":
		return true
	case d.IsDir() && base != "ScriptCache" && (strings.HasSuffix(base, "Cache") || base == "Crashpad" || base == "BrowserMetrics" ||
		base == "component_crx_cache" || base == "CacheStorage" || base == "Safe Browsing"):
		return true
	}
	return rel == "Default/Preferences.bak"
}

func writeProfile(w io.Writer, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // read-only directory handle
	tw := tar.NewWriter(w)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // A file Chromium removed during shutdown.
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !keepProfile(rel) || skipProfile(rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: rel + "/", Mode: 0700})
		}
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := root.Open(rel)
		if err != nil {
			return nil
		}
		defer f.Close() //nolint:errcheck // read-only
		info, err := f.Stat()
		if err != nil {
			return nil
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: 0600, Size: info.Size(), ModTime: info.ModTime()}); err != nil {
			return err
		}
		_, err = io.CopyN(tw, f, info.Size())
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// preferences merges the settings OpenBase owns into the profile's Preferences,
// keeping everything a restored profile already holds.
func (st *state) preferences(locale string) error {
	def := filepath.Join(st.profile, "Default")
	if err := os.MkdirAll(def, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(st.downloads, 0700); err != nil {
		return err
	}
	file := filepath.Join(def, "Preferences")
	prefs := map[string]any{}
	if b, err := os.ReadFile(file); err == nil { // #nosec G304 -- the agent's own profile.
		if json.Unmarshal(b, &prefs) != nil || prefs == nil {
			prefs = map[string]any{}
		}
	}
	section := func(name string) map[string]any {
		m, ok := prefs[name].(map[string]any)
		if !ok {
			m = map[string]any{}
			prefs[name] = m
		}
		return m
	}
	dl := section("download")
	dl["default_directory"], dl["prompt_for_download"], dl["directory_upgrade"] = st.downloads, false, true
	section("savefile")["default_directory"] = st.downloads
	if locale != "" {
		intl := section("intl")
		intl["accept_languages"], intl["selected_languages"] = locale, locale
	}
	b, err := json.Marshal(prefs)
	if err != nil {
		return err
	}
	return safefile.WriteSecret(file, b)
}

// installCertificates trusts the session's CA certificates in Chromium's NSS
// database under HOME.
func (st *state) installCertificates(ctx context.Context, env []string) error {
	pems := st.cfg.Browser.CACertificates
	if len(pems) == 0 {
		return nil
	}
	db := filepath.Join(st.work, ".pki", "nssdb")
	if err := os.MkdirAll(db, 0700); err != nil {
		return err
	}
	certutil := func(args ...string) error {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		bin, err := safeexec.Abs("/usr/bin/certutil")
		if err != nil {
			return err
		}
		cmd := bin.Command(ctx, append([]string{"-d", "sql:" + db}, args...)...) // agent-owned paths
		cmd.Env = env
		return cmd.Run()
	}
	if err := certutil("-N", "--empty-password"); err != nil {
		return err
	}
	for i, pem := range pems {
		file := filepath.Join(st.work, "ca-"+strconv.Itoa(i)+".pem")
		if err := safefile.WriteSecret(file, []byte(pem)); err != nil {
			return err
		}
		if err := certutil("-A", "-t", "C,,", "-n", "openbase-ca-"+strconv.Itoa(i), "-i", file); err != nil {
			return err
		}
	}
	return nil
}

// collect pushes finished downloads that are new or changed since the last scan.
func (st *state) collect(ctx context.Context) error {
	st.scan.Lock()
	defer st.scan.Unlock()
	entries, err := os.ReadDir(st.downloads)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failed error
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasSuffix(name, ".crdownload") || strings.HasPrefix(name, ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if rule := st.downloadRefused(info.Size()); rule != "" {
			// Chromium was told to deny or cancel it; a file that still
			// appears (a client changed the download behavior) is deleted
			// rather than collected.
			_ = os.Remove(filepath.Join(st.downloads, name))
			if !st.refused[name] {
				st.refused[name] = true
				st.violations.add(contract.NavigationViolation{At: time.Now().UTC(), Kind: contract.ViolationDownload, Source: contract.SourceDownload, Target: name, Rule: rule})
			}
			continue
		}
		s := stamp{info.Size(), info.ModTime()}
		if st.sent[name] == s {
			continue
		}
		if err := st.push(ctx, name, info.Size()); err != nil {
			var refused downloadRefused
			if !errors.As(err, &refused) {
				failed = err
				continue
			}
			// The control plane will not take this file; retrying it every scan
			// would only resend it. At the session caps, stop new downloads too.
			st.log.Warn("download refused by the control plane", "status", int(refused))
			if refused == http.StatusTooManyRequests && st.onDownloadLimit != nil {
				st.onDownloadLimit()
			}
		}
		st.sent[name] = s
	}
	return failed
}

// downloadRefused names the policy rule a finished download breaks, if any.
func (st *state) downloadRefused(size int64) string {
	if st.egress == nil {
		return ""
	}
	p := st.egress.rules.Load().policy
	switch {
	case p.BlockDownloads():
		return "downloads"
	case p.MaxDownloadBytes() > 0 && size > p.MaxDownloadBytes():
		return "maxDownloadBytes"
	}
	return ""
}

func (st *state) push(ctx context.Context, name string, size int64) error {
	f, err := os.Open(filepath.Join(st.downloads, name)) // #nosec G304 -- entry of the agent's download directory.
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only
	target, err := st.controlURL("/internal/v1/sessions/" + url.PathEscape(st.who().ID) + "/downloads?filename=" + url.QueryEscape(name))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, f)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("download upload failed")
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests:
		return downloadRefused(resp.StatusCode)
	default:
		return fmt.Errorf("download upload returned HTTP %d", resp.StatusCode)
	}
}

// downloadRefused is a permanent refusal: 413 for a file over the per-file cap,
// 429 once the session has reached its download count or total-size cap.
type downloadRefused int

func (d downloadRefused) Error() string { return fmt.Sprintf("download refused with HTTP %d", int(d)) }

func (st *state) watch(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			_ = st.collect(ctx)
		}
	}
}

// serve handles the state endpoints; it reports whether the request was one.
func (s *api) serveState(w http.ResponseWriter, r *http.Request, path string) bool {
	st := s.state
	switch {
	case path == contract.AgentPathFlushDownloads:
		if r.Method != http.MethodPost {
			wsrelay.HTTPError(w, 405, "POST required")
		} else if err := errors.Join(st.collect(r.Context()), st.sendUsage(r.Context()), st.flushRecorder(r.Context()), st.violations.flush(r.Context()), st.safe.Load().flush(r.Context())); err != nil {
			wsrelay.HTTPError(w, 502, "Some downloads were not collected")
		} else {
			w.WriteHeader(200)
		}
	case strings.HasPrefix(path, contract.AgentPathUploads):
		if r.Method != http.MethodPut {
			wsrelay.HTTPError(w, 405, "PUT required")
			return true
		}
		name, err := url.PathUnescape(strings.TrimPrefix(path, contract.AgentPathUploads))
		if err != nil || name == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsAny(name, "/\x00") {
			wsrelay.HTTPError(w, 400, "Invalid file name")
			return true
		}
		if err := saveUpload(http.MaxBytesReader(w, r.Body, uploadLimit), name); err != nil {
			wsrelay.HTTPError(w, 500, "Upload could not be stored")
			return true
		}
		w.WriteHeader(200)
	case strings.HasPrefix(path, contract.AgentPathTunnels) && st.tunnels != nil:
		st.tunnels.serve(w, r, strings.TrimPrefix(path, contract.AgentPathTunnels))
	case path == contract.AgentPathProfile:
		if r.Method != http.MethodGet {
			wsrelay.HTTPError(w, 405, "GET required")
			return true
		}
		s.exportProfile(w, r)
	default:
		return false
	}
	return true
}

func saveUpload(body io.Reader, name string) error {
	if err := os.MkdirAll(uploadDir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(uploadDir, ".part-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	_, err = io.Copy(tmp, body)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	root, err := os.OpenRoot(uploadDir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck // directory handle
	return root.Rename(filepath.Base(tmp.Name()), name)
}

// exportProfile closes Chromium so it flushes cookies and storage, then streams
// the profile. The session ends after this, so the browser stays closed.
func (s *api) exportProfile(w http.ResponseWriter, r *http.Request) {
	st := s.state
	chrome := st.chrome.Load()
	v := s.ready.Load()
	if chrome == nil || v == nil {
		wsrelay.HTTPError(w, 503, "Chromium unavailable")
		return
	}
	st.exporting.Store(true)
	if err := saveSessionCookies(v.Endpoint, st.profile); err != nil {
		st.log.Warn("session cookies were not saved with the context")
	}
	closeBrowser(v.Endpoint)
	select {
	case <-chrome.done:
	case <-time.After(15 * time.Second):
		chrome.stop()
	case <-r.Context().Done():
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	_ = writeProfile(w, st.profile)
}

// usageReport is what the agent tells the control plane about bandwidth:
// upstream proxy bytes (metered), every egress byte, and what the diet
// refused.
type usageReport struct {
	ProxyBytes  int64       `json:"proxyBytes"`
	EgressBytes int64       `json:"egressBytes"`
	Diet        *dietReport `json:"diet,omitempty"`
}

type dietReport struct {
	Mode         string           `json:"mode"`
	Blocked      map[string]int64 `json:"blocked"`
	AbortedBytes int64            `json:"abortedBytes"`
	Passthrough  int64            `json:"passthrough"`
}

func (e *egress) usage() usageReport {
	u := usageReport{ProxyBytes: e.bytes.Load(), EgressBytes: e.all.Load()}
	blocked, aborted := e.dietStats.snapshot()
	if mode := e.rules.Load().diet; mode != "" || len(blocked) > 0 {
		u.Diet = &dietReport{Mode: mode, Blocked: blocked, AbortedBytes: aborted, Passthrough: e.dietStats.passed.Load()}
	}
	return u
}

// sendUsage reports the session's bandwidth when it changed.
func (st *state) sendUsage(ctx context.Context) error {
	if st.egress == nil {
		return nil
	}
	usage := st.cfg.Browser.Egress.UsageURL
	if p := st.ident.Load(); p != nil {
		usage = p.UsageURL
	}
	if usage == "" {
		return nil
	}
	raw, err := json.Marshal(st.egress.usage())
	if err != nil {
		return err
	}
	body := string(raw)
	if last := st.reported.Load(); last != nil && *last == body {
		return nil
	}
	target, err := st.controlURL(usage)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+st.who().Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := wsrelay.PrivateHTTP.Do(req)
	if err != nil {
		return errors.New("usage report failed")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("usage report returned HTTP %d", resp.StatusCode)
	}
	st.reported.Store(&body)
	return nil
}

func (st *state) reportUsage(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			_ = st.sendUsage(ctx)
		}
	}
}

func (st *state) flushRecorder(ctx context.Context) error {
	if rec := st.recorder.Load(); rec != nil {
		return rec.flush(ctx)
	}
	return nil
}
