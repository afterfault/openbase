// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var labelKey = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,126}[a-z0-9])?$`)

// ParseLabels reads comma-separated key=value Docker labels
// (OPENBASE_SESSION_LABELS). Keys are 1-128 of lowercase letters, digits,
// '.', '-' and '_'; values have no commas, no control characters and at most
// 256 characters. An empty string is no labels.
func ParseLabels(s string) (map[string]string, error) {
	var out map[string]string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		k, v, ok := strings.Cut(item, "=")
		if !ok || !labelKey.MatchString(k) {
			return nil, fmt.Errorf("%q is not key=value with a key of lowercase letters, digits, '.', '-' or '_'", item)
		}
		if len(v) > 256 || strings.ContainsFunc(v, unicode.IsControl) {
			return nil, fmt.Errorf("the value of %s is longer than 256 characters or has control characters", k)
		}
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("%s is given twice", k)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out, nil
}
