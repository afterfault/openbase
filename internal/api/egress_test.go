// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/json"
	"testing"

	"github.com/afterfault/openbase/internal/config"
)

func TestEgressParams(t *testing.T) {
	cfg := config.Config{ProxyPool: []string{"http://user:pw@pool.internal:3128"}}
	e, err := egressParams(cfg, json.RawMessage(`[{"type":"external","server":"proxy.example:8080","username":"u","password":"p","domainPattern":".*[.]gov"},{"type":"none","domainPattern":"example[.]com"},{"type":"browserbase"}]`), []string{"*.Example.com"}, true, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Routes) != 3 || e.Routes[0].Server != "http://proxy.example:8080" || e.Routes[0].Password != "p" || e.Routes[1].Server != "" ||
		e.Routes[2].Server != "http://pool.internal:3128" || e.Routes[2].Password != "pw" || !e.Routes[2].Trusted {
		t.Fatalf("routes %+v", e.Routes)
	}
	if e.AllowedDomains[0] != "example.com" || !e.IgnoreCertificateErrors {
		t.Fatalf("%+v", e)
	}
	if e, err := egressParams(cfg, nil, nil, false, nil, ""); e != nil || err != nil {
		t.Fatal("no settings should mean no egress block")
	}
	for _, raw := range []string{`true`, `[{"type":"browserbase","geolocation":{"country":"US"}}]`, `[{"type":"external","server":"ftp://x"}]`,
		`[{"type":"external","server":"http://u:p@x:1"}]`, `[{"type":"none","domainPattern":"("}]`, `[{"type":"other"}]`, `"yes"`} {
		if _, err := egressParams(config.Config{}, json.RawMessage(raw), nil, false, nil, ""); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, err := egressParams(config.Config{EgressDisabled: true}, nil, []string{"a.com"}, false, nil, ""); err == nil {
		t.Error("accepted allowedDomains with egress disabled")
	}
}
