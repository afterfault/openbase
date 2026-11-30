// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// fixtureJS defines ctl(parent, tag, text, title, attrs): a control that
// sets the top page's title when clicked.
const fixtureJS = "<script>function ctl(p,tag,text,title,attrs){const e=document.createElement(tag);e.textContent=text;" +
	"if(tag==='a')e.href='#';for(const k in (attrs||{}))e.setAttribute(k,attrs[k]);" +
	"e.addEventListener('click',ev=>{ev.preventDefault();top.document.title=title;});p.appendChild(e);return e;}</script>"

// lateHTML renders its controls 600 ms after load, and shows a hidden
// button at the same time.
const lateHTML = fixtureJS + "<div id=root></div><button id=shy style='display:none' onclick=\"document.title='SHY'\">Shy</button><script>" +
	"setTimeout(()=>{const r=document.getElementById('root');ctl(r,'button','Late save','LATE',{id:'late'});" +
	"const l=document.createElement('div');l.id='list';r.appendChild(l);ctl(l,'a','Item','I0');ctl(l,'a','Item','I1');" +
	"document.getElementById('shy').style.display='';},600);</script>"

// TestRealSelectorsWaitForLateElements: a selector for an element the page
// has not rendered yet, or has not shown yet, waits for it.
func TestRealSelectorsWaitForLateElements(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/late": lateHTML})
	for sel, want := range map[string]string{
		"#late":                           "LATE",
		"text=Late save":                  "LATE",
		"role=button[name=\"Late save\"]": "LATE",
		"#list a >> nth=1":                "I1",
		"button:has-text(\"Late\")":       "LATE",
		"#shy":                            "SHY",
	} {
		open(t, b, base+"/late")
		if err := b.Click(t.Context(), "", Target{Selector: sel}, ClickOptions{}); err != nil {
			t.Errorf("%s: %v", sel, err)
			continue
		}
		if title := jsValue(t, b, "document.title"); title != want {
			t.Errorf("%s: title %q, want %q", sel, title, want)
		}
	}
}

// shadowHTML puts controls in an open shadow root, one nested in another.
const shadowHTML = fixtureJS + "<shop-card id=card></shop-card><script>" +
	"const s=document.getElementById('card').attachShadow({mode:'open'});" +
	"ctl(s,'button','Shadow buy','BUY',{id:'sbtn'});const q=document.createElement('input');q.id='sq';s.appendChild(q);" +
	"const inner=document.createElement('pay-box');s.appendChild(inner);const t=inner.attachShadow({mode:'open'});" +
	"ctl(t,'button','Inner pay','PAY');const ul=document.createElement('ul');t.appendChild(ul);" +
	"for(const i of [0,1,2]){const li=document.createElement('li');ul.appendChild(li);ctl(li,'a','Option '+i,'O'+i,{class:'opt'});}" +
	"</script>"

// TestRealSelectorsPierceShadowRoots: selectors reach elements in open
// shadow roots, nested ones too, and a click on one is not taken for a
// click on its host.
func TestRealSelectorsPierceShadowRoots(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/s": shadowHTML})
	open(t, b, base+"/s")
	for sel, want := range map[string]string{
		"#sbtn":                           "BUY",
		"text=Shadow buy":                 "BUY",
		"role=button[name=\"Inner pay\"]": "PAY",
		"shop-card >> button:has-text(\"Shadow\")": "BUY",
		"a.opt >> nth=1":           "O1",
		"pay-box >> text=Option 2": "O2",
	} {
		jsValue(t, b, "document.title='';1")
		if err := b.Click(t.Context(), "", Target{Selector: sel}, ClickOptions{}); err != nil {
			t.Errorf("%s: %v", sel, err)
			continue
		}
		if title := jsValue(t, b, "document.title"); title != want {
			t.Errorf("%s: title %q, want %q", sel, title, want)
		}
	}
	if err := b.Fill(t.Context(), "", Target{Selector: "#sq"}, "hello"); err != nil {
		t.Fatal(err)
	}
	if v := jsValue(t, b, "document.getElementById('card').shadowRoot.getElementById('sq').value"); v != "hello" {
		t.Fatalf("shadow input holds %q", v)
	}
}

// frameHTML is a page that a same-origin frame of /frames shows.
const frameHTML = fixtureJS + "<input id=fq><div id=fb></div><script>const d=document.getElementById('fb');" +
	"ctl(d,'button','Frame save','FSAVE',{id:'fsave'});ctl(d,'a','Link','F0',{class:'fl'});ctl(d,'a','Link','F1',{class:'fl'});</script>"

// TestRealSelectorsSearchSameOriginFrames: selectors reach elements in a
// same-origin frame, and actions on them land in the frame.
func TestRealSelectorsSearchSameOriginFrames(t *testing.T) {
	b, base := realBrowser(t, map[string]string{
		"/frames": "<h1>Checkout</h1><iframe id=f src=/inner style='width:500px;height:300px'></iframe>",
		"/inner":  frameHTML,
	})
	open(t, b, base+"/frames")
	for sel, want := range map[string]string{
		"#fsave":                           "FSAVE",
		"text=Frame save":                  "FSAVE",
		"role=button[name=\"Frame save\"]": "FSAVE",
		"a.fl >> nth=1":                    "F1",
		"button:has-text(\"Frame\")":       "FSAVE",
		"iframe#f >> a.fl":                 "F0",
	} {
		jsValue(t, b, "document.title='';1")
		if err := b.Click(t.Context(), "", Target{Selector: sel}, ClickOptions{}); err != nil {
			t.Errorf("%s: %v", sel, err)
			continue
		}
		if title := jsValue(t, b, "document.title"); title != want {
			t.Errorf("%s: title %q, want %q", sel, title, want)
		}
	}
	if err := b.Fill(t.Context(), "", Target{Selector: "#fq"}, "typed"); err != nil {
		t.Fatal(err)
	}
	if v := jsValue(t, b, "document.getElementById('f').contentDocument.getElementById('fq').value"); v != "typed" {
		t.Fatalf("frame input holds %q", v)
	}
}

