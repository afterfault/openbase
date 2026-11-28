// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package hostmatch

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// errHost means a host is not a valid DNS name or IP literal.
var errHost = errors.New("invalid host")

// profile maps a host the way a URL parser does for lookup (UTS #46 without
// transitional mapping): case folding, full-width forms and other
// compatibility mappings, then punycode. Underscores and "--" in the third
// and fourth positions occur in real host names, as they do in Chromium.
var profile = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(false), idna.CheckHyphens(false))

// Canonical canonicalises a URL host: lowercase, no trailing dot, punycode for
// IDNs, and IP literals in one form. IPv4 in decimal, octal or hex parts
// ("2130706433", "0x7f.1", "0177.0.0.1") becomes dotted decimal, IPv4-mapped
// IPv6 becomes IPv4, and IPv6 loses its brackets. Zones and percent escapes
// are rejected.
func Canonical(raw string) (string, error) {
	h := raw
	if strings.HasPrefix(h, "[") {
		if !strings.HasSuffix(h, "]") {
			return "", errHost
		}
		ip, err := netip.ParseAddr(h[1 : len(h)-1])
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return "", errHost
		}
		return ip.Unmap().String(), nil
	}
	if h == "" || strings.ContainsAny(h, "%[] /\\@") || len(h) > 1024 {
		return "", errHost
	}
	if strings.Contains(h, ":") {
		ip, err := netip.ParseAddr(h)
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return "", errHost
		}
		return ip.Unmap().String(), nil
	}
	ascii, err := profile.ToASCII(strings.TrimSuffix(h, "."))
	if err != nil {
		return "", errHost
	}
	// Mapping can turn a full-width dot into a trailing one.
	ascii = strings.TrimSuffix(strings.ToLower(ascii), ".")
	if endsInNumber(ascii) {
		ip, ok := parseIPv4(ascii)
		if !ok {
			return "", errHost
		}
		return ip.String(), nil
	}
	if ascii == "" || len(ascii) > 253 {
		return "", errHost
	}
	for label := range strings.SplitSeq(ascii, ".") {
		if label == "" || len(label) > 63 {
			return "", errHost
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return "", errHost
			}
		}
	}
	return ascii, nil
}

// endsInNumber follows the WHATWG URL standard: a host whose last label is
// numeric or 0x-hex is parsed as IPv4, and fails if it is not one.
func endsInNumber(h string) bool {
	last := h[strings.LastIndexByte(h, '.')+1:]
	if last == "" {
		return false
	}
	if strings.HasPrefix(last, "0x") {
		for _, c := range last[2:] {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return false
			}
		}
		return true
	}
	for _, c := range last {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func parseIPv4(h string) (netip.Addr, bool) {
	parts := strings.Split(h, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	nums := make([]uint64, len(parts))
	for i, p := range parts {
		n, ok := ipv4Number(p)
		if !ok || (i < len(parts)-1 && n > 255) {
			return netip.Addr{}, false
		}
		nums[i] = n
	}
	last := nums[len(nums)-1]
	if last >= 1<<(8*(5-len(parts))) {
		return netip.Addr{}, false
	}
	v := last
	for i, n := range nums[:len(nums)-1] {
		v += n << (8 * (3 - i))
	}
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), true //nolint:gosec // v < 1<<32: every part was range-checked above.
}

func ipv4Number(p string) (uint64, bool) {
	if p == "" {
		return 0, false
	}
	base, digits := 10, p
	switch {
	case strings.HasPrefix(p, "0x"):
		base, digits = 16, p[2:]
		if digits == "" {
			return 0, true
		}
	case len(p) > 1 && p[0] == '0':
		base, digits = 8, p[1:]
	}
	n, err := strconv.ParseUint(digits, base, 64)
	return n, err == nil
}
