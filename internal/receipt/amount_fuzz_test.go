// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import (
	"math/big"
	"regexp"
	"testing"
)

// plainDecimal is the amount form: no sign, exponent or leading zeros, at
// most 18 digits on each side of the point.
var plainDecimal = regexp.MustCompile(`^(0|[1-9][0-9]{0,17})(\.[0-9]{1,18})?$`)

// FuzzParseAmount checks ParseAmount against exact rational arithmetic: an
// amount is read only when it is a whole number of the currency's minor
// units no larger than the cap, never rounded, and it formats back to the
// same value.
func FuzzParseAmount(f *testing.F) {
	for _, s := range []string{"0", "0.00", "12.5", "12.50", "12.500", "12.501", "1000", "0.010000", "1.234", "-1", "1e3", "01", ".5", "5.",
		"999999999999999999", "1000000000000000", "1000000000000000.01", "10000000000000.00", "9223372036854775808", " 1", "1.0000000000000000000"} {
		for _, c := range []string{"USD", "JPY", "KWD", "USDC"} {
			f.Add(s, c)
		}
	}
	f.Fuzz(func(t *testing.T, s, currency string) {
		exp, known := CurrencyExponent(currency)
		got, err := ParseAmount(s, currency)
		want, ok := (*big.Int)(nil), false
		if known && plainDecimal.MatchString(s) {
			r, _ := new(big.Rat).SetString(s)
			r.Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)))
			if r.IsInt() && r.Num().Cmp(big.NewInt(maxMinor)) <= 0 {
				want, ok = r.Num(), true
			}
		}
		if ok != (err == nil) {
			t.Fatalf("ParseAmount(%q, %q) = %d, %v; reference ok %v", s, currency, got, err, ok)
		}
		if !ok {
			return
		}
		if want.Int64() != got {
			t.Fatalf("ParseAmount(%q, %q) = %d, want %s", s, currency, got, want)
		}
		if back, err := ParseAmount(FormatAmount(got, currency), currency); err != nil || back != got {
			t.Fatalf("FormatAmount(%d, %q) = %q reads back as %d, %v", got, currency, FormatAmount(got, currency), back, err)
		}
	})
}
