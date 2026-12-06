// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package browser

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/passkey"
	"github.com/coder/websocket"
)

// Attack tests for the passkey relay's Go side, against a scripted CDP
// browser whose relay worker the test controls: the worker's memory can be
// changed by code a CDP client planted there (docs/passkeys.md), so what it
// reports after a claim is not trusted.

func relayOptions(rp, origin, challenge string) string {
	b, _ := json.Marshal(map[string]any{"rpId": rp, "challenge": challenge,
		"extensions": map[string]any{"remoteDesktopClientOverride": map[string]any{"origin": origin, "sameOriginWithAncestors": true}}})
	return string(b)
}

func createOptions(rp, origin, challenge, user string) string {
	b, _ := json.Marshal(map[string]any{"rp": map[string]any{"id": rp}, "user": map[string]any{"name": user}, "challenge": challenge,
		"extensions": map[string]any{"remoteDesktopClientOverride": map[string]any{"origin": origin, "sameOriginWithAncestors": false}}})
	return string(b)
}

// getResponse is a sign-in answer made on origin, for its host as the RP ID.
func getResponse(challenge, origin string) []byte {
	cd, _ := json.Marshal(map[string]string{"type": "webauthn.get", "challenge": challenge, "origin": origin})
	u, _ := url.Parse(origin)
	h := sha256.Sum256([]byte(u.Hostname()))
	resp, _ := json.Marshal(map[string]any{"id": "x", "rawId": "x", "type": "public-key", "response": map[string]string{
		"clientDataJSON": base64.RawURLEncoding.EncodeToString(cd), "authenticatorData": base64.RawURLEncoding.EncodeToString(append(h[:], 5, 0, 0, 0, 0)), "signature": "AA"}})
	return resp
}

// relayFake is a browser with pages and the relay's service worker.
type relayFake struct {
	mu      sync.Mutex
	targets []any
	// kind and options are the request the worker holds; later, when set,
	// is what list() reports once the request is claimed.
	kind, options, later string
	claimed              bool
	failed, completed    []string
	emit                 func(method string, params any)
	acts                 []Activity
}

func (f *relayFake) view(options string) map[string]any {
	return map[string]any{"requestId": 7, "type": f.kind, "claimed": f.claimed, "options": options, "deadline": float64(time.Now().Add(time.Minute).UnixMilli())}
}

func (f *relayFake) handle(method string, p map[string]any) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "Target.getTargets":
		return map[string]any{"targetInfos": f.targets}
	case "Target.attachToTarget":
		return map[string]any{"sessionId": "S1"}
	case "Page.getFrameTree":
		return map[string]any{"frameTree": map[string]any{"frame": map[string]any{"securityOrigin": "https://rp.test"}}}
	case "Runtime.evaluate":
		expr, _ := p["expression"].(string)
		value := func(v any) any { return map[string]any{"result": map[string]any{"value": v}} }
		switch {
		case strings.HasPrefix(expr, "self.__obPasskey.list()"):
			if f.kind == "" {
				return value([]any{})
			}
			if !f.claimed {
				return value([]any{f.view("")})
			}
			if f.later != "" {
				return value([]any{f.view(f.later)})
			}
			return value([]any{f.view(f.options)})
		case strings.HasPrefix(expr, "self.__obPasskey.claim("):
			if f.claimed {
				return value(nil)
			}
			f.claimed = true
			return value(f.view(f.options))
		case strings.HasPrefix(expr, "self.__obPasskey.fail("):
			f.failed = append(f.failed, expr)
			f.kind = ""
			return value(true)
		case strings.HasPrefix(expr, "self.__obPasskey.complete("):
			f.completed = append(f.completed, expr)
			f.kind = ""
			return value(true)
		case strings.HasPrefix(expr, "self.__obPasskey"):
			return value(true)
		}
		return map[string]any{"result": map[string]any{"type": "string", "value": "complete"}}
	}
	return nil
}

