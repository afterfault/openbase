// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package connect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/version"
)

// CheckResult is what Check found.
type CheckResult struct {
	Tools     int
	SessionID string
}

type headerTransport struct {
	headers map[string]string
	base    http.RoundTripper
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.headers {
		r.Header.Set(k, v)
	}
	return t.base.RoundTrip(r)
}

// Check starts the server the way an MCP client would (the command with its
// environment, or the URL with its headers), lists its tools and opens and
// releases one browser session through it. A stdio server runs prog, which
// the caller chose (safeexec): Check never runs a command just because a
// config file names it.
func Check(ctx context.Context, s Server, prog safeexec.Program) (CheckResult, error) {
	var res CheckResult
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var t sdk.Transport
	var stderr bytes.Buffer
	if s.HTTP() {
		t = &sdk.StreamableClientTransport{Endpoint: s.URL, MaxRetries: -1, HTTPClient: &http.Client{
			Transport: headerTransport{headers: s.Headers, base: http.DefaultTransport},
		}}
	} else {
		if prog.IsZero() {
			return res, errors.New("no program was chosen to run this server")
		}
		cmd := prog.Command(ctx, s.Args...)
		cmd.Env = os.Environ()
		for k, v := range s.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Stderr = &stderr
		t = &sdk.CommandTransport{Command: cmd}
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "openbase-connect-check", Version: version.Version}, nil)
	session, err := client.Connect(ctx, t, nil)
	if err != nil {
		return res, explain("could not start the MCP server", err, &stderr)
	}
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		return res, explain("tools/list failed", err, &stderr)
	}
	res.Tools = len(tools.Tools)
	// The core profile, openbase mcp's default, leaves session_create out of
	// its list (page tools start a session); it still answers by name.
	want := map[string]bool{"navigate": false, "session_release": false}
	for _, tool := range tools.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
		}
	}
	for name, ok := range want {
		if !ok {
			return res, fmt.Errorf("the server does not offer %s; is it OpenBase?", name)
		}
	}
	text, err := call(ctx, session, "session_create")
	if err != nil {
		return res, explain("session_create failed", err, &stderr)
	}
	res.SessionID = firstField(text)
	if _, err = call(ctx, session, "session_release"); err != nil {
		return res, explain("session_release failed", err, &stderr)
	}
	return res, nil
}

func call(ctx context.Context, s *sdk.ClientSession, name string) (string, error) {
	r, err := s.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: map[string]any{}})
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*sdk.TextContent); ok {
			text.WriteString(t.Text)
		}
	}
	if r.IsError {
		return "", errors.New(strings.TrimSpace(text.String()))
	}
	return text.String(), nil
}

// firstField finds the session ID in session_create's reply ("Session <id> ...").
func firstField(text string) string {
	for _, f := range strings.Fields(text) {
		f = strings.Trim(f, ".,:;()")
		if len(f) == 36 && strings.Count(f, "-") == 4 {
			return f
		}
	}
	return ""
}

func explain(what string, err error, stderr *bytes.Buffer) error {
	msg := strings.TrimSpace(stderr.String())
	if len(msg) > 2000 {
		msg = msg[len(msg)-2000:]
	}
	if msg != "" {
		return fmt.Errorf("%s: %w\nserver output:\n%s", what, err, msg)
	}
	return fmt.Errorf("%s: %w", what, err)
}
