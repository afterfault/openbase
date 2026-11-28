// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/exit"
	"github.com/afterfault/openbase/internal/login"
	"github.com/afterfault/openbase/internal/safefile"
)

const exitUsage = `usage: openbase exit create NAME [--max-connections N] [--max-bytes-per-sec N]
       openbase exit list [--json]
       openbase exit update NAME [--pause | --resume] [--max-connections N] [--max-bytes-per-sec N]
       openbase exit pairing-code NAME
       openbase exit delete NAME
       openbase exit pair CODE [--url URL] [--ca FILE]
       openbase exit run [--max-connections N] [--max-bytes-per-sec N] [--ipv6-home-prefix N]
       openbase exit install | uninstall | status | pause | resume | unpair

A home exit lets sessions browse from this machine's internet connection.
create, list, update, pairing-code and delete manage the project's exits
with your API key (openbase login). pair, run, install and the rest run on
the machine that carries the traffic. Sessions choose an exit with
"egress": {"exit": "NAME"}. See docs/home-exit.md`

func exitCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(exitUsage)
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "create", "list", "update", "pairing-code", "delete":
		return exitManage(ctx, verb, rest, out)
	case "pair":
		return exitPair(ctx, rest, out)
	case "run":
		return exitRun(ctx, rest, out)
	case "install", "uninstall", "status", "pause", "resume", "unpair":
		if len(rest) != 0 {
			return errors.New(exitUsage)
		}
		return exitLocal(ctx, verb, out)
	}
	return errors.New(exitUsage)
}

// capFlags adds the cap flags; -1 means not given.
func capFlags(f *flag.FlagSet) (*int, *int64) {
	return f.Int("max-connections", -1, "connections open at once"), f.Int64("max-bytes-per-sec", -1, "bandwidth, both directions together; 0 for no cap")
}

func exitManage(ctx context.Context, verb string, args []string, out io.Writer) error {
	f := flag.NewFlagSet("exit "+verb, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	conns, bps := capFlags(f)
	pause := f.Bool("pause", false, "pause the exit")
	resume := f.Bool("resume", false, "resume the exit")
	asJSON := f.Bool("json", false, "print JSON")
	var name string
	if verb != "list" {
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return errors.New(exitUsage)
		}
		name, args = args[0], args[1:]
	}
	if err := f.Parse(args); err != nil || f.NArg() != 0 || (*pause && *resume) {
		return errors.New(exitUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	switch verb {
	case "list":
		var list []exit.Info
		if err := c.Send(ctx, http.MethodGet, "/v1/x/exits", "", nil, &list); err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(out).Encode(list)
		}
		return printExits(out, list)
	case "create":
		body := map[string]any{"name": name}
		if *conns >= 0 {
			body["maxConnections"] = *conns
		}
		if *bps >= 0 {
			body["maxBytesPerSec"] = *bps
		}
		var v exit.Created
		if err := sendJSON(ctx, c, http.MethodPost, "/v1/x/exits", body, &v); err != nil {
			return err
		}
		return printPairing(out, c.Base, v.Name, v.PairingCode)
	}
	id, err := exitID(ctx, c, name)
	if err != nil {
		return err
	}
	path := "/v1/x/exits/" + url.PathEscape(id)
	switch verb {
	case "pairing-code":
		var v exit.Created
		if err := sendJSON(ctx, c, http.MethodPost, path+"/pairing-code", nil, &v); err != nil {
			return err
		}
		return printPairing(out, c.Base, name, v.PairingCode)
	case "delete":
		if err := c.Send(ctx, http.MethodDelete, path, "", nil, nil); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "Home exit %s deleted: its credential no longer works and sessions that chose it cannot browse.\n", name)
		return err
	}
	body := map[string]any{}
	if *pause || *resume {
		body["paused"] = *pause
	}
	if *conns >= 0 {
		body["maxConnections"] = *conns
	}
	if *bps >= 0 {
		body["maxBytesPerSec"] = *bps
	}
	if len(body) == 0 {
		return errors.New(exitUsage)
	}
	var v exit.Info
	if err := sendJSON(ctx, c, http.MethodPatch, path, body, &v); err != nil {
		return err
	}
	return printExits(out, []exit.Info{v})
}

func sendJSON(ctx context.Context, c *login.Client, method, path string, body, dst any) error {
	if body == nil {
		return c.Send(ctx, method, path, "", nil, dst)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.Send(ctx, method, path, "application/json", strings.NewReader(string(b)), dst)
}

// exitID finds an exit by name (or takes an id).
func exitID(ctx context.Context, c *login.Client, name string) (string, error) {
	var list []exit.Info
	if err := c.Send(ctx, http.MethodGet, "/v1/x/exits", "", nil, &list); err != nil {
		return "", err
	}
	for _, e := range list {
		if e.Name == name || e.ID == name {
			return e.ID, nil
		}
	}
	return "", fmt.Errorf("this project has no home exit named %q", name)
}

func printPairing(out io.Writer, base, name, code string) error {
	_, err := fmt.Fprintf(out, "Pairing code for home exit %s: %s (works once, for 10 minutes)\n\nOn the machine that will carry the traffic, run:\n\n  openbase exit pair %s --url %s\n  openbase exit install\n", name, code, code, base)
	return err
}

func printExits(out io.Writer, list []exit.Info) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(out, "No home exits. Create one with openbase exit create NAME.")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "NAME\tSTATE\tADDRESS\tCONNECTIONS\tBANDWIDTH\tSESSIONS")
	for _, e := range list {
		state := "offline"
		switch {
		case !e.Paired:
			state = "waiting to pair"
		case e.Paused || e.PausedOnMachine:
			state = "paused"
		case e.Online:
			state = "online"
		}
		bw := "no cap"
		if e.MaxBytesPerSec > 0 {
			bw = strconv.FormatInt(e.MaxBytesPerSec/1024, 10) + " KiB/s"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d\t%s\t%d\n", e.Name, state, orDash(e.Address), e.ActiveConnections, e.MaxConnections, bw, len(e.Usage))
	}
	return tw.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func exitPair(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(exitUsage)
	}
	code := args[0]
	f := flag.NewFlagSet("exit pair", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	base := f.String("url", "", "the OpenBase server (default: the one you logged in to)")
	ca := f.String("ca", "", "PEM file of the certificate authority that signed the server's certificate, when not a public one")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return errors.New(exitUsage)
	}
	if *base == "" {
		c, err := config.LoadClient()
		if err != nil {
			return errors.New("exit pair: give the server with --url URL")
		}
		*base = c.URL
	}
	if *ca != "" {
		abs, err := filepath.Abs(*ca)
		if err != nil {
			return err
		}
		*ca = abs
	}
	cfg, err := exit.Pair(ctx, *base, code, *ca)
	if err != nil {
		return err
	}
	if err := exit.SaveConfig(cfg); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Paired as home exit %s. Start it in the background with openbase exit install, or in this terminal with openbase exit run.\n", cfg.Name)
	return err
}

