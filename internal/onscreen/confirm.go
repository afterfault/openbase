// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package onscreen

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

// ConfirmRequest is what a confirmation page asks the person: may a request
// a local safe-action hold keeps (docs/local-mode.md) be sent?
type ConfirmRequest struct {
	// Action is the held request, as the daemon recorded it.
	Action contract.Action
	// Asked says who asked for the decision ("openbase b approve").
	Asked   string
	Timeout time.Duration
	// Done, when closed, ends the page without an answer: the request was
	// decided another way (its timeout).
	Done <-chan struct{}
	// TestClick "reject" clicks Reject once the page shows; "approve"
	// clicks Approve only with TestAllowClick.
	TestClick string
}

// ConfirmAnswer is the person's answer.
type ConfirmAnswer struct {
	// Decision is approve or reject; "" without an answer.
	Decision string
	// How is "approve", "reject", "timeout", "closed" (the window was
	// closed) or "decided" (Done).
	How string
}

// Confirm shows the confirmation page and waits for Approve or Reject.
// Approve counts only as a person's click (isTrusted) and only ArmDelay
// after the page was last shown and focused; closing the window, the
// timeout and Done decide nothing.
func (w *Window) Confirm(ctx context.Context, req ConfirmRequest) (ConfirmAnswer, error) {
	calls := make(chan string, 4)
	// A binding name of its own for each page: an answer to an earlier
	// page on the same window never counts for this one.
	nb := make([]byte, 8)
	_, _ = rand.Read(nb)
	binding := "__openbaseConfirm_" + hex.EncodeToString(nb)
	off, err := w.b.Expose(ctx, w.tab, binding, "", calls)
	if err != nil {
		return ConfirmAnswer{}, err
	}
	defer off()
	if err := w.b.SetContent(ctx, w.tab, confirmPage(req, binding)); err != nil {
		return ConfirmAnswer{}, fmt.Errorf("show the confirmation page: %w", err)
	}
	_ = w.b.BringToFront(ctx, w.tab)
	switch click, delay := testClick(req.TestClick); {
	case click == "reject" || click == "approve" && TestAllowClick:
		go func() {
			if !pause(ctx, delay) {
				return
			}
			if err := w.testConfirm(ctx, click); err != nil {
				select {
				case calls <- "test-click-failed: " + err.Error():
				default:
				}
			}
		}()
	case click != "":
		return ConfirmAnswer{}, fmt.Errorf("OPENBASE_TEST_CLICK=%s: a confirmation page can only be rejected this way", req.TestClick)
	}
	timeout := time.NewTimer(req.Timeout)
	defer timeout.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case p := <-calls:
			if msg, ok := strings.CutPrefix(p, "test-click-failed: "); ok {
				return ConfirmAnswer{}, errors.New(msg)
			}
			switch p {
			case "approve", "reject":
				return ConfirmAnswer{Decision: p, How: p}, nil
			}
		case <-req.Done:
			return ConfirmAnswer{How: "decided"}, nil
		case <-timeout.C:
			return ConfirmAnswer{How: "timeout"}, nil
		case <-ctx.Done():
			return ConfirmAnswer{How: "timeout"}, ctx.Err()
		case <-tick.C:
			if tabs, _ := w.b.Tabs(); len(tabs) == 0 || !w.b.Alive() {
				return ConfirmAnswer{How: "closed"}, nil
			}
		}
	}
}

// testConfirm clicks the page's own button as a test asks, through the
// input pipeline; approve waits for Approve to become active.
func (w *Window) testConfirm(ctx context.Context, click string) error {
	if click == "approve" {
		for try := 0; ; try++ {
			raw, err := w.b.Evaluate(ctx, w.tab, `document.getElementById("approve").disabled`)
			var off bool
			if err == nil && json.Unmarshal(raw, &off) == nil && !off {
				break
			}
			if try > 100 {
				return errors.New("the Approve button did not become active")
			}
			if !pause(ctx, 100*time.Millisecond) {
				return ctx.Err()
			}
		}
	}
	if _, err := w.b.Evaluate(ctx, w.tab, `document.getElementById("`+click+`").scrollIntoView({block: "center"})`); err != nil {
		return err
	}
	return w.ClickElement(ctx, `document.getElementById("`+click+`")`)
}

