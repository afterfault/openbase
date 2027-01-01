// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Command openbase runs the single-node control plane and its administration tools.
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/afterfault/openbase/docs/llms"
	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/blob/fs"
	"github.com/afterfault/openbase/internal/compile"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/exit"
	"github.com/afterfault/openbase/internal/gateway"
	"github.com/afterfault/openbase/internal/inbox"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/localcli"
	"github.com/afterfault/openbase/internal/localdisplay"
	"github.com/afterfault/openbase/internal/mcp"
	"github.com/afterfault/openbase/internal/oauth"
	"github.com/afterfault/openbase/internal/runtime"
	"github.com/afterfault/openbase/internal/runtime/docker"
	"github.com/afterfault/openbase/internal/runtime/firecracker"
	"github.com/afterfault/openbase/internal/runtime/kubernetes"
	"github.com/afterfault/openbase/internal/runtime/modal"
	"github.com/afterfault/openbase/internal/safefile"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/telemetry"
	"github.com/afterfault/openbase/internal/tunnel"
	"github.com/afterfault/openbase/internal/version"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.msg != "" {
			fmt.Fprintln(os.Stderr, ee.msg)
		}
		os.Exit(ee.code)
	}
	if errors.Is(err, errReported) {
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	const usage = "usage: openbase up | down | login URL | connect CLIENT | contexts list|delete | assistants list|revoke ID | serve | migrate | projects create --name NAME | keys create --project ID --name NAME | mcp [--tunnel PORT] [--exit NAME] [--profile core|browse|full] | browser install|status|stop | b COMMAND (openbase b help) | tunnel PORT [--name NAME] [--session ID] [--host HOST] [--share] | term [url] | modal image|sweep | functions deploy [--entrypoint FILE] [--dir DIR] | demo [--json] | verify CHECK_FILE [--url URL] | explain-slow SESSION_ID | resource-maps create|list|delete | botauth keys|settings | actions list|show|approve|reject | receipts list|show|verify|delete | mandates keygen|signers|create|list|show|revoke | embed token|watch|frame|status | exit create|list|pair|run|install|status | compile RUN_ID | compiled list|get|run|status|repair|runs|delete | version"
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "modal":
		return modalCommand(ctx, args[1:], out)
	case "version":
		if len(args) != 1 {
			return errors.New(usage)
		}
		_, err := fmt.Fprintln(out, version.Version)
		return err
	case "term":
		return termCommand(ctx, args[1:], out)
	case "connect":
		return connectCommand(ctx, args[1:], out)
	case "up":
		return upCommand(ctx, args[1:], out)
	case "down":
		return downCommand(ctx, args[1:], out)
	case "login":
		return loginCommand(ctx, args[1:], out, os.Stdin)
	case "contexts":
		return contextsCommand(ctx, args[1:], out)
	case "assistants":
		return assistantsCommand(ctx, args[1:], out)
	case "serve":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return serve(ctx)
	case "mcp":
		return mcpBridge(ctx, args[1:], usage)
	case "browser":
		return browserCommand(ctx, args[1:], out)
	case "b":
		if code := localcli.Main(ctx, args[1:], out, os.Stderr); code != 0 {
			return &exitError{code: code}
		}
		return nil
	case "tunnel":
		return runTunnel(ctx, args[1:], out, usage)
	case "functions":
		return functionsCommand(ctx, args[1:], out, usage)
	case "demo":
		return demoCommand(ctx, args[1:], out)
	case "verify":
		return verifyCommand(ctx, args[1:], out)
	case "explain-slow":
		return explainCommand(ctx, args[1:], out)
	case "resource-maps":
		return resourceMapsCommand(ctx, args[1:], out)
	case "botauth":
		return botAuthCommand(ctx, args[1:], out)
	case "actions":
		return actionsCommand(ctx, args[1:], out)
	case "receipts":
		return receiptsCommand(ctx, args[1:], out)
	case "mandates":
		return mandatesCommand(ctx, args[1:], out)
	case "exit":
		return exitCommand(ctx, args[1:], out)
	case "embed":
		return embedCommand(ctx, args[1:], out)
	case "compile":
		return compileCommand(ctx, args[1:], out)
	case "compiled":
		return compiledCommand(ctx, args[1:], out)
	case "migrate", "projects", "keys":
	default:
		return errors.New(usage)
	}
	dsn, err := config.Database()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	if args[0] == "migrate" {
		if len(args) != 1 {
			return errors.New(usage)
		}
		return migrate(ctx, db, nil)
	}
	if len(args) < 2 || args[1] != "create" {
		return errors.New(usage)
	}
	f := flag.NewFlagSet(args[0]+" create", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	name := f.String("name", "", "name")
	var project string
	if args[0] == "keys" {
		f.StringVar(&project, "project", "", "project ID")
	}
	if err = f.Parse(args[2:]); err != nil || f.NArg() != 0 || strings.TrimSpace(*name) == "" {
		return errors.New(usage)
	}
	if args[0] == "projects" {
		n, err := config.Concurrency()
		if err != nil {
			return err
		}
		id, err := db.CreateProject(ctx, *name, n)
		if err != nil {
			return errors.New("could not create project")
		}
		_, err = fmt.Fprintln(out, id)
		return err
	}
	if project == "" {
		return errors.New(usage)
	}
	key, err := auth.NewAPIKey()
	if err != nil {
		return err
	}
	if err = db.AddKey(ctx, project, *name, auth.Digest(key)); err != nil {
		return errors.New("could not create project key")
	}
	_, err = fmt.Fprintln(out, key)
	return err
}

