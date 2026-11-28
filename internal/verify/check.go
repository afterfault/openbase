// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"sigs.k8s.io/yaml"
)

// MaxCheckBytes caps the size of a check file.
const MaxCheckBytes = 1 << 20

// Limits on a check, so a check file can't make a run unbounded.
const (
	maxSteps       = 200
	maxStepTimeout = 5 * time.Minute
	maxWait        = time.Minute
	defaultTimeout = 15 * time.Second
	defaultScript  = 2 * time.Minute
	maxScript      = 15 * time.Minute
)

// Check is a parsed check file: what to open, what to do there and what must
// be true afterwards.
type Check struct {
	// Name titles the proof and the PR comment.
	Name string `json:"name"`
	// URL is the target when --url is not given.
	URL string `json:"url,omitempty"`
	// Viewport is the page size in CSS pixels (default 1280x800).
	Viewport *Viewport `json:"viewport,omitempty"`
	// Timeout is the default per-step limit (default 15s).
	Timeout Duration `json:"timeout,omitempty"`
	// FailOn turns console errors or failed requests into a failed claim.
	FailOn FailOn `json:"failOn,omitzero"`
	// NotShown lists what the proof does not cover; it goes in the manifest.
	NotShown []string `json:"notShown,omitempty"`
	Steps    []Step   `json:"steps"`
}

// Viewport is a page size.
type Viewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// FailOn names the page problems that fail the run.
type FailOn struct {
	ConsoleErrors  bool `json:"consoleErrors,omitempty"`
	FailedRequests bool `json:"failedRequests,omitempty"`
}

// Step is one action. Exactly one of Goto, Click, Fill, Expect, Screenshot,
// Wait and Script is set.
type Step struct {
	// Claim starts a new claim: this step and the ones after it, up to the
	// next claim, are its evidence.
	Claim string `json:"claim,omitempty"`
	// Name labels the step in timings and logs.
	Name string `json:"name,omitempty"`

	Goto       string   `json:"goto,omitempty"`
	Click      string   `json:"click,omitempty"`
	Fill       *Fill    `json:"fill,omitempty"`
	Expect     *Expect  `json:"expect,omitempty"`
	Screenshot string   `json:"screenshot,omitempty"`
	Wait       Duration `json:"wait,omitempty"`
	Script     *Script  `json:"script,omitempty"`
	Timeout    Duration `json:"timeout,omitempty"`
}

// Fill types a value into a field. Env reads the value from an environment
// variable the command line allowed with --env.
type Fill struct {
	Selector string  `json:"selector"`
	Value    *string `json:"value,omitempty"`
	Env      string  `json:"env,omitempty"`
}

// Expect waits until the page shows something: an element matching
// Selector, Text in the page (or in that element), or, with Absent, until
// neither is there.
type Expect struct {
	Selector string `json:"selector,omitempty"`
	Text     string `json:"text,omitempty"`
	Absent   bool   `json:"absent,omitempty"`
}

// Script runs a local program against the session's CDP URL: the escape
// hatch for Playwright or Puppeteer code. It needs --allow-scripts.
type Script struct {
	Run []string `json:"run"`
}

// Duration is a time.Duration written as a Go duration string ("500ms").
type Duration time.Duration

// UnmarshalJSON reads a duration string.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("a duration is a string such as \"500ms\" or \"2s\"")
	}
	v, err := time.ParseDuration(s)
	if err != nil || v < 0 {
		return fmt.Errorf("%q is not a duration such as \"500ms\" or \"2s\"", s)
	}
	*d = Duration(v)
	return nil
}

// MarshalJSON writes a duration string.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// Kind names the step's action.
func (s Step) Kind() string {
	switch {
	case s.Goto != "":
		return "goto"
	case s.Click != "":
		return "click"
	case s.Fill != nil:
		return "fill"
	case s.Expect != nil:
		return "expect"
	case s.Screenshot != "":
		return "screenshot"
	case s.Wait != 0:
		return "wait"
	case s.Script != nil:
		return "script"
	}
	return ""
}

func (s Step) actions() int {
	n := 0
	for _, set := range []bool{s.Goto != "", s.Click != "", s.Fill != nil, s.Expect != nil, s.Screenshot != "", s.Wait != 0, s.Script != nil} {
		if set {
			n++
		}
	}
	return n
}

