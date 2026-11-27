// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package agent

import (
	"strings"
	"testing"
)

// rrweb's MIT license requires its copyright and permission notice in every
// copy, so the binary that embeds the bundle must carry the text.
func TestLicensesCarryRRWebNotice(t *testing.T) {
	got := Licenses()
	for _, want := range []string{
		"AGPL-3.0-only",
		"Copyright (c) 2018 Contributors (https://github.com/rrweb-io/rrweb/graphs/contributors) and SmartX Inc.",
		"Permission is hereby granted, free of charge",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Licenses() is missing %q", want)
		}
	}
}

// A generated notices file replaces the placeholder and already carries
// rrweb's license, so it is printed once.
func TestLicensesUsesGeneratedNotices(t *testing.T) {
	saved := thirdPartyNotices
	t.Cleanup(func() { thirdPartyNotices = saved })
	thirdPartyNotices = "THIRD-PARTY NOTICES\n\nrrweb section\n"
	got := Licenses()
	if !strings.HasSuffix(got, thirdPartyNotices) || strings.Contains(got, "Permission is hereby granted") {
		t.Errorf("Licenses() = %q", got)
	}
}
