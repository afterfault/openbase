// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func TestCheckAction(t *testing.T) {
	now := time.Now()
	good := contract.ActionReport{Action: contract.Action{ID: "act_0123456789ab", Status: contract.ActionPending, Method: "POST", URL: "https://shop.test/checkout", Summary: "s", CreatedAt: now, UpdatedAt: now}, Screenshot: []byte{0xFF, 0xD8, 0xFF, 0xE0}}
	if err := checkAction(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*contract.ActionReport){
		"id":         func(r *contract.ActionReport) { r.Action.ID = "act_../../x" },
		"status":     func(r *contract.ActionReport) { r.Action.Status = "maybe" },
		"times":      func(r *contract.ActionReport) { r.Action.CreatedAt = time.Time{} },
		"method":     func(r *contract.ActionReport) { r.Action.Method = "" },
		"url":        func(r *contract.ActionReport) { r.Action.URL = strings.Repeat("a", 9000) },
		"summary":    func(r *contract.ActionReport) { r.Action.Summary = strings.Repeat("a", 5000) },
		"warnings":   func(r *contract.ActionReport) { r.Action.Warnings = make([]string, 9) },
		"warning":    func(r *contract.ActionReport) { r.Action.Warnings = []string{strings.Repeat("a", 600)} },
		"screenshot": func(r *contract.ActionReport) { r.Screenshot = []byte("<svg onload=alert(1)>") },
		"big": func(r *contract.ActionReport) {
			r.Screenshot = append([]byte{0xFF, 0xD8, 0xFF}, make([]byte, 1<<20)...)
		},
	} {
		r := good
		change(&r)
		if err := checkAction(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
