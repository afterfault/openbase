// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"testing"

	"github.com/afterfault/openbase/internal/contract"
)

// A choice taken from the page holds no personal data (review of PR #42).
func TestPageChoiceSkipsPersonalData(t *testing.T) {
	for v, want := range map[string]bool{
		"jane@example.com": true, "+1 (555) 123-4567": true, "4111 1111 1111 1111": true, "1 Main St": true, "221B Baker Street": true,
		"Electric kettle, 1.7 l": false, "SKU-12345": false, "kettle": false, "Model 3000": false,
	} {
		if personal(v) != want {
			t.Errorf("personal(%q) = %v", v, !want)
		}
	}
	body := &contract.ActionBody{Fields: []contract.ActionField{{Name: "name", Value: "Jane Doe"}, {Name: "title", Value: "Dr"}}}
	if p := pageProduct(body); p != "" {
		t.Errorf("name or title taken as the product: %q", p)
	}
	body.Fields = append(body.Fields, contract.ActionField{Name: "sku", Value: "KT-17"})
	if p := pageProduct(body); p != "KT-17" {
		t.Errorf("product %q", p)
	}
	if u := pageURL("https://Shop.test/a/b?email=x%40y.z#frag"); u != "https://shop.test/a/b" {
		t.Errorf("pageURL = %q", u)
	}
}
