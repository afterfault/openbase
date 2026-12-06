// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// WebMCP (the W3C Web Machine Learning Community Group's draft,
// document.modelContext) lets a page declare tools: a name, a description,
// a JSON Schema for the input and a function that runs it. Agents can call
// them instead of clicking through the page (docs/webmcp.md).
//
// Chromium reports the tools a page registers through the experimental
// WebMCP CDP domain and runs them with WebMCP.invokeTool. The domain is
// enabled on every tab as it is attached: it changes nothing a page can see,
// so pages whose origin trial exposes the API are found in any session. A
// browser without the domain can be given a small polyfill instead (the
// shim, ShimMode), whose tools are read and run through the page's own
// document.modelContext.getTools and executeTool.

// ShimMode says when a connection installs the WebMCP polyfill.
type ShimMode int

const (
	// ShimOff never installs it.
	ShimOff ShimMode = iota
	// ShimAuto installs it in tabs whose browser has no WebMCP CDP domain.
	ShimAuto
	// ShimAlways installs it in every tab. The polyfill steps aside on a
	// page where the browser exposes document.modelContext itself.
	ShimAlways
)

// SetWebMCPShim sets when the driver's connections install the WebMCP
// polyfill. Set it before the first Get.
func (d *Driver) SetWebMCPShim(m ShimMode) { d.shim = m }

//go:embed webmcp_shim.js
var webmcpShim string

// Bounds on what a page can make a connection keep: a page declares its
// tools, so their number and size are the page's choice.
const (
	maxSiteTools      = 200
	maxToolText       = 4 << 10
	maxToolSchema     = 64 << 10
	maxToolAnswers    = 32
	maxToolOutputKeep = 256 << 10
)

// SiteTool is a tool a page declared. Every text field comes from the page.
type SiteTool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	// ReadOnly, Consequential and UntrustedContent are the page's own
	// annotations (readOnlyHint, consequentialHint, untrustedContentHint).
	ReadOnly         bool `json:"readOnly,omitempty"`
	Consequential    bool `json:"consequential,omitempty"`
	UntrustedContent bool `json:"untrustedContent,omitempty"`
	// Form is a tool declared on an HTML form (toolname attribute): calling
	// it fills the form and, with toolautosubmit, submits it.
	Form bool `json:"form,omitempty"`
}

// SiteTools is what a tab's page declares.
type SiteTools struct {
	Tools []SiteTool
	// Source is how they were read: "native" (Chromium's WebMCP domain),
	// "shim" (the polyfill), or "" when the tab's browser has neither.
	Source string
	// Framed counts tools declared by embedded frames. They are not
	// offered: a frame's tools are the frame's, not the page's.
	Framed int
}

// ToolAnswer is how a tool call ended.
type ToolAnswer struct {
	// Status is Completed, Canceled or Error.
	Status string
	// Output is the tool's result as JSON (Completed only). It comes from
	// the page.
	Output json.RawMessage
	// Error says why it failed (Error only).
	Error string
}

// siteTool is a tool the WebMCP domain reported.
type siteTool struct {
	SiteTool
	frameID, toolID string
}

// webmcpState is a tab's WebMCP state. b.mu guards it.
type webmcpState struct {
	// supported: the tab's browser answered WebMCP.enable.
	supported bool
	// shim: the polyfill is installed for the tab's new documents.
	shim  bool
	tools []siteTool
	// answers holds results that came before their caller waited for them;
	// waits are the callers waiting.
	answers map[string]ToolAnswer
	waits   map[string]chan ToolAnswer
}

