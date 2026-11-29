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
		"digest":     func(r *contract.ActionReport) { r.Action.RequestDigest = "sha256:xyz" },
		"salt":       func(r *contract.ActionReport) { r.RequestSalt = make([]byte, 16) },
		"completion": func(r *contract.ActionReport) { r.Action.Completion = &contract.ActionCompletion{At: now, Status: 200} },
	} {
		r := good
		change(&r)
		if err := checkAction(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckActionCompletion(t *testing.T) {
	now := time.Now()
	digest := "sha256:" + strings.Repeat("ab", 32)
	good := contract.ActionReport{Action: contract.Action{ID: "act_0123456789ab", Status: contract.ActionApproved, Method: "POST", URL: "https://shop.test/checkout", Summary: "s", CreatedAt: now, UpdatedAt: now,
		RequestDigest: digest, Completion: &contract.ActionCompletion{At: now, Status: 303, OrderID: "A-1001", OrderIDSource: "location", ResponseDigest: digest}}, RequestSalt: make([]byte, 32)}
	if err := checkAction(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*contract.ActionCompletion, *contract.Action){
		"not approved":  func(_ *contract.ActionCompletion, a *contract.Action) { a.Status = contract.ActionRejected },
		"no time":       func(c *contract.ActionCompletion, _ *contract.Action) { c.At = time.Time{} },
		"status":        func(c *contract.ActionCompletion, _ *contract.Action) { c.Status = 99 },
		"status high":   func(c *contract.ActionCompletion, _ *contract.Action) { c.Status = 600 },
		"digest":        func(c *contract.ActionCompletion, _ *contract.Action) { c.ResponseDigest = "md5:00" },
		"long order":    func(c *contract.ActionCompletion, _ *contract.Action) { c.OrderID = strings.Repeat("1", 65) },
		"control order": func(c *contract.ActionCompletion, _ *contract.Action) { c.OrderID = "1\u202e2" },
		"no source":     func(c *contract.ActionCompletion, _ *contract.Action) { c.OrderIDSource = "" },
		"no order":      func(c *contract.ActionCompletion, _ *contract.Action) { c.OrderID = "" },
		"source":        func(c *contract.ActionCompletion, _ *contract.Action) { c.OrderIDSource = "guess" },
	} {
		r := good
		a := r.Action
		c := *a.Completion
		change(&c, &a)
		a.Completion = &c
		r.Action = a
		if err := checkAction(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReceiptDecider(t *testing.T) {
	for by, want := range map[string]bool{"api": true, "live-view": true, "handoff:h_1": true, "mcp": false, "timeout": false, "session_end": false, "": false} {
		if receiptDecider(by) != want {
			t.Errorf("%q: %v", by, !want)
		}
	}
}