func serve(ctx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	shutdownTelemetry, err := telemetry.Setup(ctx, cfg.Telemetry)
	if err != nil {
		return err
	}
	defer func() {
		flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTelemetry(flush)
	}()
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel})))
	telemetry.SetErrorLogger(logger)
	for _, w := range cfg.PlainTextWarnings() {
		logger.Warn(w)
	}
	if cfg.Telemetry.Enabled() {
		logger.Info("OpenTelemetry export on", "endpoint", cfg.Telemetry.Endpoint, "traces", cfg.Telemetry.Traces, "metrics", cfg.Telemetry.Metrics, "logs", cfg.Telemetry.Logs)
	}
	start, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	db, err := store.Open(start, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err = migrate(start, db, logger); err != nil {
		return err
	}
	if cfg.BootstrapKey != "" {
		if err = db.Bootstrap(start, auth.Digest(cfg.BootstrapKey), cfg.DefaultConcurrency); err != nil {
			return errors.New("could not install bootstrap credential")
		}
	}
	rt, closeRuntime, err := openRuntime(ctx, start, &cfg, logger)
	if err != nil {
		return err
	}
	defer closeRuntime()
	files, err := fs.New(cfg.BlobDir)
	if err != nil {
		return err
	}
	defer func() { _ = files.Close() }()
	// Every stored object is sealed under its project's data key.
	projectKeys := keys.New(cfg.SecretKey, db, keys.Options{Allow: cfg.KMSAllow, AllowHTTP: cfg.KMSAllowHTTP, AllowUnsealed: cfg.AllowUnsealedBlobs})
	blobs := keys.NewBlobs(files, projectKeys)
	svc := session.New(ctx, cfg, db, rt, blobs, logger)
	g := gateway.New(gateway.Options{Directory: svc, Observer: svc, Logs: svc, Logger: logger, HumanControl: func(ctx context.Context, session string) (bool, error) {
		c, err := db.Control(ctx, session)
		return c.Holder == store.HolderHuman, err
	}, TabOwners: func(ctx context.Context, session string) (map[string]gateway.TabOwner, error) {
		list, err := db.TabOwners(ctx, session)
		if err != nil {
			return nil, err
		}
		m := make(map[string]gateway.TabOwner, len(list))
		for _, o := range list {
			m[o.PageID] = gateway.TabOwner{Owner: o.Owner, Private: o.Private}
		}
		return m, nil
	}})
	if err = svc.Start(start, g); err != nil {
		svc.Close()
		return fmt.Errorf("could not reconcile session sandboxes with Postgres: %w", err)
	}
	defer svc.Close()
	a := api.New(cfg, db, svc, rt, blobs, g)
	a.SetKeys(projectKeys)
	projectOf := func(r *http.Request) (string, error) {
		p, err := a.Authenticate(r)
		return p.ID, err
	}
	keyOf := func(r *http.Request) (string, string, error) {
		p, err := a.Authenticate(r)
		return p.ID, api.KeyID(r), err
	}
	tunnels := tunnel.NewRegistry(tunnel.Options{Sessions: svc, Authenticate: keyOf, Logger: logger})
	defer tunnels.Close()
	public, internal := http.NewServeMux(), http.NewServeMux()
	public.Handle("/v1/x/tunnels", tunnels.Public())
	public.Handle("/v1/x/tunnels/", tunnels.Public())
	internal.Handle("/internal/v1/sessions/{sessionId}/tunnels/{tunnelId}", tunnels.Internal())
	exits := exit.NewRegistry(exit.Options{Store: db, Sessions: svc, Authenticate: projectOf, Logger: logger,
		TrustedProxies: cfg.TrustedProxies, ClientIPHeader: cfg.TrustedProxyHeader})
	defer exits.Close()
	public.Handle("/v1/x/exits", exits.Public())
	public.Handle("/v1/x/exits/", exits.Public())
	internal.Handle("/internal/v1/sessions/{sessionId}/exit", exits.Internal())
	var mail *inbox.Service
	var smtp net.Listener
	if cfg.InboxSMTPAddr != "" {
		mail = inbox.New(inbox.Options{DB: db, Domain: cfg.InboxDomain, MaxBytes: cfg.InboxMaxBytes, Logger: logger, Authenticate: projectOf})
		var lc net.ListenConfig
		if smtp, err = lc.Listen(ctx, "tcp", cfg.InboxSMTPAddr); err != nil {
			return fmt.Errorf("test inbox SMTP: %w", err)
		}
		defer func() { _ = smtp.Close() }()
		public.Handle("/v1/x/inboxes", mail.Public())
		public.Handle("/v1/x/inboxes/", mail.Public())
	}
	platform, err := startPlatform(ctx, cfg, db, svc, rt, blobs, a, logger)
	if err != nil {
		return err
	}
	defer platform.Wait()
	compiler, driver, err := compileService(cfg, db, a, svc, logger)
	if err != nil {
		return err
	}
	go compiler.Sweep(ctx)
	for _, route := range compile.Routes {
		public.Handle(route, compiler.Handler(a.Authenticate))
	}
	deps := mcp.Deps{Config: cfg, DB: db, Sessions: svc, Blobs: blobs, API: a, Tunnels: tunnels, Inbox: mail, Exits: exits, Compile: compiler, Driver: driver, Logger: logger}
	var m *mcp.Server
	if cfg.OAuth {
		assistants := oauth.New(oauth.Options{Config: cfg, Store: db, Authenticate: a.Authenticate, Logger: logger,
			Ended: func(ended []store.MCPSession) { m.EndConnections(ended) }})
		assistants.Mount(public)
		deps.Assistants = assistants
	}
	m = mcp.New(deps)
	defer m.Close()
	public.Handle("/mcp", m.Handler())
	public.Handle("/llms.txt", llmsHandler(llms.Index))
	public.Handle("/llms-full.txt", llmsHandler(llms.Full))
	public.Handle("/", a.Public())
	internal.Handle("/", a.Internal())
	return listen(ctx, cfg, telemetry.HTTPHandler("openbase.public", public), telemetry.HTTPHandler("openbase.internal", internal), mail, smtp, logger)
}