// Label is the step's name, or a description of its action.
func (s Step) Label() string {
	if s.Name != "" {
		return s.Name
	}
	switch s.Kind() {
	case "goto":
		return "goto " + s.Goto
	case "click":
		return "click " + s.Click
	case "fill":
		if s.Fill.Env != "" {
			return "fill " + s.Fill.Selector + " from $" + s.Fill.Env
		}
		return "fill " + s.Fill.Selector
	case "expect":
		e := s.Expect
		what := strings.TrimSpace(strings.Join([]string{e.Selector, quoteIf(e.Text)}, " "))
		if e.Absent {
			return "expect no " + what
		}
		return "expect " + what
	case "screenshot":
		return "screenshot " + s.Screenshot
	case "wait":
		return "wait " + time.Duration(s.Wait).String()
	case "script":
		return "script " + strings.Join(s.Script.Run, " ")
	}
	return "step"
}

func quoteIf(s string) string {
	if s == "" {
		return ""
	}
	return fmt.Sprintf("%q", s)
}

var (
	shotName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// reservedShots are file names the proof writes itself.
var reservedShots = map[string]bool{"failure": true}

// Parse reads a check file, YAML or JSON. Both go through one strict
// decoder: duplicate keys, unknown fields, a step with no action or two
// actions, and values out of range are errors, never ignored.
func Parse(data []byte) (*Check, error) {
	if len(data) > MaxCheckBytes {
		return nil, fmt.Errorf("the check file is over %d bytes", MaxCheckBytes)
	}
	if !utf8.Valid(data) {
		return nil, errors.New("the check file is not UTF-8 text")
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if moreDocuments(data) {
		return nil, errors.New("the check file holds more than one YAML document")
	}
	js, err := yaml.YAMLToJSONStrict(data)
	if err != nil {
		return nil, fmt.Errorf("the check file is not valid YAML or JSON: %w", err)
	}
	// encoding/json matches field names without regard to case, so Text
	// would fill text, and a second key that differs only in case would
	// silently replace the first. Every key must be exactly a field's name.
	var generic any
	if json.Unmarshal(js, &generic) == nil {
		if err = exactKeys(generic, reflect.TypeFor[Check](), "check file"); err != nil {
			return nil, err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	var c Check
	if err = dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("check file: %w", err)
	}
	if dec.More() {
		return nil, errors.New("check file: more than one document")
	}
	if err = c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

var jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()

// exactKeys checks that every object key in v is exactly the JSON name of a
// field of t, at every level.
func exactKeys(v any, t reflect.Type, where string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(jsonUnmarshaler) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		fields := map[string]reflect.Type{}
		for f := range t.Fields() {
			if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
				fields[name] = f.Type
			}
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			ft, ok := fields[k]
			if !ok {
				return fmt.Errorf("%s: unknown field %q (field names are case-sensitive)", where, k)
			}
			if err := exactKeys(m[k], ft, where+"."+k); err != nil {
				return err
			}
		}
	case reflect.Slice:
		a, ok := v.([]any)
		if !ok {
			return nil
		}
		for i, x := range a {
			if err := exactKeys(x, t.Elem(), fmt.Sprintf("%s[%d]", where, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// moreDocuments reports a YAML document marker (--- or ...) after the start
// of the file. The YAML reader keeps only the first document, so a second
// one would be silently ignored; a check file holds one.
func moreDocuments(data []byte) bool {
	content := false
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimRight(line, " \t\r")
		if t == "---" || strings.HasPrefix(t, "--- ") || t == "..." || strings.HasPrefix(t, "... ") {
			if content {
				return true
			}
			continue
		}
		if s := strings.TrimSpace(t); s != "" && !strings.HasPrefix(s, "#") {
			content = true
		}
	}
	return false
}

func (c *Check) validate() error {
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("check file: name is required")
	}
	if len(c.Steps) == 0 {
		return errors.New("check file: steps is empty")
	}
	if len(c.Steps) > maxSteps {
		return fmt.Errorf("check file: more than %d steps", maxSteps)
	}
	if c.Viewport != nil && (c.Viewport.Width < 200 || c.Viewport.Width > 3840 || c.Viewport.Height < 200 || c.Viewport.Height > 2160) {
		return errors.New("check file: viewport must be between 200x200 and 3840x2160")
	}
	if time.Duration(c.Timeout) > maxStepTimeout {
		return fmt.Errorf("check file: timeout is over %s", maxStepTimeout)
	}
	shots := map[string]bool{}
	for i, s := range c.Steps {
		where := fmt.Sprintf("check file: step %d", i+1)
		if n := s.actions(); n != 1 {
			if n == 0 {
				return fmt.Errorf("%s has no action (goto, click, fill, expect, screenshot, wait or script)", where)
			}
			return fmt.Errorf("%s has %d actions; give each step one", where, n)
		}
		if time.Duration(s.Timeout) > maxScript || (s.Script == nil && time.Duration(s.Timeout) > maxStepTimeout) {
			return fmt.Errorf("%s: timeout is too long", where)
		}
		switch s.Kind() {
		case "fill":
			if s.Fill.Selector == "" {
				return fmt.Errorf("%s: fill needs a selector", where)
			}
			if (s.Fill.Value == nil) == (s.Fill.Env == "") {
				return fmt.Errorf("%s: fill needs exactly one of value and env", where)
			}
			if s.Fill.Env != "" && !envName.MatchString(s.Fill.Env) {
				return fmt.Errorf("%s: %q is not an environment variable name", where, s.Fill.Env)
			}
		case "expect":
			if s.Expect.Selector == "" && s.Expect.Text == "" {
				return fmt.Errorf("%s: expect needs a selector, text or both", where)
			}
		case "screenshot":
			if !shotName.MatchString(s.Screenshot) || reservedShots[s.Screenshot] {
				return fmt.Errorf("%s: screenshot name %q must be lower-case letters, digits and dashes (and not \"failure\")", where, s.Screenshot)
			}
			if shots[s.Screenshot] {
				return fmt.Errorf("%s: screenshot %q is taken twice", where, s.Screenshot)
			}
			shots[s.Screenshot] = true
		case "wait":
			if time.Duration(s.Wait) > maxWait {
				return fmt.Errorf("%s: wait is over %s", where, maxWait)
			}
		case "script":
			if len(s.Script.Run) == 0 || s.Script.Run[0] == "" {
				return fmt.Errorf("%s: script.run needs a program and its arguments", where)
			}
		case "goto":
			if _, err := url.Parse(s.Goto); err != nil {
				return fmt.Errorf("%s: goto is not a URL or path", where)
			}
		}
	}
	return nil
}

// HasScripts reports whether any step runs a local program.
func (c *Check) HasScripts() bool {
	for _, s := range c.Steps {
		if s.Script != nil {
			return true
		}
	}
	return false
}

// EnvNames lists the environment variables the check's fill steps read.
func (c *Check) EnvNames() []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range c.Steps {
		if s.Fill != nil && s.Fill.Env != "" && !seen[s.Fill.Env] {
			seen[s.Fill.Env] = true
			out = append(out, s.Fill.Env)
		}
	}
	return out
}

// Resolve turns a goto value into an absolute URL against the target and
// refuses one on another origin unless allowed lists it. Only http and https
// are accepted.
func Resolve(target *url.URL, ref string, allowed []string) (*url.URL, error) {
	r, err := url.Parse(ref)
	if err != nil {
		return nil, errors.New("not a URL or path")
	}
	u := target.ResolveReference(r)
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%s URLs are not allowed; use http or https", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("URLs with a user name or password are not allowed; sign in with fill steps")
	}
	o := Origin(u)
	if o == Origin(target) {
		return u, nil
	}
	for _, a := range allowed {
		if a == o {
			return u, nil
		}
	}
	return nil, fmt.Errorf("%s is not the target's origin (%s); pass --allow-origin %s to allow it", o, Origin(target), o)
}

// Origin is scheme://host[:port] with the host lower-cased, a trailing dot
// removed and the default port dropped, so two spellings of one origin
// compare equal.
func Origin(u *url.URL) string {
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	port := u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return strings.ToLower(u.Scheme) + "://" + host
}

// ParseOrigin reads an --allow-origin value: an http(s) origin with no path.
func ParseOrigin(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(u.Host, "*?") {
		return "", fmt.Errorf("--allow-origin %q must be an origin such as https://login.example.com", s)
	}
	return Origin(u), nil
}
