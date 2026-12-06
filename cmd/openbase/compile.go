// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/safefile"
)

const compileUsage = `usage: openbase compile RUN_ID [--name NAME] [--json]
       openbase compiled list
       openbase compiled get ID [--version N] [--playwright] [--out FILE]
       openbase compiled run ID [--param NAME=VALUE]... [--params JSON] [--version N] [--session ID] [--repair caller|command|none] [--hold] [--wait-ms N]
       openbase compiled status RUN_ID [--wait-ms N]
       openbase compiled repair RUN_ID (--selector SEL | --map OUT=FROM... | --abort)
       openbase compiled runs ID
       openbase compiled promote ID --version N
       openbase compiled delete ID

compile turns a recorded run into a compiled function that repeats it with no
model; compiled runs it and answers a run paused for a one-step repair
(docs/compile.md)`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func compileCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return errors.New(compileUsage)
	}
	f := flag.NewFlagSet("compile", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	name := f.String("name", "", "the function's name")
	asJSON := f.Bool("json", false, "print the compiled function as JSON")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return errors.New(compileUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"name": *name})
	var res json.RawMessage
	if err := c.Send(ctx, http.MethodPost, "/v1/x/runs/"+url.PathEscape(args[0])+"/compile", "application/json", bytes.NewReader(body), &res); err != nil {
		return err
	}
	if *asJSON {
		return printJSON(out, res)
	}
	var v struct {
		ID, Name, Origin string
		Manifest         struct {
			Version int
			Inputs  json.RawMessage
			Steps   []struct{ ID, Mode, Intent string }
		}
		Warnings []string
	}
	_ = json.Unmarshal(res, &v)
	_, _ = fmt.Fprintf(out, "Compiled %s (id %s, version %d) for %s\ninputs: %s\n", v.Name, v.ID, v.Manifest.Version, v.Origin, v.Manifest.Inputs)
	for _, s := range v.Manifest.Steps {
		_, _ = fmt.Fprintf(out, "  %s %-8s %s\n", s.ID, s.Mode, s.Intent)
	}
	for _, w := range v.Warnings {
		_, _ = fmt.Fprintf(out, "note: %s\n", w)
	}
	return nil
}

func compiledCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 1 {
		return errors.New(compileUsage)
	}
	verb, rest := args[0], args[1:]
	target := ""
	if verb != "list" {
		if len(rest) < 1 || strings.HasPrefix(rest[0], "-") {
			return errors.New(compileUsage)
		}
		target, rest = rest[0], rest[1:]
	}
	f := flag.NewFlagSet("compiled "+verb, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	ver := f.Int("version", 0, "version")
	pw := f.Bool("playwright", false, "print the version as a deployable Playwright function")
	file := f.String("out", "", "write to FILE")
	var params, maps multi
	f.Var(&params, "param", "NAME=VALUE input (repeatable)")
	paramsJSON := f.String("params", "", "inputs as a JSON object")
	session := f.String("session", "", "run in this open session")
	repair := f.String("repair", "", "caller, command or none")
	hold := f.Bool("hold", false, "hold state-changing requests in the new session")
	waitMs := f.Int("wait-ms", 0, "how long to wait")
	selector := f.String("selector", "", "the selector that finds the step's element now")
	f.Var(&maps, "map", "OUT=FROM field map for a changed answer (repeatable)")
	abort := f.Bool("abort", false, "fail the paused run")
	if err := f.Parse(rest); err != nil || f.NArg() != 0 {
		return errors.New(compileUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	fn := "/v1/x/compiled/" + url.PathEscape(target)
	var res json.RawMessage
	send := func(method, path string, body any) error {
		var r io.Reader
		ct := ""
		if body != nil {
			raw, _ := json.Marshal(body)
			r, ct = bytes.NewReader(raw), "application/json"
		}
		if err := c.Send(ctx, method, path, ct, r, &res); err != nil {
			return err
		}
		return printJSON(out, res)
	}
	switch verb {
	case "list":
		return send(http.MethodGet, "/v1/x/compiled", nil)
	case "runs":
		return send(http.MethodGet, fn+"/runs", nil)
	case "promote":
		if *ver < 1 {
			return errors.New("give the candidate version to promote with --version N")
		}
		return send(http.MethodPost, fn+"/versions/"+strconv.Itoa(*ver)+"/promote", nil)
	case "status":
		return send(http.MethodGet, "/v1/x/compiled-runs/"+url.PathEscape(target)+"?waitMs="+strconv.Itoa(*waitMs), nil)
	case "delete":
		if err := c.Send(ctx, http.MethodDelete, fn, "", nil, nil); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Deleted.")
		return err
	case "get":
		if *pw {
			v := *ver
			if v == 0 {
				var m struct{ Manifest struct{ Version int } }
				if err := c.Send(ctx, http.MethodGet, fn, "", nil, &m); err != nil {
					return err
				}
				v = m.Manifest.Version
			}
			// The Playwright route answers text; fetch it raw.
			var ts string
			if err := sendText(ctx, c.Base, c.Key, fn+"/versions/"+strconv.Itoa(v)+"/playwright", &ts); err != nil {
				return err
			}
			if *file != "" {
				return safefile.WriteAtomic(*file, []byte(ts), 0o644) // the file the user names
			}
			_, err := io.WriteString(out, ts)
			return err
		}
		path := fn
		if *ver > 0 {
			path = fn + "/versions/" + strconv.Itoa(*ver)
		}
		if *file != "" {
			if err := c.Send(ctx, http.MethodGet, path, "", nil, &res); err != nil {
				return err
			}
			return safefile.WriteAtomic(*file, res, 0o644) // the file the user names
		}
		return send(http.MethodGet, path, nil)
	case "run":
		p := map[string]any{}
		if *paramsJSON != "" {
			if err := json.Unmarshal([]byte(*paramsJSON), &p); err != nil {
				return fmt.Errorf("--params: %w", err)
			}
		}
		for _, kv := range params {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fmt.Errorf("--param %q: want NAME=VALUE", kv)
			}
			var x any
			if json.Unmarshal([]byte(v), &x) == nil {
				if _, isStr := x.(string); !isStr {
					p[k] = x // numbers, booleans and arrays keep their type
					continue
				}
			}
			p[k] = v
		}
		return send(http.MethodPost, fn+"/run", map[string]any{"params": p, "version": *ver, "sessionId": *session, "repair": *repair, "hold": *hold, "waitMs": *waitMs})
	case "repair":
		m := map[string]string{}
		for _, kv := range maps {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("--map %q: want OUT=FROM", kv)
			}
			m[k] = v
		}
		n := 0
		for _, set := range []bool{*selector != "", len(m) > 0, *abort} {
			if set {
				n++
			}
		}
		if n != 1 {
			return errors.New("give one of --selector, --map or --abort")
		}
		return send(http.MethodPost, "/v1/x/compiled-runs/"+url.PathEscape(target)+"/repair", map[string]any{"selector": *selector, "map": m, "abort": *abort, "waitMs": *waitMs})
	}
	return errors.New(compileUsage)
}

func sendText(ctx context.Context, base, key, path string, dst *string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil) // #nosec G704 -- base is the user's configured OpenBase server
	if err != nil {
		return err
	}
	req.Header.Set("X-BB-API-Key", key)
	res, err := http.DefaultClient.Do(req) // #nosec G704 -- base is the user's configured OpenBase server
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var e struct{ Message string }
		_ = json.Unmarshal(data, &e)
		return fmt.Errorf("%s: %s", res.Status, e.Message)
	}
	*dst = string(data)
	return nil
}
