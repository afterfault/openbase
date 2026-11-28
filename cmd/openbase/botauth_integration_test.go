// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/dockertest"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/botauth"
	"github.com/afterfault/openbase/internal/botauth/botauthtest"
)

// botAgent is the Signature-Agent the test project declares: a directory on
// a domain the operator controls, which serves the bytes of OpenBase's
// directory endpoint (docs/web-bot-auth.md, "Host the directory").
const botAgent = "https://agent.example/.well-known/http-message-signatures-directory"

// capture records every request the test sites receive, as a verifier at
// the site would see it.
type capture struct {
	mu   sync.Mutex
	reqs []botauthtest.Message
}

func (c *capture) add(r *http.Request) {
	m := botauthtest.Message{Method: r.Method, URL: "http://" + r.Host + r.RequestURI}
	for name, values := range r.Header {
		m.Headers = append(m.Headers, [2]string{name, strings.Join(values, ", ")})
	}
	c.mu.Lock()
	c.reqs = append(c.reqs, m)
	c.mu.Unlock()
}

func (c *capture) all() []botauthtest.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reqs)
}

// last is the newest request for a URL.
func (c *capture) last(t *testing.T, u string) botauthtest.Message {
	t.Helper()
	reqs := c.all()
	for i := len(reqs) - 1; i >= 0; i-- {
		if reqs[i].URL == u {
			return reqs[i]
		}
	}
	t.Fatalf("no request for %s reached the site", u)
	return botauthtest.Message{}
}

