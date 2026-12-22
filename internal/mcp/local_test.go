// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package mcp

import (
	"errors"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every server tool is served locally or named in RemoteOnly with why it
// needs a server, so local mode never silently drops one.
func TestLocalToolsCoverEveryServerTool(t *testing.T) {
	l, err := newLocal(LocalOptions{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range l.order {
		_, remote := RemoteOnly[name]
		served := localTools[name] || localOwn[name]
		if served == remote {
			t.Errorf("%s: served locally %v, remote-only %v; it must be exactly one", name, served, remote)
		}
	}
	t.Logf("server tools %d: %d served locally, %d remote-only", len(l.order), len(localTools)+len(localOwn), len(l.order)-len(localTools)-len(localOwn))
	for name := range localTools {
		if l.tools[name] == nil {
			t.Errorf("localTools names %s, which the server does not register", name)
		}
	}
}

func localListed(t *testing.T, o LocalOptions) []string {
	t.Helper()
	l, err := newLocal(o)
	if err != nil {
		t.Fatal(err)
	}
	ct, st := sdk.NewInMemoryTransports()
	ctx := t.Context()
	if _, err := l.srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	var names []string
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// With no server, local mode lists the page tools and openbase_status; a
// server tool called by name says what it needs and how to get it.
func TestLocalListsPageToolsAndExplainsTheRest(t *testing.T) {
	names := localListed(t, LocalOptions{Dir: t.TempDir()})
	want := []string{statusName}
	for n := range localTools {
		want = append(want, n)
	}
	for n := range localOwn {
		want = append(want, n)
	}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("local tools:\n got %v\nwant %v", names, want)
	}
	withServer := localListed(t, LocalOptions{Dir: t.TempDir(), Remote: &BridgeOptions{BaseURL: "http://127.0.0.1:1", APIKey: "k"}})
	for _, n := range []string{"record_flow", "verify_run", "navigate"} {
		if !slices.Contains(withServer, n) {
			t.Errorf("with a server configured, %s is not listed", n)
		}
	}
	t.Logf("tools listed: local %d, local with a server %d", len(names), len(withServer))

	l, err := newLocal(LocalOptions{Dir: t.TempDir(), Mode: ModeLocal})
	if err != nil {
		t.Fatal(err)
	}
	ct, st := sdk.NewInMemoryTransports()
	if _, err := l.srv.Connect(t.Context(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "record_flow", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	text := contentText(res)
	if !res.IsError || !strings.Contains(text, "record_flow needs an OpenBase server") || !strings.Contains(text, "encoded and stored by the server") || !strings.Contains(text, "OPENBASE_URL") || !strings.Contains(text, "OPENBASE_MODE=local") {
		t.Fatalf("record_flow in local mode: %v %s", res.IsError, text)
	}
	if m, _ := res.Meta["openbase"].(map[string]any); m["mode"] != "local" {
		t.Fatalf("meta: %v", res.Meta)
	}
}

// A server tool whose server does not answer fails with the reason and the
// fix, marked remote.
func TestLocalServerToolWithDeadServer(t *testing.T) {
	l, err := newLocal(LocalOptions{Dir: t.TempDir(), Remote: &BridgeOptions{BaseURL: "http://127.0.0.1:1", APIKey: "k"}})
	if err != nil {
		t.Fatal(err)
	}
	ct, st := sdk.NewInMemoryTransports()
	if _, err := l.srv.Connect(t.Context(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "verify_run", Arguments: map[string]any{"check": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	text := contentText(res)
	if !res.IsError || !strings.Contains(text, "did not answer") || !strings.Contains(text, "openbase up") || !strings.Contains(text, "mode: remote") {
		t.Fatalf("verify_run with a dead server: %s", text)
	}
}

func TestChooseMode(t *testing.T) {
	up := func(string) bool { return true }
	down := func(string) bool { return false }
	noBrowser := errors.New("no Chrome")
	cases := []struct {
		name string
		in   ModeInput
		want string
	}{
		{"default, nothing configured", ModeInput{GOOS: "windows", Desktop: true}, ModeLocal},
		{"dev machine with a server configured", ModeInput{GOOS: "windows", Desktop: true, RemoteURL: "https://ob.example.com", Answers: up}, ModeLocal},
		{"dev machine with a loopback tunnel to a server", ModeInput{GOOS: "windows", Desktop: true, RemoteURL: "http://127.0.0.1:20000", Answers: up}, ModeLocal},
		{"linux desktop with a local server", ModeInput{GOOS: "linux", Desktop: true, RemoteURL: "http://127.0.0.1:8080", Answers: up}, ModeLocal},
		{"server box", ModeInput{GOOS: "linux", RemoteURL: "http://127.0.0.1:8080", Answers: up}, ModeRemote},
		{"server box, localhost", ModeInput{GOOS: "linux", RemoteURL: "http://localhost:8080", Answers: up}, ModeRemote},
		{"server box whose server is down", ModeInput{GOOS: "linux", RemoteURL: "http://127.0.0.1:8080", Answers: down}, ModeLocal},
		{"headless linux, remote server", ModeInput{GOOS: "linux", RemoteURL: "https://ob.example.com", Answers: up}, ModeLocal},
		{"no browser, server configured", ModeInput{GOOS: "linux", Desktop: true, RemoteURL: "https://ob.example.com", BrowserErr: noBrowser}, ModeRemote},
		{"no browser, no server", ModeInput{GOOS: "linux", BrowserErr: noBrowser}, ModeLocal},
		{"forced remote", ModeInput{Setting: ModeRemote, GOOS: "windows", Desktop: true}, ModeRemote},
		{"forced local on a server box", ModeInput{Setting: ModeLocal, GOOS: "linux", RemoteURL: "http://127.0.0.1:8080", Answers: up}, ModeLocal},
	}
	for _, c := range cases {
		got, why := ChooseMode(c.in)
		if got != c.want || why == "" {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
	// The probe is only made where it can matter: never on a desktop.
	ChooseMode(ModeInput{GOOS: "windows", Desktop: true, RemoteURL: "http://127.0.0.1:8080", Answers: func(string) bool { t.Error("probed on a desktop"); return true }})
}

// Local files are refused unless LocalOptions.Files allows them.
func TestLocalFileRefused(t *testing.T) {
	l, err := newLocal(LocalOptions{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.fileRefused("view-source:file:///etc/passwd"); !errors.Is(err, errLocalFile) {
		t.Fatalf("got %v", err)
	}
	if err := l.fileRefused("https://a.test/"); err != nil {
		t.Fatal(err)
	}
	l.o.Files = true
	if err := l.fileRefused("file:///etc/passwd"); err != nil {
		t.Fatalf("with Files: %v", err)
	}
}
