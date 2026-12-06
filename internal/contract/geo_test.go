// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package contract

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// Every country's defaults are a locale of that country and a zone the tz
// database has.
func TestCountryDefaults(t *testing.T) {
	tag := regexp.MustCompile(`^[a-z]{2,3}-[A-Z]{2}$`)
	for code := range countryDefaults {
		locale, zone, ok := CountryDefaults(code)
		if !ok || !tag.MatchString(locale) || !strings.HasSuffix(locale, "-"+code) {
			t.Errorf("%s: locale %q", code, locale)
		}
		if _, err := time.LoadLocation(zone); err != nil || zone == "" {
			t.Errorf("%s: zone %q: %v", code, zone, err)
		}
	}
	for _, code := range []string{"", "de", "ZZ", "DEU"} {
		if _, _, ok := CountryDefaults(code); ok {
			t.Errorf("%q has defaults", code)
		}
	}
}
