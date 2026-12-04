// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package safeaction

import (
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

func TestFetchPatterns(t *testing.T) {
	p, err := Compile(&contract.SafeActions{Mode: "hold"})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.FetchPatterns(); len(got) == 0 || got[0]["requestStage"] != "Request" && got[0]["resourceType"] == "" {
		t.Fatalf("patterns: %v", got)
	}
	all, err := Compile(&contract.SafeActions{Mode: "hold", Rules: []contract.SafeRule{{Action: "hold", Methods: []string{"GET"}, URL: "https://x.test/delete*"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := all.FetchPatterns(); len(got) != 1 || got[0]["urlPattern"] != "*" {
		t.Fatalf("a rule holding GET pauses every request: %v", got)
	}
}

func TestRecordMasksSecrets(t *testing.T) {
	a := Record(Request{SessionID: "s", Method: "POST", URL: "https://x.test/login?token=abc123", ResourceType: "Document",
		Headers:     map[string]string{"Authorization": "Bearer secret-value", "Content-Type": "application/x-www-form-urlencoded"},
		HasPostData: true, Body: []byte("user=ada&password=hunter2")}, "", nil)
	text := a.URL + a.Summary
	for _, f := range a.Body.Fields {
		text += f.Name + "=" + f.Value
	}
	for _, h := range a.Headers {
		text += h.Name + h.Value
	}
	for _, secret := range []string{"abc123", "secret-value", "hunter2"} {
		if strings.Contains(text, secret) {
			t.Fatalf("record shows %q: %s", secret, text)
		}
	}
	if a.RequestDigest == "" || a.Method != "POST" {
		t.Fatalf("record: %+v", a)
	}
	page := BlockedPage("r1", "POST", "https://x.test/pay")
	if page["requestId"] != "r1" || page["responseCode"] == nil {
		t.Fatalf("blocked page: %v", page)
	}
}