// llmsHandler serves an llms.txt file (https://llmstxt.org) without
// authentication: it holds only the public documentation.
func llmsHandler(body []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
}

// mcpBridge serves the MCP tools on stdin and stdout: on this machine's
// browser (local mode), or the remote server's (mcpMode decides).
func mcpBridge(ctx context.Context, args []string, usage string) error {
	f := flag.NewFlagSet("mcp", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	port := f.Int("tunnel", 0, "also tunnel this local port")
	exit := f.String("exit", os.Getenv("OPENBASE_EXIT"), "home exit for every new session (default $OPENBASE_EXIT)")
	profile := f.String("profile", cmp.Or(os.Getenv("OPENBASE_MCP_PROFILE"), mcp.DefaultStdioProfile), "tool profile: core (a dozen page tools), browse or full (default $OPENBASE_MCP_PROFILE, else core)")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || *port < 0 || *port > 65535 {
		return errors.New(usage)
	}
	if *profile != "" && !slices.Contains(mcp.Profiles, *profile) {
		return fmt.Errorf("--profile must be core, browse or full, not %q", *profile)
	}
	logger, closeLog := mcpLogger()
	defer closeLog()
	fallback, ferr := fallbackSetting()
	if ferr != nil {
		return ferr
	}
	c, err := config.LoadClient()
	var remote *config.Client
	if err == nil {
		remote = &c
	}
	mode, why, merr := mcpMode(remote)
	if merr != nil {
		return merr
	}
	if mode == mcp.ModeLocal {
		display, herr := localdisplay.FromEnv()
		if herr != nil {
			return herr
		}
		files, herr := localFilesSetting()
		if herr != nil {
			return herr
		}
		if *port > 0 {
			logger.Warn("--tunnel is for a server's browser; the local browser reaches localhost directly", "port", *port)
		}
		o := mcp.LocalOptions{Mode: mcp.ModeAuto, Why: why, Profile: os.Getenv("OPENBASE_LOCAL_PROFILE"), Login: os.Getenv("OPENBASE_LOCAL_LOGIN"), Files: files, Headed: display != localdisplay.Headless, Offscreen: display == localdisplay.Offscreen, ToolProfile: *profile, Logger: logger}
		if os.Getenv("OPENBASE_MODE") == mcp.ModeLocal {
			o.Mode = mcp.ModeLocal
		} else if remote != nil {
			o.Remote = &mcp.BridgeOptions{BaseURL: c.URL, APIKey: c.APIKey.Reveal(), Logger: logger, Exit: *exit, Profile: *profile}
		}
		return mcp.Local(ctx, o)
	}
	logger.Info("openbase mcp uses the server", "why", why)
	if err != nil {
		// A person at a terminal reads the error. An MCP client shows
		// only "connection closed" when the server exits, so serve
		// openbase_status, which tells the agent what is wrong.
		if fi, serr := os.Stdin.Stat(); serr == nil && fi.Mode()&os.ModeCharDevice != 0 {
			return err
		}
		return mcp.Bridge(ctx, mcp.BridgeOptions{Logger: logger, SetupError: err})
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if *port > 0 {
		go func() {
			err := tunnel.Run(ctx, tunnel.ClientOptions{BaseURL: c.URL, APIKey: c.APIKey.Reveal(), Port: *port, Out: os.Stderr})
			if err != nil && ctx.Err() == nil {
				logger.Error("tunnel stopped", "error", err.Error())
			}
		}()
	}
	o := mcp.BridgeOptions{BaseURL: c.URL, APIKey: c.APIKey.Reveal(), Logger: logger, Exit: *exit, Profile: *profile}
	if fallback {
		display, herr := localdisplay.FromEnv()
		if herr != nil {
			return herr
		}
		files, herr := localFilesSetting()
		if herr != nil {
			return herr
		}
		o.Fallback = &mcp.LocalOptions{Mode: mcp.ModeLocal, Profile: os.Getenv("OPENBASE_LOCAL_PROFILE"), Login: os.Getenv("OPENBASE_LOCAL_LOGIN"), Files: files, Headed: display != localdisplay.Headless, Offscreen: display == localdisplay.Offscreen, ToolProfile: *profile, Logger: logger}
	}
	return mcp.Bridge(ctx, o)
}

// localFilesSetting reads OPENBASE_LOCAL_FILES: whether local mode's MCP
// tools may open local files. They may not by default.
func localFilesSetting() (bool, error) {
	switch v := os.Getenv("OPENBASE_LOCAL_FILES"); v {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("OPENBASE_LOCAL_FILES must be true or false, not %q", v)
	}
}

// fallbackSetting reads OPENBASE_FALLBACK: whether the bridge serves the
// page tools on this machine's browser while the server does not answer.
// It does by default; the bridge checks for a browser when it needs one.
func fallbackSetting() (bool, error) {
	switch v := os.Getenv("OPENBASE_FALLBACK"); v {
	case "", "local":
		return true, nil
	case "off":
		return false, nil
	default:
		return false, fmt.Errorf("OPENBASE_FALLBACK must be local or off, not %q", v)
	}
}

// mcpLogKeep is how many openbase mcp logs are kept.
const mcpLogKeep = 20

// mcpLogger logs warnings to stderr, which MCP clients keep only in their
// own logs, and everything from info up to a file of this run under
// ~/.openbase/logs, which also gets the stack of a crash. Without the file
// it logs to stderr alone.
func mcpLogger() (*slog.Logger, func()) {
	stderr := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})
	home, err := config.Home()
	if err != nil {
		return slog.New(stderr), func() {}
	}
	dir := filepath.Join(home, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return slog.New(stderr), func() {}
	}
	pruneLogs(dir, "mcp-", mcpLogKeep-1)
	path := filepath.Join(dir, fmt.Sprintf("mcp-%s-%d.log", time.Now().UTC().Format("20060102T150405Z"), os.Getpid()))
	f, err := safefile.CreateFile(path, 0o600)
	if err != nil {
		return slog.New(stderr), func() {}
	}
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	logger := slog.New(slog.NewMultiHandler(stderr, slog.NewTextHandler(f, &slog.HandlerOptions{Level: slog.LevelInfo})))
	logger.Info("openbase mcp started", "version", version.Version, "pid", os.Getpid())
	return logger, func() { _ = f.Close() }
}

