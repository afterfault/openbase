// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package login

import (
	"os"
	"regexp"
	"strings"
	"time"
)

var (
	posixLocale = regexp.MustCompile(`^([a-z]{2,3})(?:_([A-Z]{2}))?`)
	zoneLink    = regexp.MustCompile(`zoneinfo/(.+)$`)
)

// localLocale is this machine's locale as a BCP 47 tag ("en_GB.UTF-8"
// becomes "en-GB"), from LC_ALL, LC_MESSAGES or LANG; empty when unset or
// the POSIX default.
func localLocale() string {
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		v := os.Getenv(k)
		if v == "" {
			continue
		}
		m := posixLocale.FindStringSubmatch(v)
		if m == nil {
			return ""
		}
		if m[2] == "" {
			return m[1]
		}
		return m[1] + "-" + m[2]
	}
	return ""
}

// localZone is this machine's IANA timezone, from TZ or the
// /etc/localtime link; empty when neither names one.
func localZone() string {
	z := strings.TrimPrefix(os.Getenv("TZ"), ":")
	if z == "" {
		if target, err := os.Readlink("/etc/localtime"); err == nil {
			if m := zoneLink.FindStringSubmatch(target); m != nil {
				z = m[1]
			}
		}
	}
	if z == "" || z == "Local" || strings.HasPrefix(z, "/") {
		return ""
	}
	if _, err := time.LoadLocation(z); err != nil {
		return ""
	}
	return z
}
