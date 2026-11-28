// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/afterfault/openbase/internal/config"
	"github.com/afterfault/openbase/internal/store"
)

func TestUnsupportedCreateOptions(t *testing.T) {
	for _, option := range []struct{ name, value string }{
		{"browserSettings.solveCaptchas", `{"browserSettings":{"solveCaptchas":true}}`}, {"browserSettings.advancedStealth", `{"browserSettings":{"advancedStealth":true}}`},
		{"browserSettings.verified", `{"browserSettings":{"verified":true}}`}, {"browserSettings.os", `{"browserSettings":{"os":"mac"}}`},
		{"browserSettings.riskPolicyId", `{"browserSettings":{"riskPolicyId":"id"}}`},
	} {
		var req createRequest
		if err := json.Unmarshal([]byte(option.value), &req); err != nil {
			t.Fatal(err)
		}
		_, err := req.params(config.Config{}, store.Project{}, nil)
		if err == nil || !strings.Contains(err.Error(), option.name+" is not supported yet") {
			t.Errorf("missing option-specific rejection for %s", option.name)
		}
	}
}
func TestRejectInvalidArchives(t *testing.T) {
	for _, paths := range [][]string{{"file.txt"}, {"one/manifest.json", "other/readme"}, {"./manifest.json"}, {"manifest.json"}} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		for _, p := range paths {
			e, err := z.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = io.WriteString(e, "not JSON"); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		var p problem
		if err := validateArchive(bytes.NewReader(b.Bytes()), int64(b.Len())); !errors.As(err, &p) || p.code != 400 {
			t.Errorf("invalid archive accepted: %v", paths)
		}
	}
}