// cdpTool is a tool as the WebMCP domain reports it.
type cdpTool struct {
	ToolID      string          `json:"toolId"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	FrameID     string          `json:"frameId"`
	BackendNode int64           `json:"backendNodeId"`
	Annotations *struct {
		ReadOnly         bool `json:"readOnly"`
		Consequential    bool `json:"consequential"`
		UntrustedContent bool `json:"untrustedContent"`
	} `json:"annotations"`
}

// enableWebMCP turns on the WebMCP domain for a tab, and installs the shim
// where the connection's mode asks for it. It never fails the tab: a browser
// without the domain just has no native tools.
func (b *Browser) enableWebMCP(ctx context.Context, tab *Tab, step time.Duration) {
	cctx, cancel := context.WithTimeout(ctx, step)
	err := b.c.call(cctx, tab.session, "WebMCP.enable", nil, nil)
	cancel()
	b.mu.Lock()
	tab.wm.supported = err == nil
	shim := b.shim == ShimAlways || (b.shim == ShimAuto && err != nil)
	already := tab.wm.shim
	b.mu.Unlock()
	if !shim || already {
		return
	}
	cctx, cancel = context.WithTimeout(ctx, step)
	err = b.c.call(cctx, tab.session, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": webmcpShim}, nil)
	cancel()
	if err != nil {
		b.logger.Debug("webmcp shim", "tab", tab.ID, "err", err)
		return
	}
	b.mu.Lock()
	tab.wm.shim = true
	b.mu.Unlock()
}

// webmcpEvent handles a WebMCP domain event. b.mu is held.
func (b *Browser) webmcpEvent(tab *Tab, method string, params json.RawMessage) {
	w := &tab.wm
	switch method {
	case "WebMCP.toolsAdded":
		var p struct{ Tools []cdpTool }
		if json.Unmarshal(params, &p) != nil {
			return
		}
		for _, t := range p.Tools {
			w.remove(t.ToolID, t.FrameID, t.Name)
			if len(w.tools) >= maxSiteTools {
				continue
			}
			st := siteTool{frameID: t.FrameID, toolID: t.ToolID, SiteTool: SiteTool{
				Name: clipText(t.Name, maxToolText), Description: clipText(t.Description, maxToolText), Form: t.BackendNode != 0}}
			if len(t.InputSchema) <= maxToolSchema {
				st.InputSchema = t.InputSchema
			}
			if a := t.Annotations; a != nil {
				st.ReadOnly, st.Consequential, st.UntrustedContent = a.ReadOnly, a.Consequential, a.UntrustedContent
			}
			w.tools = append(w.tools, st)
		}
	case "WebMCP.toolsRemoved":
		var p struct {
			Tools []struct {
				ToolID  string `json:"toolId"`
				Name    string `json:"name"`
				FrameID string `json:"frameId"`
			}
		}
		if json.Unmarshal(params, &p) == nil {
			for _, t := range p.Tools {
				w.remove(t.ToolID, t.FrameID, t.Name)
			}
		}
	case "WebMCP.toolResponded":
		var p struct {
			InvocationID string          `json:"invocationId"`
			Status       string          `json:"status"`
			Output       json.RawMessage `json:"output"`
			ErrorText    string          `json:"errorText"`
			Exception    *remoteObject   `json:"exception"`
		}
		if json.Unmarshal(params, &p) != nil || p.InvocationID == "" {
			return
		}
		a := ToolAnswer{Status: p.Status, Error: p.ErrorText}
		if p.Status == "Completed" {
			a.Output = p.Output
			if len(a.Output) == 0 {
				a.Output = json.RawMessage("null")
			}
			if len(a.Output) > maxToolOutputKeep {
				a.Output, _ = json.Marshal(clipText(string(a.Output), maxToolOutputKeep))
			}
		}
		if a.Error == "" && p.Exception != nil {
			a.Error = clipText(p.Exception.text(), maxToolText)
		}
		if ch := w.waits[p.InvocationID]; ch != nil {
			delete(w.waits, p.InvocationID)
			ch <- a
			return
		}
		if w.answers == nil || len(w.answers) >= maxToolAnswers {
			w.answers = map[string]ToolAnswer{}
		}
		w.answers[p.InvocationID] = a
	}
}

// remove drops a tool: by its id when the browser gives ids, else by frame
// and name (Chromium 156 reports no ids).
func (w *webmcpState) remove(id, frame, name string) {
	out := w.tools[:0]
	for _, t := range w.tools {
		same := t.frameID == frame && t.Name == name
		if id != "" && t.toolID != "" {
			same = t.toolID == id
		}
		if !same {
			out = append(out, t)
		}
	}
	w.tools = out
}

// webmcpNavigated forgets the tools of a frame's old document. b.mu is held.
func (t *Tab) webmcpNavigated(frame string) {
	if frame == t.TargetID {
		t.wm.tools = nil
		return
	}
	out := t.wm.tools[:0]
	for _, s := range t.wm.tools {
		if s.frameID != frame {
			out = append(out, s)
		}
	}
	t.wm.tools = out
}

// SiteTools lists the tools the tab's page declares (main frame only).
func (b *Browser) SiteTools(ctx context.Context, tabID string) (SiteTools, error) {
	tab, err := b.tab(tabID)
	if err != nil {
		return SiteTools{}, err
	}
	b.mu.Lock()
	shim, supported := tab.wm.shim, tab.wm.supported
	var out SiteTools
	for _, t := range tab.wm.tools {
		if t.frameID == tab.TargetID {
			out.Tools = append(out.Tools, t.SiteTool)
		} else {
			out.Framed++
		}
	}
	b.mu.Unlock()
	if len(out.Tools) > 0 || out.Framed > 0 {
		out.Source = "native"
		return out, nil
	}
	if shim {
		tools, err := b.shimTools(ctx, tab)
		if err != nil {
			return SiteTools{}, err
		}
		return SiteTools{Tools: tools, Source: "shim"}, nil
	}
	if supported {
		out.Source = "native"
	}
	return out, nil
}

// SiteToolCount is how many tools the tab's page offers, for a line after a
// navigation. It reads only what the browser already reported, or asks the
// shim; on any error it is 0.
func (b *Browser) SiteToolCount(ctx context.Context, tabID string) int {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	st, err := b.SiteTools(ctx, tabID)
	if err != nil {
		return 0
	}
	return len(st.Tools)
}

// HasModelContext reports whether the tab's page exposes
// document.modelContext, for explaining an empty tool list.
func (b *Browser) HasModelContext(ctx context.Context, tabID string) bool {
	tab, err := b.tab(tabID)
	if err != nil {
		return false
	}
	var ok bool
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return b.eval(ctx, tab, "'modelContext' in document", &ok) == nil && ok
}

// shimTools reads the tools through the page's document.modelContext.
func (b *Browser) shimTools(ctx context.Context, tab *Tab) ([]SiteTool, error) {
	var raw []struct {
		Name        string          `json:"name"`
		Title       string          `json:"title"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
		Annotations struct {
			ReadOnly         bool `json:"readOnlyHint"`
			Consequential    bool `json:"consequentialHint"`
			UntrustedContent bool `json:"untrustedContentHint"`
		} `json:"annotations"`
	}
	// The page's own objects are copied into plain JSON here, with every
	// string cut, so a page cannot make the answer large.
	expr := fmt.Sprintf(`(async () => {
  const mc = document.modelContext;
  if (!mc || typeof mc.getTools !== "function") return [];
  const s = (v) => typeof v === "string" ? v.slice(0, %d) : "";
  const list = await mc.getTools();
  const out = [];
  for (const t of Array.from(list || []).slice(0, %d)) {
    let schema = t.inputSchema;
    if (typeof schema === "string") { try { schema = JSON.parse(schema); } catch { schema = undefined; } }
    let js; try { js = JSON.stringify(schema); } catch {}
    const a = t.annotations || {};
    out.push({name: s(t.name), title: s(t.title), description: s(t.description),
      inputSchema: js && js.length <= %d ? JSON.parse(js) : undefined,
      annotations: {readOnlyHint: !!a.readOnlyHint, consequentialHint: !!a.consequentialHint, untrustedContentHint: !!a.untrustedContentHint}});
  }
  return out;
})()`, maxToolText, maxSiteTools, maxToolSchema)
	if err := b.eval(ctx, tab, expr, &raw); err != nil {
		return nil, fmt.Errorf("read the page's tools: %w", err)
	}
	tools := make([]SiteTool, 0, len(raw))
	for _, r := range raw {
		tools = append(tools, SiteTool{Name: r.Name, Title: r.Title, Description: r.Description, InputSchema: r.InputSchema,
			ReadOnly: r.Annotations.ReadOnly, Consequential: r.Annotations.Consequential, UntrustedContent: r.Annotations.UntrustedContent})
	}
	return tools, nil
}

