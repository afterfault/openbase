// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/gateway/wsrelay"
	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/passkey"
	"github.com/afterfault/openbase/internal/resmap"
	"github.com/coder/websocket"
)

type child struct {
	cmd  *exec.Cmd
	done chan struct{}
	// state is the process's exit status, set before done closes.
	state atomic.Pointer[os.ProcessState]
}

func start(env []string, dir, binary string, args ...string) (*child, error) {
	// Both executable paths are image-owned constants. No session input is a
	// command. A bare name ("chromium") is found on the image's PATH, as
	// exec.Command did before.
	path, err := exec.LookPath(binary)
	if err != nil {
		return nil, err
	}
	prog, err := safeexec.Abs(path)
	if err != nil {
		return nil, err
	}
	// Background: supervised with a CDP close and bounded signal escalation,
	// not a context.
	cmd := prog.Command(context.Background(), args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &child{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		p.state.Store(cmd.ProcessState)
		close(p.done)
	}()
	return p, nil
}

func (p *child) stop() {
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		// Terminate the process group, including children stuck in shutdown.
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.done
	}
}

func childEnv(cfg config.Agent, dir string) []string {
	locale := cfg.Browser.Locale
	if locale == "" {
		locale = "en-US"
	}
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "XDG_RUNTIME_DIR=" + dir, "DISPLAY=:99",
		"LANG=" + strings.ReplaceAll(locale, "-", "_") + ".UTF-8", "LANGUAGE=" + locale}
	if cfg.Browser.Timezone != "" {
		env = append(env, "TZ="+cfg.Browser.Timezone)
	}
	return append(env, stealthEnv(cfg.Browser)...)
}

// replaceEnv is env with each variable set in with replaced by with's value
// (and added when env lacks it).
func replaceEnv(env, with []string) []string {
	if len(with) == 0 {
		return env
	}
	out := slices.Clone(env)
	for _, kv := range with {
		name, _, _ := strings.Cut(kv, "=")
		i := slices.IndexFunc(out, func(e string) bool { return strings.HasPrefix(e, name+"=") })
		if i >= 0 {
			out[i] = kv
		} else {
			out = append(out, kv)
		}
	}
	return out
}

func flags(cfg config.Agent, profile string, ext []string, extra ...string) []string {
	v := cfg.Browser.Viewport
	args := []string{"--remote-debugging-address=127.0.0.1", "--remote-debugging-port=9222",
		"--user-data-dir=" + profile, "--window-size=" + fmt.Sprintf("%d,%d", v.Width, v.Height),
		"--no-first-run", "--no-default-browser-check", "--disable-sync", "--disable-background-networking", "--disable-component-update",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp"}
	if !cfg.Browser.DisableSoftwareWebGL {
		// Containers have no GPU; without this Chromium refuses its SwiftShader
		// fallback and pages get no WebGL context at all. It exposes SwiftShader's
		// shader compiler to pages (docs/browser-image.md, "Sandbox boundary").
		args = append(args, "--enable-unsafe-swiftshader")
	}
	if cfg.Browser.Headless {
		args = append(args, "--headless=new")
	}
	if cfg.Browser.Stealth != nil {
		args = append(args, stealthFlags...)
	} else if cfg.Browser.WebMCP {
		// document.modelContext on every page (docs/webmcp.md). Stealth
		// sessions leave it off: Chrome exposes it only to origins in its
		// origin trial, so on any other page it would set them apart.
		args = append(args, webmcpFlag)
	}
	if cfg.Browser.Locale != "" {
		args = append(args, "--lang="+cfg.Browser.Locale)
	}
	if cfg.Browser.UserAgent != "" {
		args = append(args, "--user-agent="+cfg.Browser.UserAgent)
	}
	if len(ext) > 0 {
		paths := strings.Join(ext, ",")
		args = append(args, "--load-extension="+paths, "--disable-extensions-except="+paths)
	}
	args = append(args, extra...)
	return append(args, "about:blank")
}

// waitFor polls probe until it succeeds, the process exits or ctx ends. The
// interval starts at 5 ms and doubles to 75 ms: the display and Chromium are
// usually ready within a few hundred milliseconds, and each probe is a local
// stat or loopback request, so a fixed 75 ms tick only added latency.
func waitFor(ctx context.Context, process <-chan struct{}, probe func() bool) bool {
	interval := 5 * time.Millisecond
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		if probe() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-process:
			return false
		case <-timer.C:
		}
		interval = min(2*interval, 75*time.Millisecond)
		timer.Reset(interval)
	}
}