func exitRun(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("exit run", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	conns, bps := capFlags(f)
	service := f.Bool("service", false, "run as the installed service")
	logFile := f.String("log", "", "write output to FILE")
	home := f.String("home", "", "OPENBASE_HOME")
	v6Home := f.Int("ipv6-home-prefix", 0, "length of the IPv6 block refused as this home's network (32-64; default 56)")
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		return errors.New(exitUsage)
	}
	if *home != "" {
		if err := os.Setenv("OPENBASE_HOME", *home); err != nil {
			return err
		}
	}
	if *service {
		detachConsole()
	}
	if *logFile != "" {
		w, err := openLog(*logFile)
		if err != nil {
			return err
		}
		defer w.Close() //nolint:errcheck // log file
		out = w
	}
	cfg, err := exit.LoadConfig()
	if err != nil {
		return err
	}
	_, pause, status, err := exit.Paths()
	if err != nil {
		return err
	}
	opts := exit.ClientOptions{Config: cfg, Out: out, PauseFile: pause, StatusFile: status, IPv6HomePrefix: *v6Home}
	if *conns > 0 {
		opts.MaxConnections = *conns
	}
	if *bps > 0 {
		opts.MaxBytesPerSec = *bps
	}
	err = exit.Run(ctx, opts)
	if err != nil && *service {
		// Stopped for good: say why and exit 0, so the service manager does
		// not start it again.
		_, _ = fmt.Fprintf(out, "%s %v\n", time.Now().Format(time.RFC3339), err)
		return nil
	}
	return err
}

// openLog starts a new service log for this run, keeping the previous run's
// as path.1 (where the reason it stopped is).
func openLog(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Rename(path, path+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return safefile.CreateFile(path, 0o600)
}

func exitLocal(ctx context.Context, verb string, out io.Writer) error {
	cfgPath, pause, status, err := exit.Paths()
	if err != nil {
		return err
	}
	switch verb {
	case "pause":
		if err := os.MkdirAll(filepath.Dir(pause), 0o700); err != nil {
			return err
		}
		if err := safefile.WriteAtomic(pause, nil, 0o600); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Paused: this machine refuses new connections within a second. openbase exit resume carries traffic again.")
		return err
	case "resume":
		if err := os.Remove(pause); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_, err := fmt.Fprintln(out, "Resumed.")
		return err
	case "status":
		cfg, err := exit.LoadConfig()
		if err != nil {
			return err
		}
		s, err := exit.ReadStatus(status)
		if err != nil || time.Since(s.UpdatedAt) > 15*time.Second {
			_, err := fmt.Fprintf(out, "Home exit %s (%s) is paired but not running. Start it with openbase exit install or openbase exit run.\n", cfg.Name, cfg.URL)
			return err
		}
		state := "connecting"
		if s.Online {
			state = "online, seen as " + s.Address
		}
		if s.Paused {
			state += ", paused on this machine"
		}
		_, _ = fmt.Fprintf(out, "Home exit %s: %s; %d connections open\n", cfg.Name, state, s.Active)
		if len(s.Sessions) == 0 {
			return nil
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "SESSION\tSENT\tRECEIVED\tCONNECTIONS\tREFUSED\tLAST USED")
		for _, u := range s.Sessions {
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%s\n", u.SessionID, u.BytesSent, u.BytesReceived, u.Connections, u.Refused, u.LastUsedAt.Local().Format(time.TimeOnly))
		}
		return tw.Flush()
	case "unpair":
		svc, err := exit.NewService()
		if err == nil {
			_ = svc.Uninstall(ctx)
		}
		for _, p := range []string{cfgPath, pause, status} {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		_, err = fmt.Fprintln(out, "Unpaired: this machine's credential is deleted. Delete the exit in the dashboard (or openbase exit delete NAME) to revoke it on the server too.")
		return err
	}
	if _, err := exit.LoadConfig(); err != nil && verb == "install" {
		return err
	}
	svc, err := exit.NewService()
	if err != nil {
		return err
	}
	if verb == "uninstall" {
		if err := svc.Uninstall(ctx); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "The home exit service is removed; this machine stays paired (openbase exit unpair forgets it).")
		return err
	}
	p, err := svc.Install(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Installed %s: the home exit starts now and at every login. openbase exit status shows it; openbase exit uninstall removes it.\n", p)
	return err
}