// TestRealSelectorNamesCrossOriginFrames: a selector that matches nothing
// on a page with a cross-origin frame says the frame cannot be searched and
// gives its URL.
func TestRealSelectorNamesCrossOriginFrames(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<button id=xo>Pay</button>")
	}))
	defer other.Close()
	b, base := realBrowser(t, map[string]string{"/x": "<h1>Shop</h1><iframe src='" + other.URL + "/pay'></iframe>"})
	open(t, b, base+"/x")
	err := b.Click(t.Context(), "", Target{Selector: "#xo"}, ClickOptions{})
	if err == nil || !strings.Contains(err.Error(), "cross-origin frames") || !strings.Contains(err.Error(), other.URL+"/pay") {
		t.Fatalf("got %v, want a no-match error naming the cross-origin frame", err)
	}
}

// overlayCases are pages where something covers #target, with the button
// the covered-click error should name first.
var overlayCases = []struct{ name, page, first string }{
	{"cookie banner", "<div id=cb style='position:fixed;inset:0;background:#eee;z-index:9'><p>We use cookies.</p>" +
		"<button onclick=\"window.choice='accept';cb.remove()\">Accept all</button><button onclick=\"window.choice='reject';cb.remove()\">Reject all</button>" +
		"<button aria-label=Close onclick='cb.remove()'>×</button></div>", `button "Close"`},
	{"modal with backdrop", "<div id=bd style='position:fixed;inset:0;background:rgba(0,0,0,.5);z-index:9'></div>" +
		"<div id=dlg role=dialog style='position:fixed;top:40%;left:40%;width:300px;background:#fff;z-index:10'><p>Join our newsletter</p>" +
		"<input placeholder=Email><button>Subscribe</button><button onclick='bd.remove();dlg.remove()'>No thanks</button></div>", `button "No thanks"`},
	{"consent in a shadow root", "<consent-box id=cx style='position:fixed;inset:0;z-index:9;display:block;background:#ddd'></consent-box><script>" +
		"const r=document.getElementById('cx').attachShadow({mode:'open'});r.innerHTML='<p>Privacy choices</p><button id=d>Decline</button><button id=a>Accept</button>';" +
		"r.getElementById('a').onclick=()=>{window.choice='accept';cx.remove()};r.getElementById('d').onclick=()=>{window.choice='reject';cx.remove()};</script>", `button "Accept"`},
}

var refRE = regexp.MustCompile(`\[ref=(e\d+)\]`)

// TestRealCoveredClickNamesTheDismissButton: a click blocked by a cookie
// banner or a modal names what covers the target and gives a ref for the
// button that closes it; nothing in the overlay is clicked for the agent,
// and one click on that ref clears the way.
func TestRealCoveredClickNamesTheDismissButton(t *testing.T) {
	pages := map[string]string{}
	for i, c := range overlayCases {
		pages[fmt.Sprintf("/o%d", i)] = "<button id=target style='position:absolute;top:20px;left:20px' onclick=\"document.title='BUY'\">Buy</button>" + c.page
	}
	b, base := realBrowser(t, pages)
	for i, c := range overlayCases {
		t.Run(c.name, func(t *testing.T) {
			open(t, b, fmt.Sprintf("%s/o%d", base, i))
			err := b.Click(t.Context(), "", Target{Selector: "#target"}, ClickOptions{})
			if err == nil || !strings.Contains(err.Error(), "covered by") {
				t.Fatalf("got %v, want a covered-by error", err)
			}
			msg := err.Error()
			at := strings.Index(msg, c.first)
			m := refRE.FindStringSubmatch(msg[max(at, 0):])
			if at < 0 || m == nil {
				t.Fatalf("error does not name %s with a ref first: %s", c.first, msg)
			}
			if first := refRE.FindStringIndex(msg); first[0] < at {
				t.Fatalf("another button is named before %s: %s", c.first, msg)
			}
			if got := jsValue(t, b, "String(window.choice)"); got != "undefined" || jsValue(t, b, "document.title") != "" {
				t.Fatalf("the covered click acted on the page: choice %s, title %q", got, jsValue(t, b, "document.title"))
			}
			if err := b.Click(t.Context(), "", Target{Ref: m[1]}, ClickOptions{}); err != nil {
				t.Fatalf("clicking the named button %s: %v", m[1], err)
			}
			if err := b.Click(t.Context(), "", Target{Selector: "#target"}, ClickOptions{}); err != nil {
				t.Fatalf("after closing the overlay: %v", err)
			}
			if title := jsValue(t, b, "document.title"); title != "BUY" {
				t.Fatalf("title %q after the click", title)
			}
		})
	}
}

// TestRealCoveredByPlainElementNamesNoButton: an image over the target is
// named, and no button is offered when nothing looks like one that closes it.
func TestRealCoveredByPlainElementNamesNoButton(t *testing.T) {
	b, base := realBrowser(t, map[string]string{"/i": "<button id=target style='position:absolute;top:20px;left:20px'>Buy</button>" +
		"<div class=hero style='position:absolute;top:0;left:0;width:400px;height:200px;background:#09c'></div>"})
	open(t, b, base+"/i")
	start := time.Now()
	err := b.Click(t.Context(), "", Target{Selector: "#target"}, ClickOptions{})
	if err == nil || !strings.Contains(err.Error(), "covered by div.hero") || strings.Contains(err.Error(), "[ref=") {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the covered click took %v", d)
	}
}
