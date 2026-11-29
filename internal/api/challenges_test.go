// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"strings"
	"testing"
	"time"

	"github.com/afterfault/openbase/internal/contract"
)

func TestCheckChallenge(t *testing.T) {
	good := contract.Challenge{ID: "chl_0123456789abcdef", Vendor: contract.ChallengeRecaptcha, Kind: contract.ChallengeWidget, URL: "https://a.example/", DetectedAt: time.Now()}
	if err := checkChallenge(good); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*contract.Challenge){
		"vendor":     func(c *contract.Challenge) { c.Vendor = "arkose" },
		"kind":       func(c *contract.Challenge) { c.Kind = "audio" },
		"id":         func(c *contract.Challenge) { c.ID = "chl_../../x" },
		"url":        func(c *contract.Challenge) { c.URL = strings.Repeat("a", 9000) },
		"screenshot": func(c *contract.Challenge) { c.Screenshot = "not base64!" },
	} {
		c := good
		mutate(&c)
		if checkChallenge(c) == nil {
			t.Errorf("accepted a bad %s", name)
		}
	}
}