// ErrNoSiteTool means the page declares no tool by that name.
var ErrNoSiteTool = errors.New("no such site tool")

// CallSiteTool runs a tool the tab's page declares with input (a JSON
// object) and waits up to timeout for its answer. A call that runs out of
// time is cancelled.
func (b *Browser) CallSiteTool(ctx context.Context, tabID, name string, input json.RawMessage, timeout time.Duration) (ToolAnswer, error) {
	if len(input) == 0 || string(input) == "null" {
		input = json.RawMessage("{}")
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(input, &probe) != nil {
		return ToolAnswer{}, errors.New("arguments must be a JSON object")
	}
	tab, err := b.acquire(ctx, tabID)
	if err != nil {
		return ToolAnswer{}, err
	}
	defer b.release(tab)
	b.mu.Lock()
	var found *siteTool
	for i := range tab.wm.tools {
		if t := tab.wm.tools[i]; t.frameID == tab.TargetID && t.Name == name {
			found = &t
		}
	}
	shim := tab.wm.shim
	b.mu.Unlock()
	switch {
	case found != nil:
		return b.invokeNative(ctx, tab, *found, input, timeout)
	case shim:
		return b.invokeShim(ctx, tab, name, input, timeout)
	}
	return ToolAnswer{}, fmt.Errorf("%w %q on this page; site_tools lists the tools it declares", ErrNoSiteTool, name)
}

func (b *Browser) invokeNative(ctx context.Context, tab *Tab, t siteTool, input json.RawMessage, timeout time.Duration) (ToolAnswer, error) {
	params := map[string]any{"frameId": t.frameID, "input": input}
	if t.toolID != "" {
		params["toolId"] = t.toolID
	} else {
		params["toolName"] = t.Name
	}
	var r struct {
		InvocationID string `json:"invocationId"`
	}
	if err := b.call(ctx, tab, "WebMCP.invokeTool", params, &r); err != nil {
		return ToolAnswer{}, fmt.Errorf("call tool %q: %w", t.Name, err)
	}
	ch := make(chan ToolAnswer, 1)
	b.mu.Lock()
	if a, ok := tab.wm.answers[r.InvocationID]; ok {
		delete(tab.wm.answers, r.InvocationID)
		ch <- a
	} else {
		if tab.wm.waits == nil {
			tab.wm.waits = map[string]chan ToolAnswer{}
		}
		tab.wm.waits[r.InvocationID] = ch
	}
	dead := tab.dead
	b.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	stop := func() {
		b.mu.Lock()
		delete(tab.wm.waits, r.InvocationID)
		b.mu.Unlock()
	}
	select {
	case a := <-ch:
		return a, nil
	case <-dead:
		stop()
		return ToolAnswer{}, fmt.Errorf("%w: the page in tab %s crashed while tool %q ran; the next call reloads it", ErrCrashed, tab.ID, t.Name)
	case <-ctx.Done():
		stop()
		b.cancelInvocation(tab, r.InvocationID)
		return ToolAnswer{}, ctx.Err()
	case <-timer.C:
		stop()
		b.cancelInvocation(tab, r.InvocationID)
		return ToolAnswer{}, fmt.Errorf("tool %q did not answer within %s; the call was cancelled", t.Name, timeout)
	}
}

// cancelInvocation asks the page to stop a tool call; best effort.
func (b *Browser) cancelInvocation(tab *Tab, id string) {
	ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
	defer cancel()
	_ = b.c.call(ctx, tab.session, "WebMCP.cancelInvocation", map[string]any{"invocationId": id}, nil)
}

func (b *Browser) invokeShim(ctx context.Context, tab *Tab, name string, input json.RawMessage, timeout time.Duration) (ToolAnswer, error) {
	n, _ := json.Marshal(name)
	// name and input are JSON, which is valid JavaScript: nothing of theirs
	// runs as code.
	expr := fmt.Sprintf(`(async (name, input, ms) => {
  const mc = document.modelContext;
  if (!mc || typeof mc.getTools !== "function") return {status: "Missing"};
  const tool = Array.from(await mc.getTools() || []).find((t) => t && t.name === name);
  if (!tool) return {status: "Missing"};
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), ms);
  try {
    const stop = new Promise((_, reject) => ctl.signal.addEventListener("abort", () => reject(new Error("timed out")), {once: true}));
    let out = await Promise.race([mc.executeTool(tool, input, {signal: ctl.signal}), stop]);
    if (typeof out === "string") { try { out = JSON.parse(out); } catch {} }
    return {status: "Completed", output: out === undefined ? null : out};
  } catch (e) {
    return {status: ctl.signal.aborted ? "Canceled" : "Error", error: String((e && e.message) || e).slice(0, %d)};
  } finally { clearTimeout(timer); }
})(%s, %s, %d)`, maxToolText, n, input, timeout.Milliseconds())
	var r struct {
		Status string          `json:"status"`
		Output json.RawMessage `json:"output"`
		Error  string          `json:"error"`
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+2*time.Second)
	defer cancel()
	if err := b.eval(ctx, tab, expr, &r); err != nil {
		return ToolAnswer{}, fmt.Errorf("call tool %q: %w", name, err)
	}
	switch r.Status {
	case "Missing":
		return ToolAnswer{}, fmt.Errorf("%w %q on this page; site_tools lists the tools it declares", ErrNoSiteTool, name)
	case "Canceled":
		return ToolAnswer{}, fmt.Errorf("tool %q did not answer within %s; the call was cancelled", name, timeout)
	}
	if len(r.Output) > maxToolOutputKeep {
		r.Output, _ = json.Marshal(clipText(string(r.Output), maxToolOutputKeep))
	}
	return ToolAnswer{Status: r.Status, Output: r.Output, Error: r.Error}, nil
}
