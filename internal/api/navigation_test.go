// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

func TestNavigationParams(t *testing.T) {
	project := &contract.NavigationRules{BlockedDomains: []string{"a.test"}}
	p, err := navigationParams(project, json.RawMessage(`{"allowedDomains":["B.test."],"downloads":"block"}`))
	if err != nil || p == nil || len(p.Layers) != 2 || p.Layers[1].AllowedDomains[0] != "b.test" || !p.BlockDownloads() {
		t.Fatalf("%+v %v", p, err)
	}
	if p, err := navigationParams(nil, json.RawMessage("null")); p != nil || err != nil {
		t.Fatalf("null override: %+v %v", p, err)
	}
	if p, err := navigationParams(nil, json.RawMessage(`{}`)); p != nil || err != nil {
		t.Fatalf("empty override: %+v %v", p, err)
	}
	for _, raw := range []string{`[]`, `{"allowedDomains":["*"]}`, `{"x":1}`, `{"maxDownloadBytes":"1"}`, `"a"`} {
		_, err := navigationParams(project, json.RawMessage(raw))
		var pr problem
		if !errors.As(err, &pr) || pr.code != 400 || !strings.HasPrefix(pr.message, "browserSettings.navigationPolicy ") {
			t.Errorf("%s: %v", raw, err)
		}
	}
	// The override reaches the sealed egress settings, and a server without
	// the proxy refuses it rather than ignoring it.
	req := createRequest{BrowserSettings: settings{NavigationPolicy: json.RawMessage(`{"blockedUrls":["https://a.test/x"]}`)}}
	in, err := req.params(config.Config{SecretKey: "0123456789abcdef0123456789abcdef"}, store.Project{}, project, nil)
	if err != nil || len(in.Egress) == 0 {
		t.Fatalf("egress not sealed: %v", err)
	}
	if _, err := req.params(config.Config{EgressDisabled: true}, store.Project{}, nil, nil); err == nil || !strings.Contains(err.Error(), "navigation policies need the egress proxy") {
		t.Fatalf("egress disabled: %v", err)
	}
	if _, err := (createRequest{}).params(config.Config{EgressDisabled: true}, store.Project{}, project, nil); err == nil {
		t.Fatal("a project policy was ignored without the proxy")
	}
	if _, err := (createRequest{}).params(config.Config{EgressDisabled: true}, store.Project{}, &contract.NavigationRules{}, nil); err != nil {
		t.Fatalf("an empty project policy needs no proxy: %v", err)
	}
}

func TestCheckViolation(t *testing.T) {
	ok := contract.NavigationViolation{At: time.Now(), Kind: "url", Source: "browser", Target: "https://a.test/", Rule: "r"}
	if err := checkViolation(ok); err != nil {
		t.Fatal(err)
	}
	for _, v := range []contract.NavigationViolation{
		{At: ok.At, Kind: "other", Source: "browser"}, {At: ok.At, Kind: "url", Source: "other"}, {Kind: "url", Source: "browser"},
		{At: ok.At, Kind: "url", Source: "browser", Target: strings.Repeat("x", 2049)},
	} {
		if checkViolation(v) == nil {
			t.Errorf("accepted %+v", v)
		}
	}
}

func TestAllowedDomainsCanonical(t *testing.T) {
	e, err := egressParams(config.Config{}, nil, []string{"*.MÜNCHEN.de.", " Example.COM "}, false, nil, "")
	if err != nil || e.AllowedDomains[0] != "xn--mnchen-3ya.de" || e.AllowedDomains[1] != "example.com" {
		t.Fatalf("%+v %v", e, err)
	}
	for _, d := range []string{"a/b", "a b", "a@b", "[::1]", "", "a%2eb"} {
		if _, err := egressParams(config.Config{}, nil, []string{d}, false, nil, ""); err == nil {
			t.Errorf("accepted %q", d)
		}
	}
}