// pruneLogs removes the oldest logs in dir named prefix*, keeping keep.
func pruneLogs(dir, prefix string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var logs []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".log") {
			logs = append(logs, e.Name())
		}
	}
	// Names start with the UTC time, so they sort oldest first.
	slices.Sort(logs)
	for len(logs) > keep {
		_ = os.Remove(filepath.Join(dir, logs[0]))
		logs = logs[1:]
	}
}

// runTunnel makes a local port reachable from this project's sessions.
func runTunnel(ctx context.Context, args []string, out io.Writer, usage string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	port, err := strconv.Atoi(args[0])
	if err != nil || port < 1 || port > 65535 {
		return errors.New(usage)
	}
	f := flag.NewFlagSet("tunnel", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	name := f.String("name", "", "label")
	sessionID := f.String("session", "", "session to attach")
	host := f.String("host", "", "local host to dial (default 127.0.0.1)")
	share := f.Bool("share", false, "let other API keys of the project attach the tunnel")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return errors.New(usage)
	}
	c, err := config.LoadClient()
	if err != nil {
		return err
	}
	err = tunnel.Run(ctx, tunnel.ClientOptions{BaseURL: c.URL, APIKey: c.APIKey.Reveal(), Port: port, Host: *host, Name: *name, SessionID: *sessionID, Share: *share, Out: out})
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// openRuntime connects the configured session driver and prepares its
// network: the Docker session bridge, or the Kubernetes NetworkPolicy.
func openRuntime(ctx, start context.Context, cfg *config.Config, logger *slog.Logger) (runtime.Runtime, func(), error) {
	if cfg.Runtime == config.RuntimeModal {
		return openModal(start, cfg, logger)
	}
	if cfg.Runtime == config.RuntimeFirecracker {
		return openFirecracker(start, cfg, logger)
	}
	if cfg.Runtime == config.RuntimeKubernetes {
		rt, err := kubernetes.New(*cfg)
		if err != nil {
			return nil, nil, err
		}
		if err = rt.Prepare(start); err != nil {
			return nil, nil, fmt.Errorf("session network policy: %w", err)
		}
		logger.Info("using the kubernetes runtime", "namespace", cfg.Kubernetes.Namespace, "runtime_class", cfg.Kubernetes.RuntimeClass)
		return rt, func() {}, nil
	}
	rt, err := docker.New(*cfg)
	if err != nil {
		return nil, nil, err
	}
	pull, stopPull := context.WithTimeout(ctx, 20*time.Minute)
	logger.Info("checking the browser image", "image", cfg.BrowserImage)
	if err := rt.EnsureImage(pull); err != nil {
		logger.Error("browser image is unavailable; sessions will fail to start until it is pulled or built", "image", cfg.BrowserImage, "error", err.Error())
	}
	stopPull()
	ip, err := rt.EnsureNetwork(start)
	if err == nil {
		err = cfg.SetNetworkDefaults(ip)
	}
	if err == nil {
		rt.SetInternalURL(cfg.InternalURL)
	}
	if err != nil {
		_ = rt.Close()
		return nil, nil, fmt.Errorf("session network: %w", err)
	}
	return rt, func() { _ = rt.Close() }, nil
}

func listen(ctx context.Context, cfg config.Config, publicHandler, internalHandler http.Handler, mail *inbox.Service, smtp net.Listener, logger *slog.Logger) error {
	var lc net.ListenConfig
	pub, err := lc.Listen(ctx, "tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	defer func() { _ = pub.Close() }()
	priv, err := lc.Listen(ctx, "tcp", cfg.InternalListenAddr)
	if err != nil {
		return err
	}
	defer func() { _ = priv.Close() }()
	server := func(h http.Handler) *http.Server {
		return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 64 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	}
	public, internal := server(publicHandler), server(internalHandler)
	errs := make(chan error, 3)
	go func() { errs <- public.Serve(pub) }()
	go func() { errs <- internal.Serve(priv) }()
	if mail != nil {
		go func() {
			if err := mail.Serve(ctx, smtp); err != nil && ctx.Err() == nil {
				errs <- fmt.Errorf("test inbox SMTP: %w", err)
			}
		}()
		logger.Info("test inbox ready", "smtp", smtp.Addr().String(), "domain", cfg.InboxDomain)
	}
	logger.Info("control plane ready", "public", pub.Addr().String(), "internal", priv.Addr().String())
	select {
	case <-ctx.Done():
	case err = <-errs:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = public.Shutdown(shutdown)
	_ = internal.Shutdown(shutdown)
	_ = public.Close()
	_ = internal.Close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// openFirecracker opens the experimental Firecracker runtime.
// config.Load has already refused egress allowlists and warm pools for it.
func openFirecracker(start context.Context, cfg *config.Config, logger *slog.Logger) (runtime.Runtime, func(), error) {
	f := cfg.Firecracker
	d, err := firecracker.New(firecracker.Config{Dir: f.Dir, Binary: f.Binary, Snapshot: f.Snapshot, Bridge: f.Bridge,
		Subnet: f.Subnet, Memory: f.Memory, Uffd: f.Uffd, Prewarm: f.Prewarm, CheckpointTTL: f.CheckpointTTL,
		CheckpointDir: f.CheckpointDir, FullCheckpoints: f.FullCheckpoints})
	if err != nil {
		return nil, nil, err
	}
	var rt runtime.Runtime = d
	// Remove microVMs, taps and directories a crashed control plane left
	// (only the Linux driver has any).
	if s, ok := rt.(interface{ Sweep() }); ok {
		s.Sweep()
	}
	if err := rt.Ping(start); err != nil {
		if cl, ok := rt.(interface{ Close() }); ok {
			cl.Close()
		}
		return nil, nil, err
	}
	logger.Warn("using the experimental firecracker runtime: no jailer, Firecracker runs as root; do not serve untrusted users with it",
		"snapshot", f.Snapshot, "subnet", f.Subnet.String(), "memory", f.Memory, "prewarm", f.Prewarm)
	cleanup := func() {}
	if cl, ok := rt.(interface{ Close() }); ok {
		cleanup = cl.Close
	}
	return rt, cleanup, nil
}

// openModal connects to Modal and checks the token, environment and image.
func openModal(start context.Context, cfg *config.Config, logger *slog.Logger) (runtime.Runtime, func(), error) {
	if len(cfg.EgressAllow) > 0 {
		if err := modal.CheckPublic(cfg.EgressAllow); err != nil {
			return nil, nil, fmt.Errorf("OPENBASE_EGRESS_ALLOW with the modal runtime: %w", err)
		}
	}
	m := cfg.Modal
	api, err := modal.Connect(start, m.Environment, m.App, logger)
	if err != nil {
		return nil, nil, err
	}
	rt, err := modal.New(api, modal.Config{
		Image: m.Image, Installation: m.Installation, Run: os.Getenv("OPENBASE_MODAL_RUN"),
		CPU: float64(cfg.NanoCPUs) / 1e9, MemoryMiB: int(cfg.Memory >> 20),
		MaxLifetime: m.MaxLifetime, IdleTimeout: m.IdleTimeout, InboundCIDRs: m.InboundCIDRs, InboundAllowBroad: m.InboundAllowBroad,
		EgressCIDRs: m.EgressCIDRs, BlockEgress: m.BlockEgress, ControlURL: cfg.InternalURL,
		Snapshots: m.Snapshots, Env: modal.ImageEnv,
	}, logger)
	if err == nil {
		err = rt.Ping(start)
	}
	if err != nil {
		api.Close()
		return nil, nil, err
	}
	logger.Info("using the modal runtime", "environment", m.Environment, "app", m.App, "image", m.Image)
	return rt, api.Close, nil
}

// migrate applies the schema. With OPENBASE_DATABASE_MIGRATE_URL it runs as
// that owner role and then grants db's own role only what the control plane
// needs: the usage ledger becomes append-only by privilege (store.GrantApp).
// Without it db's role owns the schema, and serve warns that the ledger's
// triggers are its only guard.
func migrate(ctx context.Context, db *store.Store, logger *slog.Logger) error {
	if dsn := config.MigrateDatabase(); dsn != "" {
		owner, err := store.Open(ctx, dsn)
		if err != nil {
			return err
		}
		defer owner.Close()
		if err = owner.Migrate(ctx); err != nil {
			return errors.New("database migration failed")
		}
		role, err := db.Role(ctx)
		if err != nil {
			return errors.New("database migration failed")
		}
		if err = owner.GrantApp(ctx, role); err != nil {
			return fmt.Errorf("database grants failed: %w", err)
		}
	} else if err := db.Migrate(ctx); err != nil {
		return errors.New("database migration failed")
	}
	if logger != nil {
		if sealed, err := db.LedgerSealed(ctx); err == nil && !sealed {
			logger.Warn("the usage ledger is append-only by trigger only: the control plane's database role owns it; set OPENBASE_DATABASE_MIGRATE_URL to a separate owner role to enforce it by privilege")
		}
	}
	return nil
}