// startRelay connects to a fake browser that shows https://rp.test.
func startRelay(t *testing.T, f *relayFake, gate PasskeyGate) *Browser {
	t.Helper()
	if f.targets == nil {
		f.targets = []any{
			map[string]any{"targetId": "T1", "type": "page", "url": "https://rp.test/login"},
			map[string]any{"targetId": "W1", "type": "service_worker", "url": "chrome-extension://" + passkey.ExtensionID + "/relay.js"},
		}
	}
	defaults := json.RawMessage(`{"sessionId":"S1","targetId":"T1"}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		var wmu sync.Mutex
		send := func(v any) {
			b, _ := json.Marshal(v)
			wmu.Lock()
			defer wmu.Unlock()
			_ = c.Write(context.Background(), websocket.MessageText, b)
		}
		f.mu.Lock()
		f.emit = func(method string, params any) {
			send(map[string]any{"method": method, "params": params, "sessionId": "S1"})
		}
		f.mu.Unlock()
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID     int64          `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &m) != nil {
				return
			}
			go func() {
				res := f.handle(m.Method, m.Params)
				if res == nil {
					res = defaults
				}
				send(map[string]any{"id": m.ID, "result": res})
			}()
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	b, err := connect(ctx, "s1", "ws"+strings.TrimPrefix(srv.URL, "http"), "", nil, func(a Activity) {
		f.mu.Lock()
		f.acts = append(f.acts, a)
		f.mu.Unlock()
	}, func(b *Browser) { b.gate = gate })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	if err := b.waitRelay(ctx); err != nil {
		t.Fatal(err)
	}
	return b
}

// request makes the worker announce request 7 and waits until it is
// offered (passkey.requested) or refused.
func (f *relayFake) request(t *testing.T, kind, options string) (offered map[string]any) {
	t.Helper()
	f.mu.Lock()
	f.kind, f.options = kind, options
	emit := f.emit
	f.mu.Unlock()
	emit("Runtime.bindingCalled", map[string]any{"name": passkey.Binding, "payload": `{"kind":"request","requestId":7,"type":"` + kind + `"}`})
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		for _, a := range f.acts {
			if a.Type == EventPasskeyRequested {
				offered = a.Data
			}
		}
		done := offered != nil || len(f.failed) > 0
		f.mu.Unlock()
		if done {
			return offered
		}
	}
	return nil
}

func human(context.Context, string) (bool, error) { return true, nil }

// The person is shown one request; the worker then reports another site,
// origin and challenge. That request is neither served nor answered: it is
// refused.
func TestPasskeyOptionsPinnedAtClaim(t *testing.T) {
	f := &relayFake{}
	b := startRelay(t, f, human)
	offered := f.request(t, "get", relayOptions("rp.test", "https://rp.test", "b25l"))
	if offered == nil || offered["rpId"] != "rp.test" {
		t.Fatalf("not offered: %v", offered)
	}
	f.mu.Lock()
	f.later = relayOptions("bank.test", "https://bank.test", "YXR0YWNr")
	f.mu.Unlock()
	ctx := t.Context()
	if r, err := b.Passkey(ctx, 7); !errors.Is(err, ErrPasskeyGone) {
		t.Fatalf("served a request changed after it was shown: %+v %v", r, err)
	}
	if err := b.AnswerPasskey(ctx, 7, getResponse("YXR0YWNr", "https://bank.test")); !errors.Is(err, ErrPasskeyGone) {
		t.Fatalf("answer to a changed request: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.completed) != 0 {
		t.Fatal("complete() ran for a changed request")
	}
	if len(f.failed) == 0 || !strings.Contains(f.failed[0], "changed") {
		t.Fatalf("changed request not refused: %v", f.failed)
	}
}

// A change only to the challenge is caught too, and the list endpoint does
// not serve it either.
func TestPasskeyChallengeSwapRefused(t *testing.T) {
	f := &relayFake{}
	b := startRelay(t, f, human)
	if f.request(t, "get", relayOptions("rp.test", "https://rp.test", "b25l")) == nil {
		t.Fatal("not offered")
	}
	f.mu.Lock()
	f.later = relayOptions("rp.test", "https://rp.test", "YXR0YWNr")
	f.mu.Unlock()
	list, err := b.Passkeys(t.Context())
	if err != nil || len(list) != 0 {
		t.Fatalf("served: %v %v", list, err)
	}
}

// The request as shown is served and answered; an answer for another
// challenge is refused.
func TestPasskeyPinnedServedAndAnswered(t *testing.T) {
	f := &relayFake{}
	b := startRelay(t, f, human)
	if f.request(t, "get", relayOptions("rp.test", "https://rp.test", "b25l")) == nil {
		t.Fatal("not offered")
	}
	ctx := t.Context()
	r, err := b.Passkey(ctx, 7)
	if err != nil || r.RPID != "rp.test" || r.Challenge != "b25l" || r.Tab == "" {
		t.Fatalf("served %+v %v", r, err)
	}
	var re *PasskeyResponseError
	if err := b.AnswerPasskey(ctx, 7, getResponse("YXR0YWNr", "https://rp.test")); !errors.As(err, &re) {
		t.Fatalf("answer for another challenge: %v", err)
	}
	if err := b.AnswerPasskey(ctx, 7, getResponse("b25l", "https://rp.test")); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.completed) != 1 {
		t.Fatalf("complete() calls: %d", len(f.completed))
	}
}

