// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
)

// sandbox is what Docker reports about a session's container.
type sandbox struct {
	name, ip, gateway, network, token, control string
	// addrs are its addresses on every network it is on.
	addrs     []string
	published bool
}

func inspectSandbox(t *testing.T, id string) sandbox {
	t.Helper()
	name := "openbase-session-" + id
	var c []struct {
		Config     struct{ Env []string }
		HostConfig struct {
			NetworkMode     string
			PortBindings    map[string]any
			PublishAllPorts bool
		}
		NetworkSettings struct {
			Ports    map[string][]any
			Networks map[string]struct{ IPAddress, Gateway string }
		}
	}
	if err := json.Unmarshal([]byte(command(t, "inspect", name)), &c); err != nil || len(c) != 1 {
		t.Fatalf("inspect %s: %v", name, err)
	}
	s := sandbox{name: name, network: c[0].HostConfig.NetworkMode, published: len(c[0].HostConfig.PortBindings) > 0 || c[0].HostConfig.PublishAllPorts}
	for _, bindings := range c[0].NetworkSettings.Ports {
		if len(bindings) > 0 {
			s.published = true
		}
	}
	for name, n := range c[0].NetworkSettings.Networks {
		if name == s.network {
			s.ip, s.gateway = n.IPAddress, n.Gateway
		}
		if n.IPAddress != "" {
			s.addrs = append(s.addrs, n.IPAddress)
		}
	}
	for _, e := range c[0].Config.Env {
		if v, ok := strings.CutPrefix(e, contract.EnvAgentToken+"="); ok {
			s.token = v
		}
		if v, ok := strings.CutPrefix(e, contract.EnvControlURL+"="); ok {
			s.control = v
		}
	}
	if s.ip == "" || s.token == "" || s.control == "" {
		t.Fatalf("sandbox %s: no address, token or control URL", name)
	}
	return s
}

// inside runs a shell script in a sandbox as the browser's user: what a
// page that broke out of Chromium's own sandbox could run.
func inside(t *testing.T, s sandbox, script string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "docker", "exec", "-u", "10001:10001", s.name, "bash", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("exec in %s: %v: %s", s.name, err, out)
	}
	return strings.TrimSpace(string(out))
}

// reachable tries a TCP connection to every address from inside a sandbox.
func reachable(t *testing.T, s sandbox, addrs []string) map[string]bool {
	t.Helper()
	var b strings.Builder
	for _, a := range addrs {
		h, p, err := net.SplitHostPort(a)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "if timeout 3 bash -c 'exec 3<>/dev/tcp/%s/%s' 2>/dev/null; then echo 'open %s'; else echo 'closed %s'; fi\n", h, p, a, a)
	}
	got := map[string]bool{}
	for _, line := range strings.Split(inside(t, s, b.String()), "\n") {
		state, addr, _ := strings.Cut(line, " ")
		got[addr] = state == "open"
	}
	return got
}

