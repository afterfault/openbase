// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package compile turns a recorded agent run into a compiled function: a
// typed, parameterized program that repeats the run's workflow with durable
// locators and, where a step's effect is a plain API call, by calling that
// API from inside the page. Compiled functions run with no model in the
// loop; when a step stops working they pause at that step and ask for a
// repair of that step alone (docs/compile.md).
package compile

import (
	"time"

	"github.com/afterfault/openbase/internal/browser"
)

// Format names the manifest layout.
const Format = "openbase.compiled/v1"

// Manifest is one version of a compiled function.
type Manifest struct {
	Format    string  `json:"format"`
	Name      string  `json:"name"`
	Version   int     `json:"version"`
	Origin    string  `json:"origin"`
	SourceRun string  `json:"sourceRun"`
	Task      string  `json:"task,omitempty"`
	Inputs    *Schema `json:"inputs"`
	Output    *Schema `json:"output"`
	Steps     []Step  `json:"steps"`
}

// Step actions.
const (
	ActGoto    = "goto"
	ActClick   = "click"
	ActHover   = "hover"
	ActFill    = "fill"
	ActType    = "type"
	ActSelect  = "select"
	ActPress   = "press"
	ActFetch   = "fetch"
	ActExtract = "extract"
	ActQuery   = "query"
	ActWait    = "wait"
)

// Step modes.
const (
	ModeUI       = "ui"
	ModeProtocol = "protocol"
)

// Step is one step of a compiled function.
type Step struct {
	ID     string `json:"id"`
	Intent string `json:"intent"`
	Action string `json:"action"`
	Mode   string `json:"mode"`
	// URL is a goto's address, a template that may hold {{param}}.
	URL     string   `json:"url,omitempty"`
	Locator *Locator `json:"locator,omitempty"`
	// Value is what fill and type enter; Values what select chooses.
	Value  string   `json:"value,omitempty"`
	Values []string `json:"values,omitempty"`
	Key    string   `json:"key,omitempty"`
	Submit bool     `json:"submit,omitempty"`
	// Format and Scope are an extract's (markdown or text; main or full);
	// Attrs and Limit a query's; Text the text a wait waits for.
	Format string   `json:"format,omitempty"`
	Scope  string   `json:"scope,omitempty"`
	Attrs  []string `json:"attrs,omitempty"`
	Limit  int      `json:"limit,omitempty"`
	Text   string   `json:"text,omitempty"`
	// Request is the call a protocol step makes from inside the page.
	Request *Request `json:"request,omitempty"`
	// Expect is the call the step's action makes (ui) or its answer
	// (protocol): the status and the response shape to check.
	Expect *Expect `json:"expect,omitempty"`
	// Map renames response fields to the names the output keeps
	// (output path: response path), set by a repair.
	Map map[string]string `json:"map,omitempty"`
	// Fallback is the page interaction a protocol step stands for, run
	// when the call fails (a token the call needs went stale, a 4xx).
	Fallback []Step `json:"fallback,omitempty"`
	// Result marks the step whose data the function returns.
	Result bool `json:"result,omitempty"`
	// Mutating steps change data on the site. They are never repaired
	// automatically unless the session holds state-changing requests.
	Mutating bool `json:"mutating,omitempty"`
	// Source is the recorded step it came from; Folds the recorded steps
	// a protocol step replaces.
	Source int   `json:"source,omitempty"`
	Folds  []int `json:"folds,omitempty"`
}

// Locator finds a step's element. Selector uses the selector forms the
// browser tools accept (role=button[name="Save"][exact], text="Sign in",
// input[placeholder="Search"]); Kind says which durable property it uses.
type Locator struct {
	Kind     string `json:"kind"`
	Selector string `json:"selector"`
	// Role is the role of the element the step was recorded on: a
	// repaired selector must find an element of the same role.
	Role      string    `json:"role,omitempty"`
	Fallbacks []Locator `json:"fallbacks,omitempty"`
	// Was lists the selectors earlier versions used, newest first.
	Was []string `json:"was,omitempty"`
}

// Request is a call template. Placeholders: {{param}} and {{param|num}}
// for inputs, {{fresh:meta:NAME}}, {{fresh:input:NAME}} and
// {{fresh:cookie:NAME}} for page values read again on every run.
type Request struct {
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers,omitempty"`
	BodyKind string            `json:"bodyKind,omitempty"`
	Body     string            `json:"body,omitempty"`
}

// Expect is a call to watch for and what its answer must look like.
type Expect struct {
	Method string  `json:"method"`
	URL    string  `json:"url"` // the call's URL without its query string
	Status int     `json:"status,omitempty"`
	Schema *Schema `json:"schema,omitempty"`
}

// Capture is what a recorded step keeps for compiling: the elements it
// acted on and the API calls the page made since the previous step. It is
// stored in the step's output under "capture".
type Capture struct {
	Targets []Target `json:"targets,omitempty"`
	Calls   []Call   `json:"calls,omitempty"`
	// Nav says the step loaded a new document; URL is the page's address
	// after the step.
	Nav bool   `json:"nav,omitempty"`
	URL string `json:"url,omitempty"`
	// NavMethod is the method of the document the step loaded when it was
	// not GET (a form post): the step changes data.
	NavMethod string `json:"navMethod,omitempty"`
}

// Target is an element a step acted on.
type Target struct {
	browser.Element
	// Typed is the id of the value typed or chosen (t1, t2...); the value
	// itself is never stored. Kind is what it looked like: text, number,
	// email, date, url.
	Typed  string `json:"typed,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Secret bool   `json:"secret,omitempty"`
}

// Call is an XHR or fetch request the page made, as a template: values the
// agent typed are {{t1}} placeholders, page tokens are {{fresh:...}}, and
// the response is kept as its shape only.
type Call struct {
	At       time.Time         `json:"at"`
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Type     string            `json:"type,omitempty"`
	Status   int               `json:"status"`
	Mime     string            `json:"mime,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	BodyKind string            `json:"bodyKind,omitempty"`
	Body     string            `json:"body,omitempty"`
	// GraphQL is the operation type of a GraphQL request.
	GraphQL string `json:"graphql,omitempty"`
	// Opaque says why the call cannot be repeated from a template (a
	// credential header, a personal value); such a call stays a page step.
	Opaque   []string `json:"opaque,omitempty"`
	Response *Schema  `json:"response,omitempty"`
	// BodyShape is the request body's field types, kept in place of the
	// body by a run recorded without compile capture (ShapeCall).
	BodyShape *Schema `json:"bodyShape,omitempty"`
}