// A request this connection did not claim (another connection's) is not
// served: there is no claim here to check it against.
func TestPasskeyOtherClaimNotServed(t *testing.T) {
	f := &relayFake{kind: "get", options: relayOptions("rp.test", "https://rp.test", "b25l"), claimed: true}
	b := startRelay(t, f, nil)
	list, err := b.Passkeys(t.Context())
	if err != nil || len(list) != 0 {
		t.Fatalf("served another connection's request: %v %v", list, err)
	}
	if _, err := b.Passkey(t.Context(), 7); !errors.Is(err, ErrPasskeyElsewhere) {
		t.Fatalf("read another connection's request: %v", err)
	}
	if err := b.AnswerPasskey(t.Context(), 7, getResponse("b25l", "https://rp.test")); !errors.Is(err, ErrPasskeyElsewhere) {
		t.Fatalf("answered another connection's request: %v", err)
	}
	// A give-back refuses it all the same.
	if err := b.RefusePasskeys(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.failed) != 1 {
		t.Fatalf("give-back refused %d requests", len(f.failed))
	}
}

// Control goes back to the agent after the gate read "human" and before
// the claim: the give-back finds nothing claimed, so the claimer must
// refuse the request itself, and never offer it.
func TestPasskeyGiveBackBeforeClaim(t *testing.T) {
	var person atomic.Bool
	person.Store(true)
	read, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f := &relayFake{}
	b := startRelay(t, f, func(context.Context, string) (bool, error) {
		h := person.Load()
		once.Do(func() {
			close(read)
			<-release
		})
		return h, nil
	})
	go func() {
		<-read
		person.Store(false) // SetControl writes agent, then refuses what is claimed
		_ = b.RefusePasskeys(t.Context())
		close(release)
	}()
	offered := f.request(t, "get", relayOptions("rp.test", "https://rp.test", "b25l"))
	f.mu.Lock()
	defer f.mu.Unlock()
	if offered != nil {
		t.Fatalf("offered after give-back: %v", offered)
	}
	if len(f.failed) != 1 || !strings.Contains(f.failed[0], "a person controls") {
		t.Fatalf("not refused: %v", f.failed)
	}
}

// A request from a cross-site frame found only as a frame target is not
// put on a tab it may not belong to.
func TestPasskeyCrossSiteFrameNoTab(t *testing.T) {
	f := &relayFake{targets: []any{
		map[string]any{"targetId": "T1", "type": "page", "url": "https://bank.test/"},
		map[string]any{"targetId": "F1", "type": "iframe", "url": "https://pay.test/widget"},
		map[string]any{"targetId": "W1", "type": "service_worker", "url": "chrome-extension://" + passkey.ExtensionID + "/relay.js"},
	}}
	startRelay(t, f, human)
	opts := createOptions("pay.test", "https://pay.test", "b25l", "alice@example.com")
	offered := f.request(t, "create", opts)
	if offered == nil {
		t.Fatal("not offered")
	}
	if _, ok := offered["tab"]; ok {
		t.Fatalf("frame request put on a tab: %v", offered)
	}
}

// The account name of a create request is not in the activity stream; the
// person reads it with the request.
func TestPasskeyUserNameNotInStream(t *testing.T) {
	f := &relayFake{}
	b := startRelay(t, f, human)
	offered := f.request(t, "create", createOptions("rp.test", "https://rp.test", "b25l", "alice@example.com"))
	if offered == nil {
		t.Fatal("not offered")
	}
	if _, ok := offered["userName"]; ok {
		t.Fatalf("passkey.requested carries the account name: %v", offered)
	}
	r, err := b.Passkey(t.Context(), 7)
	if err != nil || r.UserName != "alice@example.com" {
		t.Fatalf("request read: %+v %v", r, err)
	}
}