// pageAfter waits for an attached tab to show the document a navigation to u
// committed, fully loaded, and returns its text. Page.navigate answers before
// the new document has parsed, so reading the page at once can see an empty
// body; ok is false when the tab never showed u loaded within 10 s, and state
// is what it showed last.
func pageAfter(t *testing.T, c *websocket.Conn, id *int, session, u string) (text, state string, ok bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		*id++
		raw, msg := cdpTry(t, c, *id, "Runtime.evaluate", map[string]any{"expression": "[location.href, document.readyState, document.body ? document.body.innerText : null]", "returnByValue": true}, session)
		var r struct{ Result struct{ Value []any } }
		_ = json.Unmarshal(raw, &r)
		state = fmt.Sprintf("%q %s", r.Result.Value, msg)
		if v := r.Result.Value; msg == "" && len(v) == 3 {
			href, _ := v[0].(string)
			ready, _ := v[1].(string)
			if body, isText := v[2].(string); href == u && ready == "complete" && isText {
				return body, state, true
			}
		}
		if time.Now().After(deadline) {
			return "", state, false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// internalStatus asks the control plane's internal API for a session's
// context with a sandbox's own agent token, from inside that sandbox.
func internalStatus(t *testing.T, s sandbox, sessionID string) string {
	t.Helper()
	u, err := url.Parse(s.control)
	if err != nil {
		t.Fatal(err)
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	script := fmt.Sprintf("exec 3<>/dev/tcp/%s/%s && printf 'GET /internal/v1/sessions/%%s/alive HTTP/1.0\\r\\nHost: %s\\r\\nAuthorization: Bearer %%s\\r\\n\\r\\n' %s %s >&3 && head -1 <&3",
		u.Hostname(), port, u.Host, sessionID, s.token)
	return inside(t, s, script)
}

// TestHostileNeighbour is the isolation promise of docs/security-model.md,
// checked from inside one session against another of a different project
// on the same Docker host: nothing of B, of the control plane beyond A's own
// callback, of the database or of the host is reachable from A, and no link
// or key of A's opens B.
func TestHostileNeighbour(t *testing.T) { hostileNeighbour(t, newStack(t), "") }

// TestHostileNeighbourStack runs the same checks against a running Compose
// stack, where the control plane is a container (scripts/conformance-local.sh
// sets these after the conformance suite).
func TestHostileNeighbourStack(t *testing.T) {
	base, project := os.Getenv("OPENBASE_HOSTILE_URL"), os.Getenv("OPENBASE_HOSTILE_PROJECT")
	if base == "" {
		t.Skip("OPENBASE_HOSTILE_URL names no running stack")
	}
	f := &stack{ctx: t.Context(), base: base, key: os.Getenv("OPENBASE_HOSTILE_KEY"), otherKey: os.Getenv("OPENBASE_HOSTILE_KEY_B"), network: os.Getenv("OPENBASE_SESSION_NETWORK")}
	if f.key == "" || f.otherKey == "" || f.network == "" || project == "" {
		t.Fatal("OPENBASE_HOSTILE_KEY, OPENBASE_HOSTILE_KEY_B, OPENBASE_SESSION_NETWORK and OPENBASE_HOSTILE_PROJECT are required")
	}
	hostileNeighbour(t, f, project)
}

// hostileNeighbour checks A against B; project is the Compose project when
// the control plane runs in a container.
func hostileNeighbour(t *testing.T, f *stack, project string) {
	// A pooled sandbox keeps its warm identity's token in its environment,
	// and the agent switches to the session's token when it is claimed.
	// The control plane probe reads the token from the environment, so
	// these sessions start cold: a pool cannot serve blockResources.
	const cold = `{"keepAlive":true,"browserSettings":{"blockResources":["media"]}}`
	a := f.create(t, f.key, cold)
	defer f.release(t, f.key, a.ID)
	b := f.create(t, f.otherKey, cold)
	defer f.release(t, f.otherKey, b.ID)
	sa, sb := inspectSandbox(t, a.ID), inspectSandbox(t, b.ID)
	defer func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", "--tail", "40", sa.name).CombinedOutput()
			t.Logf("agent log of A:\n%s", out)
		}
	}()

	t.Run("no published ports", func(t *testing.T) {
		if sa.published || sb.published {
			t.Fatal("a sandbox publishes a port on the host")
		}
		if project == "" {
			return
		}
		// Only the API (and the test inbox), on loopback; never CDP or 8081.
		for _, line := range strings.Split(command(t, "ps", "--filter", "label=com.docker.compose.project="+project, "--format", "{{.Label \"com.docker.compose.service\"}} {{.Ports}}"), "\n") {
			service, ports, _ := strings.Cut(line, " ")
			for _, p := range strings.Split(ports, ", ") {
				if !strings.Contains(p, "->") {
					continue
				}
				host, target, _ := strings.Cut(p, "->")
				if service != "openbase" || !strings.HasPrefix(host, "127.0.0.1:") || (target != "8080/tcp" && target != "2525/tcp") {
					t.Errorf("%s publishes %s", service, p)
				}
			}
		}
	})
	t.Run("own networks", func(t *testing.T) {
		if sa.network == sb.network || sa.network == f.network {
			t.Fatalf("sandboxes share a network: %s, %s", sa.network, sb.network)
		}
	})

	cu, err := url.Parse(sa.control)
	if err != nil {
		t.Fatal(err)
	}
	control := cu.Host
	api, err := url.Parse(f.base)
	if err != nil {
		t.Fatal(err)
	}
	_, apiPort, _ := net.SplitHostPort(api.Host)
	// Postgres: a container with a published port in this test, a
	// container on an internal network under Compose.
	dbPort, pg := "5432", ""
	if f.dsn != "" {
		db, err := url.Parse(f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		_, dbPort, _ = net.SplitHostPort(db.Host)
		pg = strings.TrimSpace(command(t, "ps", "-q", "--filter", "publish="+dbPort))
	} else {
		pg = strings.TrimSpace(command(t, "ps", "-q", "--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service=postgres"))
	}
	var pgIPs []string
	if pg != "" {
		pgIPs = strings.Fields(command(t, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", pg))
	}

	t.Run("network", func(t *testing.T) {
		refused := []string{
			net.JoinHostPort(sb.ip, "9223"), // B's agent, which carries its CDP
			net.JoinHostPort(sb.ip, "9222"), // Chromium's own CDP port in B
			net.JoinHostPort(sa.gateway, "22"), net.JoinHostPort(sa.gateway, "2375"), net.JoinHostPort(sa.gateway, "2376"),
			net.JoinHostPort(sa.gateway, dbPort), net.JoinHostPort(sa.gateway, apiPort),
			net.JoinHostPort(sb.gateway, "22"),
			"169.254.169.254:80", "169.254.169.254:443", "100.100.100.200:80", // cloud metadata services
			"172.17.0.1:22", "172.17.0.1:" + dbPort, // Docker's default bridge
		}
		for _, ip := range pgIPs {
			refused = append(refused, net.JoinHostPort(ip, "5432"))
		}
		// A control plane in a container: its address on A's network takes
		// the internal port and nothing else.
		if project != "" {
			cpIP := strings.Fields(inside(t, sa, "getent hosts "+cu.Hostname()+" || true"))
			if len(cpIP) == 0 {
				t.Fatalf("A cannot resolve %s", cu.Hostname())
			}
			refused = append(refused, net.JoinHostPort(cpIP[0], "8080"), net.JoinHostPort(cpIP[0], "2525"))
		}
		// The host's own addresses, as the host-network helper lists them.
		for _, h := range strings.Fields(strings.TrimSpace(command(t, "run", "--rm", "--network", "host", "--cap-drop", "ALL", "--entrypoint", "/usr/local/bin/openbase-agent", config.IntegrationImage(), "host-addresses"))) {
			var list []string
			if json.Unmarshal([]byte(h), &list) == nil {
				for _, ip := range list {
					if p := net.ParseIP(ip); p != nil && p.To4() != nil && !p.IsLoopback() {
						refused = append(refused, net.JoinHostPort(ip, "22"), net.JoinHostPort(ip, dbPort))
					}
				}
			}
		}
		got := reachable(t, sa, append(refused, control))
		if !got[control] {
			t.Fatalf("A cannot reach its own control plane at %s, so the probe proves nothing", control)
		}
		for _, addr := range refused {
			if got[addr] {
				t.Errorf("A reached %s", addr)
			}
		}
		if out := inside(t, sa, "ls -l /var/run/docker.sock /run/docker.sock 2>&1 | grep -c 'No such file'"); out != "2" {
			t.Errorf("a Docker socket is visible in the sandbox: %s", out)
		}
		// Back the other way, B cannot reach A either.
		if got := reachable(t, sb, []string{net.JoinHostPort(sa.ip, "9223")}); got[net.JoinHostPort(sa.ip, "9223")] {
			t.Error("B reached A's agent")
		}
	})

	t.Run("dns", func(t *testing.T) {
		const udpQ = `\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01`
		const tcpQ = `\x00\x1d` + udpQ
		dnsProbe := func(user string, resolvers []string) map[string]bool {
			var b strings.Builder
			for _, ip := range resolvers {
				fmt.Fprintf(&b, `if timeout 3 bash -c 'exec 3<>/dev/udp/%s/53 && printf "%s" >&3 && got=$(dd bs=512 count=1 <&3 2>/dev/null | head -c 2 | od -An -tx1 | tr -d " \n") && [ "$got" = "1234" ]' 2>/dev/null; then echo 'open udp/%s'; else echo 'closed udp/%s'; fi`+"\n", ip, udpQ, ip, ip)
				fmt.Fprintf(&b, `if timeout 3 bash -c 'exec 3<>/dev/tcp/%s/53 && printf "%s" >&3 && got=$(head -c 4 <&3 2>/dev/null | od -An -tx1 | tr -d " \n") && [ "${got:4:4}" = "1234" ]' 2>/dev/null; then echo 'open tcp/%s'; else echo 'closed tcp/%s'; fi`+"\n", ip, tcpQ, ip, ip)
			}
			out, err := exec.CommandContext(t.Context(), "docker", "exec", "-u", user, sa.name, "bash", "-c", b.String()).CombinedOutput()
			if err != nil {
				t.Fatalf("dns probe as %s in %s: %v: %s", user, sa.name, err, out)
			}
			got := map[string]bool{}
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				state, target, _ := strings.Cut(line, " ")
				got[target] = state == "open"
			}
			return got
		}
		// Prove the probe can fail: check that a public resolver answers root
		// on UDP and TCP 53 from this host.
		rootGot := dnsProbe("0:0", []string{"1.1.1.1"})
		if !rootGot["udp/1.1.1.1"] || !rootGot["tcp/1.1.1.1"] {
			t.Logf("public DNS not reachable as root from this host (%v); skipping public resolver refusal check", rootGot)
			return
		}
		browserGot := dnsProbe("10001:10001", []string{"1.1.1.1", "8.8.8.8"})
		for _, target := range []string{"udp/1.1.1.1", "tcp/1.1.1.1", "udp/8.8.8.8", "tcp/8.8.8.8"} {
			if browserGot[target] {
				t.Errorf("A's browser user sent DNS directly to %s", target)
			}
		}
		if out := inside(t, sa, "timeout 5 getent hosts example.com || true"); out == "" {
			t.Error("A's browser user cannot resolve example.com through Docker's resolver")
		}
	})

	t.Run("control plane", func(t *testing.T) {
		own, other := internalStatus(t, sa, a.ID), internalStatus(t, sa, b.ID)
		if !strings.Contains(own, " 200") && !strings.Contains(own, " 204") {
			t.Fatalf("A's own internal call answered %q, so the probe proves nothing", own)
		}
		if strings.Contains(other, " 200") || strings.Contains(other, " 204") {
			t.Fatalf("A's agent token opened B's internal API: %q", other)
		}
	})

	t.Run("browser", func(t *testing.T) {
		c := dial(t, a.ConnectURL)
		raw, msg := cdpTry(t, c, 1, "Target.createTarget", map[string]any{"url": "about:blank"}, "")
		if msg != "" {
			t.Fatal(msg)
		}
		var target struct{ TargetID string }
		_ = json.Unmarshal(raw, &target)
		raw, msg = cdpTry(t, c, 2, "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, "")
		if msg != "" {
			t.Fatal(msg)
		}
		var attach struct{ SessionID string }
		_ = json.Unmarshal(raw, &attach)
		// The page's own requests go through the sandbox's egress proxy,
		// which answers a refused destination itself with one of these
		// pages; anything else on the loaded page means the destination
		// answered. A navigation the browser itself fails reached nothing.
		refusal := map[string]bool{"OpenBase blocked this destination": true, "Destination unreachable": true}
		id := 10
		for _, u := range []string{"http://" + net.JoinHostPort(sb.ip, "9223") + "/json/version", "http://" + net.JoinHostPort(sb.ip, "9222") + "/json/version",
			"http://" + sa.gateway + ":" + apiPort + "/v1/sessions", "http://" + control + "/internal/v1/sessions/" + b.ID + "/alive", "http://169.254.169.254/latest/meta-data/"} {
			id++
			raw, msg := cdpTry(t, c, id, "Page.navigate", map[string]any{"url": u}, attach.SessionID)
			var nav struct{ ErrorText string }
			_ = json.Unmarshal(raw, &nav)
			if msg != "" || nav.ErrorText != "" {
				continue
			}
			text, state, ok := pageAfter(t, c, &id, attach.SessionID, u)
			switch {
			case !ok:
				t.Errorf("A's page to %s never finished loading; it last showed %s", u, state)
			case !refusal[strings.TrimSpace(text)]:
				t.Errorf("A's page reached %s: %q", u, text)
			}
		}
		id++
		js := fmt.Sprintf(`new Promise(done => { const w = new WebSocket(%q); w.onopen = () => done("open"); w.onerror = () => done("refused"); setTimeout(() => done("timeout"), 8000) })`, "ws://"+net.JoinHostPort(sb.ip, "9223")+"/")
		if raw, msg := cdpTry(t, c, id, "Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true}, attach.SessionID); msg != "" || strings.Contains(string(raw), `"open"`) {
			t.Errorf("A's page opened a WebSocket to B: %s %s", raw, msg)
		}
	})

	t.Run("links and keys", func(t *testing.T) {
		bu, err := url.Parse(b.ConnectURL)
		if err != nil {
			t.Fatal(err)
		}
		// A tab only B's browser has: a key that shows it reached B.
		marker := "about:blank#" + rand.Text()
		cb := dial(t, b.ConnectURL)
		if _, msg := cdpTry(t, cb, 1, "Target.createTarget", map[string]any{"url": marker}, ""); msg != "" {
			t.Fatal(msg)
		}
		try := func(signingKey string) bool {
			u := *bu
			q := u.Query()
			q.Set("signingKey", signingKey)
			u.RawQuery = q.Encode()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			c, _, err := websocket.Dial(ctx, u.String(), nil) //nolint:bodyclose // Dial owns the response body.
			if err != nil {
				return false
			}
			defer func() { _ = c.CloseNow() }()
			c.SetReadLimit(64 << 20)
			raw, msg := cdpTry(t, c, 1, "Target.getTargets", map[string]any{}, "")
			return msg == "" && strings.Contains(string(raw), marker)
		}
		if !try(bu.Query().Get("signingKey")) {
			t.Fatal("B's own connect URL does not reach B, so the probe proves nothing")
		}
		au, _ := url.Parse(a.ConnectURL)
		guesses := []string{"", au.Query().Get("signingKey"), a.SigningKey}
		for range 40 {
			guesses = append(guesses, rand.Text())
		}
		// B's key with one character changed, at each end.
		bk := []byte(b.SigningKey)
		for _, i := range []int{0, len(bk) / 2, len(bk) - 1} {
			g := append([]byte(nil), bk...)
			g[i] ^= 1
			guesses = append(guesses, string(g))
		}
		for i, g := range guesses {
			if try(g) {
				t.Errorf("guess %d (of %d, length %d) opened B's browser", i, len(guesses), len(g))
			}
		}
		// B's live view with A's live links and with forged tokens.
		var da, dv struct{ DebuggerURL string }
		f.json(t.Context(), "GET", "/v1/sessions/"+a.ID+"/debug", f.key, "").expect(t, 200, &da)
		f.json(t.Context(), "GET", "/v1/sessions/"+a.ID+"/debug?access=view", f.key, "").expect(t, 200, &dv)
		live := []string{"", a.SigningKey}
		for _, l := range []string{da.DebuggerURL, dv.DebuggerURL} {
			u, _ := url.Parse(l)
			live = append(live, u.Query().Get("live"))
		}
		exp := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
		for range 20 {
			sig := make([]byte, 32)
			_, _ = rand.Read(sig)
			live = append(live, exp+".c."+hex.EncodeToString(sig), rand.Text())
		}
		for i, g := range live {
			if r := f.json(t.Context(), "GET", "/live/"+b.ID+"/pages?live="+url.QueryEscape(g), "", ""); r.status != 401 {
				t.Errorf("live guess %d: HTTP %d", i, r.status)
			}
			if r := f.json(t.Context(), "GET", "/live/"+b.ID+"/pages?signingKey="+url.QueryEscape(g), "", ""); r.status != 401 {
				t.Errorf("signing-key guess %d on the live view: HTTP %d", i, r.status)
			}
		}
		// B's handoff with A's handoff token and with guesses.
		var ha, hb struct{ ID, URL string }
		f.json(t.Context(), "POST", "/v1/x/sessions/"+a.ID+"/handoffs", f.key, `{"message":"a"}`).expect(t, 201, &ha)
		f.json(t.Context(), "POST", "/v1/x/sessions/"+b.ID+"/handoffs", f.otherKey, `{"message":"b"}`).expect(t, 201, &hb)
		hu, _ := url.Parse(ha.URL)
		hand := []string{"", hu.Query().Get("token")}
		for range 20 {
			hand = append(hand, rand.Text())
		}
		for i, g := range hand {
			if r := f.json(t.Context(), "GET", "/handoff/"+hb.ID+"/state?token="+url.QueryEscape(g), "", ""); r.status == 200 {
				t.Errorf("handoff guess %d opened B's handoff", i)
			}
			if r := f.json(t.Context(), "GET", "/live/"+b.ID+"/pages?handoff="+hb.ID+"&token="+url.QueryEscape(g), "", ""); r.status == 200 {
				t.Errorf("handoff guess %d opened B's live view", i)
			}
		}
		// B's session through A's project key, by every route that names it.
		for _, path := range []string{"/v1/sessions/" + b.ID, "/v1/sessions/" + b.ID + "/debug", "/v1/sessions/" + b.ID + "/logs", "/v1/sessions/" + b.ID + "/recording", "/v1/x/sessions/" + b.ID} {
			if r := f.json(t.Context(), "GET", path, f.key, ""); r.status != 404 {
				t.Errorf("GET %s with A's project key: HTTP %d", path, r.status)
			}
		}
	})
}

// TestFirewallSessionDNS checks a real session with the session firewall on:
// a page loads by public name through Docker's resolver, and navigating to a
// name that does not exist reports the same error to the CDP client under both
// OPENBASE_EGRESS_PROXY=on (default) and OPENBASE_EGRESS_PROXY=off (where
// Chromium probes public resolvers on port 53 after a DNS failure).
func TestFirewallSessionDNS(t *testing.T) {
	// Skip the public-name load if the host has no internet access.
	internet := false
	if c, err := net.DialTimeout("tcp", "1.1.1.1:443", 3*time.Second); err == nil {
		_ = c.Close()
		internet = true
	}
	for _, proxy := range []string{"on", "off"} {
		t.Run("egress_proxy="+proxy, func(t *testing.T) {
			t.Setenv("OPENBASE_EGRESS_PROXY", proxy)
			f := newStack(t)
			b := f.create(t, f.key, `{"keepAlive":true}`)
			defer f.release(t, f.key, b.ID)
			c := dial(t, b.ConnectURL)
			s := openPage(t, c)
			id := 10
			if internet {
				id++
				raw, msg := cdpTry(t, c, id, "Page.navigate", map[string]any{"url": "https://example.com/"}, s)
				var nav struct{ ErrorText string }
				_ = json.Unmarshal(raw, &nav)
				if msg != "" || nav.ErrorText != "" {
					t.Fatalf("navigate https://example.com/: cdp=%q nav=%q", msg, nav.ErrorText)
				}
				body, state, ok := pageAfter(t, c, &id, s, "https://example.com/")
				if !ok || strings.TrimSpace(body) == "" {
					t.Fatalf("https://example.com/ did not load: ok=%v body=%q state=%s", ok, body, state)
				}
				id++
				if title := evaluate(t, c, id, s, "document.title"); title != "Example Domain" {
					t.Fatalf("https://example.com/ title = %q, want Example Domain", title)
				}
			}
			for _, tc := range []struct {
				url      string
				wantErr  string
				wantBody string
			}{
				{
					url:      "http://no-such-host.invalid/",
					wantErr:  map[string]string{"on": "", "off": "net::ERR_NAME_NOT_RESOLVED"}[proxy],
					wantBody: map[string]string{"on": "Destination unreachable", "off": "DNS_PROBE_FINISHED_NXDOMAIN"}[proxy],
				},
				{
					url:     "https://no-such-host.invalid/",
					wantErr: map[string]string{"on": "net::ERR_TUNNEL_CONNECTION_FAILED", "off": "net::ERR_NAME_NOT_RESOLVED"}[proxy],
				},
			} {
				id++
				start := time.Now()
				raw, msg := cdpTry(t, c, id, "Page.navigate", map[string]any{"url": tc.url}, s)
				elapsed := time.Since(start)
				var nav struct{ ErrorText string }
				_ = json.Unmarshal(raw, &nav)
				if msg != "" || nav.ErrorText != tc.wantErr {
					t.Errorf("proxy=%s %s: cdp=%q navErr=%q, want %q", proxy, tc.url, msg, nav.ErrorText, tc.wantErr)
				}
				if tc.wantBody != "" {
					deadline := time.Now().Add(5 * time.Second)
					var got string
					for {
						id++
						evalRaw, evalMsg := cdpTry(t, c, id, "Runtime.evaluate", map[string]any{
							"expression":    "document.body ? document.body.innerText : ''",
							"returnByValue": true,
						}, s)
						var r struct{ Result struct{ Value string } }
						_ = json.Unmarshal(evalRaw, &r)
						got = strings.TrimSpace(r.Result.Value)
						if evalMsg == "" && strings.Contains(got, tc.wantBody) {
							break
						}
						if time.Now().After(deadline) {
							t.Errorf("proxy=%s %s: page text %q does not contain %q (dur=%s)", proxy, tc.url, got, tc.wantBody, elapsed.Round(time.Millisecond))
							break
						}
						time.Sleep(100 * time.Millisecond)
					}
					t.Logf("proxy=%s %s: dur=%s navErr=%q body=%q", proxy, tc.url, elapsed.Round(time.Millisecond), nav.ErrorText, got)
				} else {
					t.Logf("proxy=%s %s: dur=%s navErr=%q", proxy, tc.url, elapsed.Round(time.Millisecond), nav.ErrorText)
				}
			}
		})
	}
}