func header(m botauthtest.Message, name string) string {
	for _, h := range m.Headers {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

var keyidParam = regexp.MustCompile(`;keyid="([^"]+)"`)

// keyOf is the keyid a captured request was signed with, or "" unsigned.
func keyOf(m botauthtest.Message) string {
	if v := keyidParam.FindStringSubmatch(header(m, "Signature-Input")); v != nil {
		return v[1]
	}
	return ""
}

func unsigned(m botauthtest.Message) bool {
	return header(m, "Signature") == "" && header(m, "Signature-Input") == "" && header(m, "Signature-Agent") == ""
}

// botSites serves two sites on different hosts that link to each other, both
// feeding one capture.
func botSites(t *testing.T, hostA, hostB string) (string, string, *capture) {
	t.Helper()
	var lns [2]net.Listener
	var bases [2]string
	for i, h := range []string{hostA, hostB} {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(h, "0"))
		if err != nil {
			t.Fatal(err)
		}
		lns[i], bases[i] = ln, "http://"+ln.Addr().String()
	}
	c := &capture{}
	for i, ln := range lns {
		self, peer := bases[i], bases[1-i]
		mux := http.NewServeMux()
		page := func(w http.ResponseWriter, script string) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<title>bot auth</title><link rel="icon" href="data:,"><script>%s</script>`, script)
		}
		mux.HandleFunc("GET /login", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Set-Cookie", "sid=s3cret; Path=/")
			page(w, `document.documentElement.dataset.result = "in"; document.documentElement.dataset.done = "1"`)
		})
		// A same-origin fetch and a CORS fetch to the other site.
		mux.HandleFunc("GET /page", func(w http.ResponseWriter, _ *http.Request) {
			page(w, `Promise.all([fetch("/data").then(r => r.text()), fetch(`+strconv.Quote(peer+"/cors")+`).then(r => r.text())]).then(
  v => v.join("|"), e => "error " + e).then(v => { document.documentElement.dataset.result = v; document.documentElement.dataset.done = "1" })`)
		})
		// A same-origin fetch with a header value that is not UTF-8.
		mux.HandleFunc("GET /latin1", func(w http.ResponseWriter, _ *http.Request) {
			page(w, `fetch("/data", {headers: {"x-t": "\u00e9"}}).then(r => r.text(), e => "error " + e).then(v => { document.documentElement.dataset.result = v; document.documentElement.dataset.done = "1" })`)
		})
		mux.HandleFunc("GET /landing", func(w http.ResponseWriter, _ *http.Request) {
			page(w, `document.documentElement.dataset.result = location.href; document.documentElement.dataset.done = "1"`)
		})
		mux.HandleFunc("GET /data", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "data "+self) })
		mux.HandleFunc("GET /cors", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			_, _ = fmt.Fprint(w, "cors "+self)
		})
		mux.HandleFunc("GET /redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
		})
		srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.add(r)
			mux.ServeHTTP(w, r)
		})}
		go func() { _ = srv.Serve(ln) }()
		t.Cleanup(func() { _ = srv.Close() })
	}
	return bases[0], bases[1], c
}

// visit navigates and returns what the page's script reported.
func visit(t *testing.T, c *websocket.Conn, s, u string) string {
	t.Helper()
	raw, msg := cdpTry(t, c, 3, "Page.navigate", map[string]any{"url": u}, s)
	var nav struct{ ErrorText string }
	_ = json.Unmarshal(raw, &nav)
	if msg != "" || nav.ErrorText != "" {
		t.Fatalf("navigate %s: %s %s", u, msg, nav.ErrorText)
	}
	js := `new Promise((done, fail) => { const t0 = Date.now(); const tick = () => document.documentElement && document.documentElement.dataset.done ? done(document.documentElement.dataset.result) : Date.now() - t0 > 15000 ? fail(new Error("page did not finish")) : setTimeout(tick, 50); tick() })`
	return evaluate(t, c, 4, s, js)
}

func TestBotAuth(t *testing.T) {
	network := "openbase-botauth-it-" + uuid.NewString()[:8]
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=botauth", network)
	// Registered before any setup that can fail, so the network never leaks.
	t.Cleanup(func() { dockertest.RemoveNetworks(t, network) })
	gwA := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", network)
	// A second bridge gives the host a second address, so the out-of-scope
	// site is a different host, not just a different port.
	other := network + "-b"
	command(t, "network", "create", "--driver", "bridge", "--label", "openbase.test=botauth", other)
	t.Cleanup(func() { dockertest.RemoveNetworks(t, other) })
	gwB := command(t, "network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", other)
	siteA, siteB, seen := botSites(t, gwA, gwB)
	t.Setenv("OPENBASE_EGRESS_ALLOW", gwA+"/32,"+gwB+"/32")
	// The test sites have no TLS; production signs only https.
	t.Setenv("OPENBASE_BOTAUTH_INSECURE_HTTP", "true")
	f := newStackOn(t, network)
	t.Setenv("OPENBASE_URL", f.base)
	t.Setenv("OPENBASE_API_KEY", f.key)
	t.Setenv("OPENBASE_HOME", t.TempDir())
	ctx := t.Context()
	hostA := strings.TrimPrefix(siteA, "http://")
	logs := func(t *testing.T, id string) {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "80", "openbase-session-"+id).CombinedOutput()
			t.Logf("agent log:\n%s", out)
		}
	}
	directory := func(t *testing.T) botauthtest.Message {
		t.Helper()
		r := f.call(ctx, "GET", "/v1/x/botauth/directories/"+f.project, "", nil, nil)
		if r.err != nil {
			t.Fatal(r.err)
		}
		m := botauthtest.Message{URL: botAgent, Status: r.status, Body: string(r.data)}
		for name, values := range r.header {
			m.Headers = append(m.Headers, [2]string{name, strings.Join(values, ", ")})
		}
		return m
	}
	create := func(t *testing.T, body string, code int, want string) {
		t.Helper()
		r := f.json(ctx, "POST", "/v1/sessions", f.key, body)
		r.expect(t, code, nil)
		if !strings.Contains(string(r.data), want) {
			t.Errorf("%s: %s, want %q", body, r.data, want)
		}
	}
	type keyView struct {
		ID, Status string
		PublicKey  map[string]string
	}

	var k1 string
	t.Run("keys, settings and the directory", func(t *testing.T) {
		create(t, `{"browserSettings":{"botAuth":{"enabled":true}}}`, 400, "no bot auth settings")
		create(t, `{"browserSettings":{"botAuth":{"enabled":true,"signatureAgent":"https://agent.example/","scope":["a.test"]}}}`, 400, "no bot auth settings")
		create(t, `{"browserSettings":{"botAuth":true}}`, 400, "must be an object")
		f.json(ctx, "GET", "/v1/x/botauth/directories/"+f.project, "", "").expect(t, 404, nil)
		f.json(ctx, "GET", botauth.WellKnownPath, "", "").expect(t, 404, nil)
		for body, want := range map[string]string{
			`{"signatureAgent":"http://agent.example/","scope":["a.test"]}`:          "https",
			`{"signatureAgent":"https://agent.example/?q=1","scope":["a.test"]}`:     "https",
			`{"signatureAgent":"https://agent.example/","scope":"some"}`:             "scope",
			`{"signatureAgent":"https://agent.example/","scope":["a b"]}`:            "scope",
			`{"signatureAgent":"https://agent.example/","format":"x","scope":"all"}`: "format",
		} {
			r := f.json(ctx, "PUT", "/v1/x/botauth/settings", f.key, body)
			r.expect(t, 400, nil)
			if !strings.Contains(string(r.data), want) {
				t.Errorf("%s: %s, want %q", body, r.data, want)
			}
		}
		set := cliOut(t, "botauth", "settings", "set", "--agent", "https://agent.example", "--hosts", strings.ToUpper(strings.Split(hostA, ":")[0]))
		if !strings.Contains(set, "Signature-Agent: "+botAgent) || !strings.Contains(set, "/v1/x/botauth/directories/"+f.project) {
			t.Fatalf("settings set: %s", set)
		}
		create(t, `{"browserSettings":{"botAuth":{"enabled":true}}}`, 400, "no active bot auth key")
		// A Signature-Agent off the directory's host would send verifiers to a
		// directory that does not vouch for the keys.
		create(t, `{"browserSettings":{"botAuth":{"enabled":true,"signatureAgent":"https://other.example/"}}}`, 400, "agent.example")
		var k keyView
		r := f.json(ctx, "POST", "/v1/x/botauth/keys", f.key, `{}`)
		r.expect(t, 201, &k)
		k1 = k.ID
		if k.Status != "active" || k.PublicKey["kid"] != k1 || k.PublicKey["d"] != "" || strings.Contains(string(r.data), `"d"`) {
			t.Fatalf("created %s", r.data)
		}
		f.json(ctx, "POST", "/v1/x/botauth/keys", f.key, `{"overlapSeconds":5}`).expect(t, 400, nil)
		f.json(ctx, "POST", "/v1/x/botauth/keys/"+k1+"/revoke", f.otherKey, "").expect(t, 404, nil)
		create(t, `{"browserSettings":{"botAuth":{"enabled":true,"keyId":"nope"}}}`, 400, "keyId")
		create(t, `{"browserSettings":{"botAuth":{"enabled":true,"scope":[]}}}`, 400, "scope")
		if list := cliOut(t, "botauth", "keys", "list"); !strings.Contains(list, k1+"  active") {
			t.Errorf("keys list: %s", list)
		}

		d := directory(t)
		if header(d, "Content-Type") != botauth.MediaType || header(d, "Cache-Control") != "public, max-age=3600" {
			t.Errorf("directory headers %v", d.Headers)
		}
		v := botauthtest.Verify(t, botauthtest.Input{Directory: d})
		if !v.Directory.OK || !slices.Equal(v.Directory.Keys, []string{k1}) {
			t.Fatalf("directory %+v", v.Directory)
		}
		// The installation's well-known path serves one project's directory
		// when configured; this stack does not, so it stays 404 (above).
	})

	var signedByK1 []botauthtest.Message
	t.Run("signs in-scope requests and they verify", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"botAuth":{"enabled":true}}}`)
		defer f.release(t, f.key, b.ID)
		defer logs(t, b.ID)
		// The agent's key endpoint refuses callers without the session's token.
		resp, err := http.Get("http://" + net.JoinHostPort(gwA, "8081") + "/internal/v1/sessions/" + b.ID + "/botauth-key")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("key endpoint without the agent token: HTTP %d", resp.StatusCode)
		}
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		before := len(seen.all())
		if got := visit(t, c, s, siteA+"/login"); got != "in" {
			t.Fatalf("login: %q", got)
		}
		if got := visit(t, c, s, siteA+"/page"); got != "data "+siteA+"|cors "+siteB {
			t.Errorf("page on A: %q", got)
		}
		// A cross-origin fetch to the signed host still passes CORS.
		if got := visit(t, c, s, siteB+"/page"); got != "data "+siteB+"|cors "+siteA {
			t.Errorf("page on B: %q", got)
		}
		// Signed headers do not follow a redirect to an out-of-scope host,
		// and a hop into scope is signed for its own authority.
		if got := visit(t, c, s, siteA+"/redirect?to="+url.QueryEscape(siteB+"/landing")); got != siteB+"/landing" {
			t.Errorf("redirect to B: %q", got)
		}
		if got := visit(t, c, s, siteB+"/redirect?to="+url.QueryEscape(siteA+"/landing")); got != siteA+"/landing" {
			t.Errorf("redirect to A: %q", got)
		}
		reqs := seen.all()[before:]
		var onA []botauthtest.Message
		for _, m := range reqs {
			if strings.HasPrefix(m.URL, siteA+"/") {
				onA = append(onA, m)
			} else if !unsigned(m) {
				t.Errorf("out-of-scope request %s carries signature headers", m.URL)
			}
		}
		if len(onA) < 5 || len(reqs)-len(onA) < 5 {
			t.Fatalf("%d requests on A, %d on B", len(onA), len(reqs)-len(onA))
		}
		if !strings.Contains(header(seen.last(t, siteA+"/data"), "Cookie"), "sid=s3cret") {
			t.Error("the signed fetch lost the page's cookie")
		}
		if got := header(seen.last(t, siteA+"/data"), "Signature-Agent"); got != strconv.Quote(botAgent) {
			t.Errorf("Signature-Agent %q", got)
		}
		r := botauthtest.Verify(t, botauthtest.Input{Directory: directory(t), Requests: onA})
		nonces := map[string]bool{}
		lo, hi := r.Requests[0].Created, r.Requests[0].Created
		for i, v := range r.Requests {
			if !v.OK || v.KeyID != k1 {
				t.Errorf("%s: %+v", onA[i].URL, v)
			}
			nonces[v.Nonce] = true
			lo, hi = min(lo, v.Created), max(hi, v.Created)
		}
		if len(nonces) != len(onA) {
			t.Errorf("%d nonces for %d requests", len(nonces), len(onA))
		}
		signedByK1 = onA

		// A header value that is not UTF-8 (Latin-1 0xE9) reaches the site
		// byte for byte, unsigned, instead of blanked by a signed rewrite.
		if got := visit(t, c, s, siteA+"/latin1"); got != "data "+siteA {
			t.Errorf("latin1 page: %q", got)
		}
		latin1 := seen.last(t, siteA+"/data")
		if got := header(latin1, "X-T"); got != "\xe9" {
			t.Errorf("x-t arrived as %q, want the byte 0xE9", got)
		}
		if !unsigned(latin1) {
			t.Error("a request whose headers CDP cannot carry was signed")
		}
		t.Logf("%d requests to %s signed and verified, %d to %s left unsigned", len(onA), hostA, len(reqs)-len(onA), strings.TrimPrefix(siteB, "http://"))

		// Expired: a verifier two minutes later refuses every signature.
		for _, v := range botauthtest.Verify(t, botauthtest.Input{Directory: directory(t), Requests: onA, Now: int64(hi) + 120}).Requests {
			if v.OK {
				t.Error("an expired signature verified")
			}
		}
		// Clock skew: a verifier whose clock is 30 s behind refuses them,
		// and accepts them once it allows 60 s of skew.
		behind := botauthtest.Input{Directory: directory(t), Requests: onA, Now: int64(lo) - 30}
		for _, v := range botauthtest.Verify(t, behind).Requests {
			if v.OK {
				t.Error("a signature from the verifier's future verified without skew")
			}
		}
		behind.ClockSkew = 60
		for _, v := range botauthtest.Verify(t, behind).Requests {
			if !v.OK {
				t.Errorf("with 60 s skew: %+v", v)
			}
		}
	})

	t.Run("rotation and revocation reach directory and sessions", func(t *testing.T) {
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"botAuth":{"enabled":true}}}`)
		defer f.release(t, f.key, b.ID)
		defer logs(t, b.ID)
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		n := 0
		// signer waits until requests to A are signed by want ("" unsigned).
		signer := func(t *testing.T, want string) botauthtest.Message {
			t.Helper()
			deadline := time.Now().Add(45 * time.Second)
			for {
				n++
				u := siteA + "/landing?n=" + strconv.Itoa(n)
				visit(t, c, s, u)
				m := seen.last(t, u)
				if keyOf(m) == want && (want != "" || unsigned(m)) {
					return m
				}
				if time.Now().After(deadline) {
					t.Fatalf("requests still signed by %q, want %q", keyOf(m), want)
				}
				time.Sleep(time.Second)
			}
		}
		signer(t, k1)
		out := cliOut(t, "botauth", "keys", "rotate", "--activate-after", "0s", "--overlap", "1h")
		k2 := strings.Fields(strings.TrimPrefix(out, "Rotated in key "))[0]
		k2 = strings.TrimSuffix(k2, ":")
		if !strings.Contains(out, "Key "+k1+" stays published until") {
			t.Fatalf("rotate: %s", out)
		}
		v := botauthtest.Verify(t, botauthtest.Input{Directory: directory(t), Requests: signedByK1})
		if !v.Directory.OK || !slices.Contains(v.Directory.Keys, k1) || !slices.Contains(v.Directory.Keys, k2) {
			t.Fatalf("directory after rotation %+v", v.Directory)
		}
		for _, r := range v.Requests {
			if !r.OK {
				t.Errorf("a request signed before rotation no longer verifies: %+v", r)
			}
		}
		start := time.Now()
		byK2 := signer(t, k2)
		t.Logf("running session switched to the rotated key in %v", time.Since(start).Round(time.Second))

		cliOut(t, "botauth", "keys", "revoke", k2)
		v = botauthtest.Verify(t, botauthtest.Input{Directory: directory(t), Requests: []botauthtest.Message{byK2}})
		if !v.Directory.OK || !slices.Equal(v.Directory.Keys, []string{k1}) || v.Requests[0].OK {
			t.Fatalf("after revoking %s: directory %+v, its signature %+v", k2, v.Directory, v.Requests[0])
		}
		signer(t, k1)
		start = time.Now()
		f.json(ctx, "POST", "/v1/x/botauth/keys/"+k1+"/revoke", f.key, "").expect(t, 200, nil)
		f.json(ctx, "POST", "/v1/x/botauth/keys/"+k1+"/revoke", f.key, "").expect(t, 200, nil)
		d := directory(t)
		if d.Status != 200 || strings.TrimSpace(d.Body) != `{"keys":[]}` {
			t.Fatalf("directory with every key revoked: %d %s", d.Status, d.Body)
		}
		signer(t, "")
		t.Logf("running session stopped signing %v after the last key was revoked", time.Since(start).Round(time.Second))
		// The page still works unsigned.
		if got := visit(t, c, s, siteA+"/page"); got != "data "+siteA+"|cors "+siteB {
			t.Errorf("page after revocation: %q", got)
		}
		create(t, `{"browserSettings":{"botAuth":{"enabled":true}}}`, 400, "no active bot auth key")
	})

	t.Run("ietf format and scope all", func(t *testing.T) {
		f.json(ctx, "POST", "/v1/x/botauth/keys", f.key, `{}`).expect(t, 201, nil)
		b := f.create(t, f.key, `{"keepAlive":true,"browserSettings":{"botAuth":{"enabled":true,"format":"ietf","scope":"all"}}}`)
		defer f.release(t, f.key, b.ID)
		defer logs(t, b.ID)
		c := dial(t, b.ConnectURL)
		s := openPage(t, c)
		before := len(seen.all())
		visit(t, c, s, siteA+"/page")
		visit(t, c, s, siteB+"/page")
		reqs := seen.all()[before:]
		for _, m := range reqs {
			if !strings.HasPrefix(header(m, "Signature-Agent"), "sig1=") {
				t.Errorf("%s: Signature-Agent %q", m.URL, header(m, "Signature-Agent"))
			}
		}
		for i, v := range botauthtest.Verify(t, botauthtest.Input{Directory: directory(t), Requests: reqs}).Requests {
			if !v.OK {
				t.Errorf("%s: %+v", reqs[i].URL, v)
			}
		}
		if len(reqs) < 6 {
			t.Errorf("only %d requests", len(reqs))
		}
	})

	t.Run("private keys never leave the control plane except to the signing agent", func(t *testing.T) {
		conn, err := pgx.Connect(ctx, f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx) //nolint:errcheck // test connection
		rows, err := conn.Query(ctx, "SELECT sealed_seed FROM botauth_keys WHERE project_id = $1", f.project)
		if err != nil {
			t.Fatal(err)
		}
		seal, err := blob.DeriveKey(f.secret, "botauth v1 "+f.project)
		if err != nil {
			t.Fatal(err)
		}
		var seeds []string
		for rows.Next() {
			var sealed []byte
			if err := rows.Scan(&sealed); err != nil {
				t.Fatal(err)
			}
			seed, err := blob.OpenBytes(seal, sealed)
			if err != nil {
				t.Fatal(err)
			}
			seeds = append(seeds, base64.RawURLEncoding.EncodeToString(seed), base64.StdEncoding.EncodeToString(seed))
		}
		if rows.Err() != nil || len(seeds) != 6 {
			t.Fatalf("%d keys, %v", len(seeds)/2, rows.Err())
		}
		list := f.json(ctx, "GET", "/v1/x/botauth/keys", f.key, "")
		logs, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=openbase.network="+f.network).Output()
		var agentLogs []byte
		for _, id := range strings.Fields(string(logs)) {
			out, _ := exec.Command("docker", "logs", id).CombinedOutput()
			agentLogs = append(agentLogs, out...)
		}
		for _, seed := range seeds {
			if strings.Contains(string(list.data), seed) || strings.Contains(string(agentLogs), seed) {
				t.Error("a private key appeared in the API or a session log")
			}
		}
	})
}