// confirmPage is the page's HTML. Every value of the record is escaped: a
// page the agent opened wrote much of it.
func confirmPage(req ConfirmRequest, binding string) string {
	a := req.Action
	armMS := strconv.FormatInt(ArmDelay.Milliseconds(), 10)
	esc := html.EscapeString
	var rows strings.Builder
	row := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&rows, "<dt>%s</dt><dd>%s</dd>", esc(name), esc(value))
		}
	}
	row("Request", a.Method+" "+a.URL)
	row("Site", a.Host)
	row("From page", a.PageURL)
	if a.FrameURL != a.PageURL {
		row("From frame", a.FrameURL)
	}
	row("Kind", a.ResourceType)
	row("What it does", a.Summary)
	var body strings.Builder
	if x := a.Body; x != nil {
		fmt.Fprintf(&body, "<h2>Body: %s, %d bytes</h2><table>", esc(x.Kind), x.Bytes)
		for _, f := range x.Fields {
			fmt.Fprintf(&body, "<tr><th>%s</th><td>%s</td></tr>", esc(f.Name), esc(f.Value))
		}
		body.WriteString("</table>")
		if x.Text != "" {
			fmt.Fprintf(&body, "<pre>%s</pre>", esc(x.Text))
		}
		if x.FieldsOmitted > 0 {
			fmt.Fprintf(&body, "<p class=\"note\">%d more fields are not shown.</p>", x.FieldsOmitted)
		}
		if x.TrailingData {
			body.WriteString("<p class=\"warn\">The body has data this preview did not decode: the site may read more than is shown.</p>")
		}
	}
	var warn strings.Builder
	for _, w := range a.Warnings {
		fmt.Fprintf(&warn, "<p class=\"warn\">Warning: it %s.</p>", esc(w))
	}
	expiry := ""
	if a.ExpiresAt != nil {
		what := "refused"
		if a.OnTimeout == "approve" {
			what = "SENT"
		}
		expiry = fmt.Sprintf("<p class=\"note\">With no answer it is %s automatically at %s.</p>", what, esc(a.ExpiresAt.Local().Format("15:04:05")))
	}
	return `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>OpenBase: send this request?</title>
<style>
:root { color-scheme: light; }
body { margin: 0; background: #f4f4f2; color: #1b1b1a; font: 15px/1.5 system-ui, -apple-system, "Segoe UI", sans-serif; }
main { max-width: 720px; margin: 48px auto; padding: 32px; background: #fff; border-radius: 8px; }
h1 { font-size: 21px; margin: 0 0 8px; } h2 { font-size: 15px; margin: 16px 0 8px; }
p { margin: 0 0 12px; }
dl { display: grid; grid-template-columns: max-content 1fr; gap: 4px 16px; margin: 16px 0 12px; }
dt { color: #6b6b66; } dd { margin: 0; overflow-wrap: anywhere; }
table { border-collapse: collapse; width: 100%; } th, td { text-align: left; padding: 4px 8px 4px 0; border-bottom: 1px solid #e6e6e2; overflow-wrap: anywhere; vertical-align: top; }
th { color: #6b6b66; font-weight: 400; width: 30%; }
pre { white-space: pre-wrap; overflow-wrap: anywhere; background: #f4f4f2; padding: 8px; border-radius: 6px; }
.note { color: #6b6b66; font-size: 13px; } .warn { color: #9a3412; }
.buttons { display: flex; gap: 12px; margin-top: 20px; }
button { font: 600 15px system-ui, -apple-system, "Segoe UI", sans-serif; border: 0; border-radius: 6px; padding: 10px 20px; cursor: pointer; }
#approve { background: #1f4fd1; color: #fff; } #approve:disabled { background: #a9b6dc; cursor: default; }
#reject { background: #e6e6e2; color: #1b1b1a; }
</style></head><body><main>
<h1>Send this request an agent's browser made?</h1>
<p>OpenBase is holding a request that changes something on a website. It is sent only if you click Send it here. ` + esc(req.Asked) + ` asked for this decision; what is shown comes from OpenBase's own record of the request, not from the agent.</p>
<dl>` + rows.String() + `</dl>` + warn.String() + body.String() + expiry + `
<div class="buttons"><button id="approve" type="button">Send it</button><button id="reject" type="button">Don't send</button></div>
</main><script>
const approve = document.getElementById("approve");
// since: when the page last became visible and focused; Send it works only
// ` + armMS + ` ms after it.
let since = null;
const sync = () => {
  if (document.visibilityState !== "visible" || !document.hasFocus()) since = null;
  else if (since === null) since = performance.now();
  approve.disabled = since === null || performance.now() - since < ` + armMS + `;
};
document.addEventListener("visibilitychange", sync);
window.addEventListener("focus", sync); window.addEventListener("blur", sync);
setInterval(sync, 100); sync();
approve.addEventListener("click", e => { sync(); if (!e.isTrusted || approve.disabled) return; ` + binding + `("approve"); document.body.textContent = "Sent. You can close this window."; });
document.getElementById("reject").addEventListener("click", e => { if (!e.isTrusted) return; ` + binding + `("reject"); document.body.textContent = "Not sent. You can close this window."; });
</script></body></html>`
}