// Run owns the listener, child processes, and private session directory until exit.
func Run(ctx context.Context, cfg config.Agent, logger *slog.Logger) int {
	// First, before any child process exists (coredump.go).
	if err := disableCoreDumps(); err != nil {
		logger.Error("cannot turn off core dumps", "error", err.Error())
		return contract.AgentExitBrowserStart
	}
	if cfg.Browser.Firewall {
		if err := waitFirewall(ctx, contract.FirewallMarker, 30*time.Second); err != nil {
			logger.Error("sandbox firewall unavailable", "error", err.Error())
			return contract.AgentExitBrowserStart
		}
	}
	work, err := os.MkdirTemp("/tmp", "openbase-")
	if err != nil {
		logger.Error("cannot create session directory")
		return contract.AgentExitBrowserStart
	}
	defer os.RemoveAll(work) //nolint:errcheck // ephemeral container storage
	session, cancel := context.WithCancel(ctx)
	defer cancel()
	api := &api{id: cfg.ID, auth: sha256.Sum256([]byte("Bearer " + cfg.Token)), state: newState(cfg, work), started: make(chan struct{}), warmCDPReq: make(chan string, 1)}
	go api.warmCDPLoop(session)
	api.touchCDP()
	if cfg.Browser.Warm {
		api.warm = &warmSlot{launch: cfg.Browser, ctx: session}
	}
	api.state.log = logger
	api.state.navLost = make(chan struct{}, 1)
	api.state.tunnels = newTunnels(session, cfg, logger)
	defer api.state.tunnels.close()
	api.downloads = newDownloadGuard(api.state.downloads, logger)
	api.state.onDownloadLimit = api.downloads.limit
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", ":"+strconv.Itoa(contract.AgentPort)) //nolint:gosec // private container listener, per-request bearer authentication
	if err != nil {
		logger.Error("agent listener unavailable")
		return contract.AgentExitBrowserStart
	}
	server := &http.Server{Handler: api, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return session }}
	serverDone := make(chan struct{})
	go func() { _ = server.Serve(ln); close(serverDone); cancel() }()
	defer func() { cancel(); _ = server.Close(); <-serverDone }()
	var extra []string
	if sc := cfg.Browser.SelfConnect; sc != nil {
		plan, err := planSelfConnect(sc)
		switch {
		case err == nil:
			api.self = plan
			defer plan.serve(session, api, logger)()
			extra = plan.flags
		case errors.Is(err, errSelfConnectUnsupported):
			logger.Warn("connect URL host cannot be served inside the session; in-browser clients of it will fail")
		default:
			logger.Error("invalid self-connect settings")
			return contract.AgentExitConfigInvalid
		}
	}
	if eg := cfg.Browser.Egress; eg != nil {
		proxy, err := newEgress(eg)
		if err != nil {
			logger.Error("invalid egress settings")
			return contract.AgentExitConfigInvalid
		}
		proxy.loopback = api.state.tunnels.active
		proxy.exitUp = exitUpstream{api.state.tunnels}
		api.state.violations = newViolations(api.state, eg.ViolationsURL)
		proxy.report = api.state.violations.add
		if obs := cfg.Browser.Observe; obs != nil && obs.ResourceMap != nil && obs.ResourceMap.Mode == resmap.ModeStrict {
			// Strict: no socket leaves the sandbox, from Chromium's first
			// moment (preconnects, WebSockets, pages opened before the
			// interceptor attached); the map answers in the browser.
			proxy.offline.Store(true)
			proxy.onOffline = func(addr string) { api.state.pinned.Load().socket(addr) }
		}
		go api.state.violations.run(session)
		more, err := startEgress(session, cfg.Browser, proxy, logger)
		if err != nil {
			logger.Error("egress proxy unavailable")
			return contract.AgentExitBrowserStart
		}
		extra = append(extra, more...)
		api.state.egress = proxy
		go api.state.reportUsage(session)
	}
	if path := cfg.Browser.FunctionSocket; path != "" {
		defer serveFunction(session, path, api, logger)()
	}
	go api.state.watchdog(session, cancel, logger)
	code := supervise(session, cancel, cfg, work, api, logger, mergeSPKIPins(extra))
	switch {
	case ctx.Err() != nil:
		code = contract.AgentExitOK
	case api.state.orphaned.Load():
		code = contract.AgentExitOrphaned
	}
	logger.Info("session agent stopped", "exitCode", code)
	return code
}

