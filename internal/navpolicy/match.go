// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package navpolicy

// URLPattern is one URL pattern in the navigation-policy syntax
// (scheme://host[:port][/path[?query]], "*" wildcards), for other features
// that name URLs the same way, such as safe-action rules.
type URLPattern struct{ p pattern }

// ParseURLPattern validates raw. The error says what is wrong with it, without
// repeating raw.
func ParseURLPattern(raw string) (URLPattern, error) {
	p, err := parsePattern(raw)
	if err != nil {
		return URLPattern{}, err
	}
	return URLPattern{p}, nil
}

// String is the pattern as written, trimmed.
func (u URLPattern) String() string { return u.p.raw }

// Match reports whether the request URL raw matches. A URL that does not parse
// as a network URL matches nothing.
func (u URLPattern) Match(raw string) bool {
	c, err := ParseURL(raw)
	if err != nil {
		return false
	}
	return u.p.match(c)
}
