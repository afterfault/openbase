// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package compile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/safeexec"
	"github.com/afterfault/openbase/internal/store"
)

// CallerRepairer pauses the run in the database and waits for the caller
// to answer (POST /v1/x/compiled-runs/{id}/repair or the repair_step MCP
// tool).
type CallerRepairer struct {
	DB      *store.Store
	Project string
	Run     string
	Timeout time.Duration
	// Poll is how often the answer is checked (default 300 ms).
	Poll time.Duration
}

// ErrNoAnswer is returned when no repair came in time.
var ErrNoAnswer = errors.New("no repair came in time")

// Repair stores the need on the paused run and waits for the caller's answer.
func (c CallerRepairer) Repair(ctx context.Context, n Need) (Fix, error) {
	need, _ := json.Marshal(n)
	if err := c.DB.PauseCompiledRun(ctx, c.Project, c.Run, n.Step, need); err != nil {
		return Fix{}, err
	}
	timeout, poll := c.Timeout, c.Poll
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	if poll <= 0 {
		poll = 300 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	for {
		raw, err := c.DB.TakeCompiledAnswer(ctx, c.Project, c.Run)
		if err != nil {
			return Fix{}, err
		}
		if raw != nil {
			var f Fix
			if err := json.Unmarshal(raw, &f); err != nil {
				return Fix{}, err
			}
			return f, nil
		}
		if time.Now().After(deadline) {
			_ = c.DB.ResumeCompiledRun(context.WithoutCancel(ctx), c.Project, c.Run)
			return Fix{}, ErrNoAnswer
		}
		select {
		case <-ctx.Done():
			_ = c.DB.ResumeCompiledRun(context.WithoutCancel(ctx), c.Project, c.Run)
			return Fix{}, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// CommandRepairer asks a local program (an operator's choice, such as
// claude -p) for the repair: the prompt goes to its standard input and the
// last JSON object it prints is the answer.
type CommandRepairer struct {
	Program safeexec.Program
	Args    []string
	Timeout time.Duration
	// Env names server environment variables the command also gets; it
	// otherwise gets only those a program needs to run (repairEnv).
	Env []string
	// Slots, when set, bounds how many repairs run at once: a repair waits
	// up to slotWait for one.
	Slots chan struct{}
}

// slotWait is how long a repair waits for a free slot.
const slotWait = 30 * time.Second

// repairEnv are the variables a repair command gets: page text goes into
// its prompt, so it never sees the server's keys or database address.
var repairEnv = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ", "TMPDIR", "TERM",
	"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
	"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "HOMEDRIVE", "HOMEPATH"}

func commandEnv(extra []string) []string {
	seen := map[string]bool{}
	var env []string
	for _, n := range append(slices.Clone(repairEnv), extra...) {
		if n == "" || seen[strings.ToUpper(n)] {
			continue
		}
		seen[strings.ToUpper(n)] = true
		if v, ok := os.LookupEnv(n); ok {
			env = append(env, n+"="+v)
		}
	}
	return env
}

// maxRepairOutput bounds what a repair command may print.
const maxRepairOutput = 1 << 20

// Repair runs the command with the problem on its standard input.
func (c CommandRepairer) Repair(ctx context.Context, n Need) (Fix, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	if c.Slots != nil {
		t := time.NewTimer(slotWait)
		select {
		case c.Slots <- struct{}{}:
			t.Stop()
			defer func() { <-c.Slots }()
		case <-t.C:
			return Fix{}, errors.New("the server is running as many repairs as it allows; try again later")
		case <-ctx.Done():
			t.Stop()
			return Fix{}, ctx.Err()
		}
	}
	// It runs in an empty directory of its own, removed after.
	dir, err := os.MkdirTemp("", "openbase-repair-")
	if err != nil {
		return Fix{}, fmt.Errorf("the repair command's directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := c.Program.Command(ctx, c.Args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(Prompt(n))
	var out limited
	out.max = maxRepairOutput
	cmd.Stdout = &out
	cmd.Stderr = nil
	cmd.Env = commandEnv(c.Env)
	// A child the command started can hold its output open after the
	// timeout kills it: stop waiting for it.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return Fix{}, fmt.Errorf("the repair command failed: %w", err)
	}
	return ParseFix(out.String())
}

type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// Prompt is the text a repair command gets.
func Prompt(n Need) string {
	var sb strings.Builder
	sb.WriteString("A compiled browser function stopped working at one step. Repair only this step.\n\n")
	fmt.Fprintf(&sb, "Function: %s (version %d)\nStep %s: %s\nAction: %s\nProblem: %s\n", n.Function, n.Version, n.Step, n.Intent, n.Action, n.Problem)
	if n.URL != "" {
		fmt.Fprintf(&sb, "Page: %s\n", n.URL)
	}
	if n.Selector != "" {
		fmt.Fprintf(&sb, "Old selector: %s\n", n.Selector)
	}
	if len(n.Tried) > 1 {
		fmt.Fprintf(&sb, "Also tried: %s\n", strings.Join(n.Tried[1:], " | "))
	}
	if len(n.Expected) > 0 {
		fmt.Fprintf(&sb, "\nExpected answer fields: %s\nFields the answer has now: %s\n", strings.Join(n.Expected, ", "), strings.Join(n.Got, ", "))
	}
	if n.Snapshot != "" {
		sb.WriteString("\nThe page now (accessibility snapshot; refs like e12 are not selectors):\n")
		sb.WriteString(n.Snapshot)
		sb.WriteString("\n")
	}
	sb.WriteString("\n" + n.Answer + "\nPrint only the JSON object.\n")
	return sb.String()
}

// ParseFix reads the last JSON object in a repairer's answer.
func ParseFix(text string) (Fix, error) {
	if len(text) > 16<<10 {
		text = text[len(text)-16<<10:]
	}
	// Bounded: a few closing braces from the end, a few openings before each.
	ends := 0
	for end := strings.LastIndex(text, "}"); end >= 0 && ends < 32; end = strings.LastIndex(text[:end], "}") {
		ends++
		starts := 0
		for start := strings.LastIndex(text[:end], "{"); start >= 0 && starts < 64; start = strings.LastIndex(text[:start], "{") {
			starts++
			var f Fix
			dec := json.NewDecoder(strings.NewReader(text[start : end+1]))
			dec.DisallowUnknownFields()
			if dec.Decode(&f) == nil && (f.Selector != "" || len(f.Map) > 0 || f.Abort) {
				return f, nil
			}
		}
	}
	return Fix{}, errors.New("the repair command printed no answer")
}
