// Command openbase runs the single-node control plane and its administration tools.
package main

import (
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
	"strings"
	"syscall"
	"time"

	"github.com/afterfault/openbase/internal/api"
	"github.com/afterfault/openbase/internal/auth"
	"github.com/afterfault/openbase/internal/blob/fs"
	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/gateway"
	"github.com/afterfault/openbase/internal/runtime/docker"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/version"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	const usage = "usage: openbase serve | migrate | projects create --name NAME | keys create --project ID --name NAME | version"
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "version":
		if len(args) != 1 {
			return errors.New(usage)
		}
		_, err := fmt.Fprintln(out, version.Version)
		return err
	case "serve":
		if len(args) != 1 {
			return errors.New(usage)
		}
		return serve(ctx)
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
		if err = db.Migrate(ctx); err != nil {
			return errors.New("database migration failed")
		}
		return nil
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
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	start, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	db, err := store.Open(start, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err = db.Migrate(start); err != nil {
		return errors.New("database migration failed")
	}
	if cfg.BootstrapKey != "" {
		if err = db.Bootstrap(start, auth.Digest(cfg.BootstrapKey), cfg.DefaultConcurrency); err != nil {
			return errors.New("could not install bootstrap credential")
		}
	}
	rt, err := docker.New(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = rt.Close() }()
	pull, stopPull := context.WithTimeout(ctx, 20*time.Minute)
	logger.Info("checking the browser image", "image", cfg.BrowserImage)
	if err := rt.EnsureImage(pull); err != nil {
		logger.Error("browser image is unavailable; sessions will fail to start until it is pulled or built", "image", cfg.BrowserImage, "error", err.Error())
	}
	stopPull()
	ip, err := rt.EnsureNetwork(start)
	if err != nil {
		return fmt.Errorf("session network: %w", err)
	}
	if err = cfg.SetNetworkDefaults(ip); err != nil {
		return err
	}
	blobs, err := fs.New(cfg.BlobDir)
	if err != nil {
		return err
	}
	defer func() { _ = blobs.Close() }()
	svc := session.New(ctx, cfg, db, rt, blobs, logger)
	g := gateway.New(gateway.Options{Directory: svc, Observer: svc, Logs: svc, Logger: logger})
	if err = svc.Start(start, g); err != nil {
		svc.Close()
		return errors.New("could not reconcile Docker containers with Postgres")
	}
	defer svc.Close()
	a := api.New(cfg, db, svc, rt, blobs, g)
	return listen(ctx, cfg, a, logger)
}

func listen(ctx context.Context, cfg config.Config, a *api.API, logger *slog.Logger) error {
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
	public, internal := server(a.Public()), server(a.Internal())
	errs := make(chan error, 2)
	go func() { errs <- public.Serve(pub) }()
	go func() { errs <- internal.Serve(priv) }()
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