func supervise(ctx context.Context, closeClients context.CancelFunc, cfg config.Agent, work string, api *api, logger *slog.Logger, extra []string) int {
	began := time.Now()
	var children []*child
	defer func() {
		closeClients()
		var stopped sync.WaitGroup
		for _, p := range children {
			stopped.Go(p.stop)
		}
		stopped.Wait()
	}()
	binary, err := browserBinary(os.Getenv(contract.EnvBrowserFlavor), &cfg.Browser)
	if err != nil {
		logger.Error("session cannot run on this browser image", "error", err.Error())
		return contract.AgentExitConfigInvalid
	}
	env := childEnv(cfg, work)
	// A stealth session given no locale or time zone takes its exit's,
	// looked up while the display and the profile come up.
	exit := startExitLookup(ctx, cfg.Browser, api.state.egress, logger.Warn)
	// The display does not depend on the profile, so it starts first and comes
	// up while the profile, extensions and certificates are prepared.
	var displayDone <-chan struct{}
	var sound *audioServer
	if cfg.Browser.Audio {
		// Like the display, the audio server comes up while the profile is
		// prepared; Chromium connects to it when it starts.
		if sound, err = startAudio(ctx, env, work, logger); err != nil {
			logger.Error("audio server failed to start", "error", err.Error())
			return contract.AgentExitBrowserStart
		}
		children = append(children, sound.proc)
	}
	if !cfg.Browser.Headless {
		x, err := start(env, "", "/usr/bin/Xvfb", xvfbArgs(cfg.Browser)...)
		if err != nil {
			logger.Error("display failed to start")
			return contract.AgentExitBrowserStart
		}
		children = append(children, x)
		displayDone = x.done
	}
	ext, err := extensions(ctx, cfg, work)
	if err != nil {
		// Some filesystem and URL errors contain untrusted filenames or credentials.
		logger.Error("extension archive unavailable or invalid")
		return contract.AgentExitConfigInvalid
	}
	if len(cfg.Browser.BlockResources) > 0 {
		dir, err := writeBlocker(work, cfg.Browser.BlockResources)
		if err != nil {
			logger.Error("resource blocking could not be set up")
			return contract.AgentExitConfigInvalid
		}
		ext = append(ext, dir)
	}
	if cfg.Browser.Passkeys {
		if err := passkey.Conflicts(ext); err != nil {
			logger.Error("passkey relay refused: " + err.Error())
			return contract.AgentExitConfigInvalid
		}
		dir, err := passkey.Write(work)
		if err != nil {
			logger.Error("passkey relay could not be set up")
			return contract.AgentExitConfigInvalid
		}
		ext = append(ext, dir)
	}
	st := api.state
	if err := st.restoreProfile(ctx); err != nil {
		logger.Error("saved context unavailable or invalid")
		return contract.AgentExitConfigInvalid
	}
	var localeEnv []string
	if exit != nil {
		applyExitGeo(&cfg.Browser, <-exit)
		for _, e := range childEnv(cfg, work) {
			if strings.HasPrefix(e, "LANG=") || strings.HasPrefix(e, "LANGUAGE=") || strings.HasPrefix(e, "TZ=") {
				localeEnv = append(localeEnv, e)
			}
		}
	}
	if err := st.preferences(acceptLanguages(cfg.Browser)); err != nil {
		logger.Error("cannot initialize browser profile")
		return contract.AgentExitBrowserStart
	}
	profile := st.profile
	if err := st.installCertificates(ctx, env); err != nil {
		logger.Error("CA certificates could not be installed")
		return contract.AgentExitConfigInvalid
	}
	prepared := time.Now()
	startup, finishStartup := context.WithTimeout(ctx, startupTimeout(cfg.Browser))
	defer finishStartup()
	if displayDone != nil {
		if !waitFor(startup, displayDone, func() bool { _, err := os.Stat("/tmp/.X11-unix/X99"); return err == nil }) {
			logger.Error("display unavailable")
			return contract.AgentExitBrowserStart
		}
	}
	displayed := time.Now()
	chromeEnv := env
	if sound != nil {
		if !waitFor(startup, sound.proc.done, sound.ready) {
			logger.Error("audio server unavailable")
			return contract.AgentExitBrowserStart
		}
		api.audio.Store(sound)
		chromeEnv = sound.env
		extra = append(slices.Clone(extra), audioFlags...)
	}
	if cfg.Browser.Camera {
		cam, err := startCamera(ctx, work, logger)
		if err != nil {
			logger.Error("camera failed to start", "error", err.Error())
			return contract.AgentExitBrowserStart
		}
		defer cam.close()
		api.camera.Store(cam)
		extra = append(slices.Clone(extra), cam.flags()...)
	}
	if cfg.Browser.Stealth != nil && displayDone != nil {
		if err := waitWorkArea(startup, cfg.Browser); err != nil {
			// The session still runs; only screen.availHeight reads as the screen's.
			logger.Warn("display work area could not be set", "error", err.Error())
		}
	}
	// The work directory is Chromium's cwd so a relative CDP downloadPath such as
	// "downloads" lands in the directory the agent collects from.
	chromeEnv = replaceEnv(chromeEnv, localeEnv)
	if cfg.Browser.Stealth != nil && cfg.Browser.UserAgent == "" {
		ua, err := stealthUserAgent(startup, binary)
		if err != nil {
			logger.Error("stealth user agent unavailable", "error", err.Error())
			return contract.AgentExitBrowserStart
		}
		cfg.Browser.UserAgent = ua
	}
	st.oomBase.Store(oomKills())
	chrome, err := start(chromeEnv, work, binary, flags(cfg, profile, ext, extra...)...)
	if err != nil {
		logger.Error("Chromium failed to start")
		return contract.AgentExitBrowserStart
	}
	children = append(children, chrome)
	st.chrome.Store(chrome)
	st.began.Store(time.Now().UnixNano())
	var ready *browserVersion
	if !waitFor(startup, chrome.done, func() bool {
		probe, cancel := context.WithTimeout(startup, time.Second)
		defer cancel()
		var err error
		ready, err = prepareBrowser(probe, cfg.Browser.Viewport)
		return err == nil
	}) {
		logger.Error("Chromium failed its startup probe")
		return contract.AgentExitBrowserStart
	}
	// Chromium has put its browser process and zygotes at oom_score_adj 0;
	// back to the sandbox's floor, below every tab (oomscore.go).
	if _, err := restoreOOMFloor("/proc"); err != nil {
		logger.Warn("some sandbox processes still rank with the tabs for the out-of-memory killer", "error", err.Error())
	}
	if err := restoreSessionCookies(startup, ready.Endpoint, profile); err != nil {
		logger.Warn("saved session cookies could not be restored")
	}
	if ref := cfg.Browser.Context; ref != nil && ref.CookiesURL != "" {
		// Fail closed: a persisting session would otherwise checkpoint the
		// older cookies over the newer ones.
		if err := st.restoreCookieJournal(startup, ready.Endpoint, ref.CookiesURL); err != nil {
			logger.Error("saved cookie checkpoint unavailable or invalid")
			return contract.AgentExitConfigInvalid
		}
	}
	if err := api.downloads.start(ctx, ready.Endpoint); err != nil {
		logger.Warn("download behavior unavailable; some downloads will wait for confirmation")
	}
	st.browserVersion.Store(&ready.Browser)
	// A resource map is loaded before the interceptor starts, so no request
	// reaches the network unanswered by it.
	var pin *pinned
	if obs := cfg.Browser.Observe; obs != nil && obs.ResourceMap != nil {
		var err error
		if pin, err = loadPinned(startup, st, obs.ResourceMap); err != nil {
			logger.Error("resource map could not be loaded", "error", err.Error())
			return contract.AgentExitBrowserStart
		}
		if st.egress != nil {
			pin.floor = st.egress.mapFloor
		}
		st.pinned.Store(pin)
	}
	// The policy is in force before any client can connect.
	navLost := st.navLost
	var navigation *contract.NavigationPolicy
	if eg := cfg.Browser.Egress; eg != nil {
		navigation = eg.Navigation
	}
	// The signer has its first key before the interceptor starts, so no
	// request in its scope leaves unsigned.
	sign, err := newBotSigner(startup, st, cfg.Browser.BotAuth)
	if err != nil {
		logger.Error("bot auth signing could not start", "error", err.Error())
		return contract.AgentExitBrowserStart
	}
	if sign != nil {
		go sign.run(ctx)
	}
	// Safe-action mode holds state-changing requests in the same
	// interceptor, after the policy and the resource map and before signing.
	safe, err := newSafeHold(ctx, st, cfg.Browser.SafeActions)
	if err != nil {
		logger.Error("safe-action settings are invalid", "error", err.Error())
		return contract.AgentExitBrowserStart
	}
	if safe != nil {
		safe.strict = strictPrivacy(cfg.Browser.Privacy)
	}
	if safe != nil {
		st.safe.Store(safe)
		go safe.run(ctx)
	}
	if navigation != nil || pin != nil || sign != nil || safe != nil {
		if err := applyInterception(withNavHooks(ctx, st.navHooks()), ready.Endpoint, navigation, pin, sign, safe); err != nil {
			logger.Error("navigation policy could not be applied")
			return contract.AgentExitBrowserStart
		}
	}
	if cfg.Browser.Stealth != nil {
		if err := applyChromeBrand(ctx, ready.Endpoint, *ready, identityScript(cfg.Browser.Locale)); err != nil {
			logger.Error("stealth browser brand could not be applied", "error", err.Error())
			return contract.AgentExitBrowserStart
		}
	}
	if types := cfg.Browser.BlockResources; len(types) > 0 {
		if err := applyOffRecordBlocking(ctx, ready.Endpoint, types); err != nil {
			logger.Error("resource blocking could not be applied to new browser contexts")
			return contract.AgentExitBrowserStart
		}
	}
	finishStartup()
	api.primeWarmCDP(ctx, ready.Endpoint)
	api.markReady(ready)
	defer func() {
		api.ready.Store(nil)
		api.closeWarmCDP()
	}()
	logger.Info("Chromium ready", "browser", ready.Browser, "prepareMs", prepared.Sub(began).Milliseconds(),
		"displayMs", displayed.Sub(began).Milliseconds(), "readyMs", time.Since(began).Milliseconds())
	go st.watch(ctx)
	ch := newChallenges(st, ready.Endpoint)
	st.challenges.Store(ch)
	if cfg.Browser.Stealth != nil {
		go ch.watch(ctx)
	}
	if ref := cfg.Browser.Checkpoint; ref != nil {
		go st.checkpointCookies(ctx, ready.Endpoint, ref)
	}
	if obs := cfg.Browser.Observe; obs != nil {
		rec := newRecorder(st, *obs)
		st.recorder.Store(rec)
		go rec.run(ctx, ready.Endpoint)
	}
	select {
	case <-ctx.Done():
		closeBrowser(ready.Endpoint)
		return contract.AgentExitOK
	case <-chrome.done:
		if st.exporting.Load() {
			// The control plane closed Chromium to save the context and removes
			// the sandbox next.
			<-ctx.Done()
			return contract.AgentExitOK
		}
		logger.Error("Chromium exited unexpectedly")
		st.browserExit(chrome)
	case <-displayDone:
		logger.Error("display exited unexpectedly")
	case <-navLost:
		if st.exporting.Load() {
			<-ctx.Done()
			return contract.AgentExitOK
		}
		// Without the interceptor URL rules would go unenforced: end the session.
		logger.Error("navigation policy enforcement stopped")
		closeBrowser(ready.Endpoint)
	}
	return contract.AgentExitBrowserCrashed
}

