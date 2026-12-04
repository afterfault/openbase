// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"slices"
	"testing"
)

func TestPermissionGrantNormalize(t *testing.T) {
	g, err := PermissionGrant{Origin: "https://meet.example.com/room/42?x=1", Permissions: []string{"camera", "Microphone", "videoCapture"}}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if g.Origin != "https://meet.example.com" || !slices.Equal(g.Permissions, []string{"videoCapture", "audioCapture"}) {
		t.Fatalf("normalized %+v", g)
	}
	for _, bad := range []PermissionGrant{
		{Origin: "meet.example.com", Permissions: []string{"camera"}},
		{Origin: "file:///etc/passwd", Permissions: []string{"camera"}},
		{Origin: "https://a.example", Permissions: nil},
		{Origin: "https://a.example", Permissions: []string{"midiSysex"}},
	} {
		if _, err := bad.Normalize(); err == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
}
