// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/afterfault/openbase/internal/wire"
)

const explainUsage = `usage: openbase explain-slow SESSION_ID [--step N|slowest] [--from TIME] [--to TIME] [--json]

Explains where a session's time went: network by phase and host, main-thread
work, the browser answering CDP and OpenBase's own overhead, and flags
stalls, request bursts, long time to first byte and slow DNS. Phase detail
needs a session created with browserSettings.wireTiming; steps need
browserSettings.logSession`

const resourceMapsUsage = `usage: openbase resource-maps create (--har FILE | --manifest FILE | --dir DIR | --session ID) [--name NAME]
       openbase resource-maps list
       openbase resource-maps delete ID

A resource map holds stored responses a session can be answered from
(browserSettings.resourceMap), for deterministic runs`

// observeFlags parses the observability flags a session-creating command takes.
type observeFlags struct {
	mapID, mapMode             string
	wireTiming, stats, botAuth bool
	safeActions                string
}

func (o *observeFlags) register(f *flag.FlagSet) {
	f.StringVar(&o.mapID, "resource-map", "", "answer the session's requests from this resource map")
	f.StringVar(&o.mapMode, "resource-map-mode", "", "strict (default with --resource-map), passthrough, or record (capture a new map)")
	f.BoolVar(&o.wireTiming, "wire-timing", false, "record per-phase network timing (openbase explain-slow)")
	f.BoolVar(&o.stats, "stats", false, "record the session stats timeline")
	f.BoolVar(&o.botAuth, "bot-auth", false, "sign requests with the project's Web Bot Auth key (openbase botauth)")
	f.StringVar(&o.safeActions, "safe-actions", "", "hold (wait for openbase actions approve or reject) or block state-changing requests")
}

// settings returns the browserSettings fields the flags ask for.
func (o *observeFlags) settings() (map[string]any, error) {
	bs := map[string]any{}
	mode := o.mapMode
	if mode == "" && o.mapID != "" {
		mode = "strict"
	}
	switch {
	case mode == "":
	case mode == "record" && o.mapID == "":
	case (mode == "strict" || mode == "passthrough") && o.mapID != "":
	default:
		return nil, errors.New("--resource-map-mode record takes no --resource-map; strict and passthrough need one")
	}
	if mode != "" {
		bs["resourceMap"] = map[string]any{"id": o.mapID, "mode": mode}
	}
	if o.wireTiming {
		bs["wireTiming"] = true
	}
	if o.stats {
		bs["statsTimeline"] = true
	}
	if o.botAuth {
		bs["botAuth"] = map[string]any{"enabled": true}
	}
	switch o.safeActions {
	case "", "off":
	case "hold", "block":
		bs["safeActions"] = map[string]any{"mode": o.safeActions}
	default:
		return nil, errors.New("--safe-actions must be hold, block or off")
	}
	return bs, nil
}

func explainCommand(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("explain-slow", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	step := f.String("step", "", "one journaled CDP command: N (1-based) or slowest")
	from := f.String("from", "", "window start (RFC 3339 or Unix ms)")
	to := f.String("to", "", "window end (RFC 3339 or Unix ms)")
	asJSON := f.Bool("json", false, "print the report as JSON")
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(explainUsage)
	}
	id := args[0]
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return errors.New(explainUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	q := url.Values{}
	for k, v := range map[string]string{"step": *step, "from": *from, "to": *to} {
		if v != "" {
			q.Set(k, v)
		}
	}
	var rep wire.Report
	if err := c.Send(ctx, http.MethodGet, "/v1/x/sessions/"+url.PathEscape(id)+"/explain-slow?"+q.Encode(), "", nil, &rep); err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	_, err = fmt.Fprintln(out, rep.Text())
	return err
}

type resourceMapInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Source  string `json:"source"`
	Entries int    `json:"entries"`
	Bytes   int64  `json:"bytes"`
	Skipped int    `json:"skipped"`
}

func resourceMapsCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(resourceMapsUsage)
	}
	c, err := apiClient()
	if err != nil {
		return err
	}
	switch {
	case args[0] == "list" && len(args) == 1:
		var list []resourceMapInfo
		if err := c.Send(ctx, http.MethodGet, "/v1/x/resource-maps", "", nil, &list); err != nil {
			return err
		}
		tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tNAME\tSOURCE\tENTRIES\tBYTES")
		for _, m := range list {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\n", m.ID, m.Name, m.Source, m.Entries, m.Bytes)
		}
		return tw.Flush()
	case args[0] == "delete" && len(args) == 2:
		if err := c.Send(ctx, http.MethodDelete, "/v1/x/resource-maps/"+url.PathEscape(args[1]), "", nil, nil); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "Deleted resource map %s.\n", args[1])
		return err
	case args[0] != "create":
		return errors.New(resourceMapsUsage)
	}
	f := flag.NewFlagSet("resource-maps create", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	har := f.String("har", "", "HAR file")
	manifest := f.String("manifest", "", "JSON manifest file (bodies inline as bodyText)")
	dir := f.String("dir", "", "directory with manifest.json and body files")
	session := f.String("session", "", "session created with --resource-map-mode record")
	name := f.String("name", "", "name of the map")
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return errors.New(resourceMapsUsage)
	}
	given := 0
	for _, v := range []string{*har, *manifest, *dir, *session} {
		if v != "" {
			given++
		}
	}
	if given != 1 {
		return errors.New(resourceMapsUsage)
	}
	var (
		body  io.Reader
		ctype = "application/json"
	)
	switch {
	case *har != "" || *manifest != "":
		file := *har + *manifest
		raw, err := os.ReadFile(file) // #nosec G304 -- the user names the file to upload
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	case *dir != "":
		archive, err := tarDirectory(*dir)
		if err != nil {
			return err
		}
		body, ctype = bytes.NewReader(archive), "application/gzip"
	default:
		raw, _ := json.Marshal(map[string]string{"sessionId": *session})
		body = bytes.NewReader(raw)
	}
	q := url.Values{}
	if *name != "" {
		q.Set("name", *name)
	}
	var m resourceMapInfo
	if err := c.Send(ctx, http.MethodPost, "/v1/x/resource-maps?"+q.Encode(), ctype, body, &m); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Created resource map %s: %d entries, %d bytes (%d skipped).\n", m.ID, m.Entries, m.Bytes, m.Skipped)
	return err
}

// tarDirectory packs dir (regular files only, no symlinks) as tar.gz.
func tarDirectory(dir string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", filepath.Join(dir, name))
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(name), Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = gz.Close()
	}
	return buf.Bytes(), err
}