func closeBrowser(endpoint string) {
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	conn, err := wsrelay.Dial(ctx, endpoint, "", nil)
	if err != nil {
		return
	}
	defer conn.CloseNow() //nolint:errcheck // shutdown
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"Browser.close"}`))
}

// startupTimeout is how long the display and Chromium may take to become
// ready: the control plane's start timeout when it sends one.
func startupTimeout(c contract.SessionConfig) time.Duration {
	if c.StartTimeoutMS > 0 {
		return time.Duration(c.StartTimeoutMS) * time.Millisecond
	}
	return 20 * time.Second
}

// browserBinary picks the Chromium binary for the image's flavor. The
// experimental headless-shell image (images/browser/Dockerfile.headless-shell)
// has no Xvfb and no headful binary, so it always runs headless. It reads no
// managed policy, so it runs only while the CDP filter refuses local files,
// and it loads no extensions, so it refuses a session that blocks resources
// rather than silently not blocking them.
func browserBinary(flavor string, b *contract.SessionConfig) (string, error) {
	if flavor != contract.BrowserFlavorHeadlessShell {
		return "chromium", nil
	}
	if b.Stealth != nil {
		// Headless Chromium differs from Chrome in ways pages measure.
		return "", errors.New("stealth sessions need the default (headful) browser image")
	}
	if !navpolicy.GuardsLocalFiles() {
		return "", errors.New("the headless-shell image needs the CDP filter's file: guard")
	}
	if b.Audio {
		return "", errors.New("browserSettings.audio needs the default browser image; the headless-shell image has no audio server")
	}
	if b.Camera {
		return "", errors.New("browserSettings.camera needs the default browser image")
	}
	if len(b.BlockResources) > 0 {
		return "", errors.New("browserSettings.blockResources is not supported by the headless-shell browser image (it loads no extensions); use the default image")
	}
	b.Headless = true
	return "chromium-headless-shell", nil
}
