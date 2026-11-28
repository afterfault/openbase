// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

// errASCII means a value cannot be an RFC 8941 String: it holds a character
// outside printable ASCII.
var errASCII = errors.New("value is not printable ASCII")

// sfString serializes s as an RFC 8941 String.
func sfString(s string) (string, error) {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e {
			return "", errASCII
		}
		if c == '"' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	b.WriteByte('"')
	return b.String(), nil
}

// sfBytes serializes b as an RFC 8941 Byte Sequence.
func sfBytes(b []byte) string {
	return ":" + base64.StdEncoding.EncodeToString(b) + ":"
}

// component is a covered component identifier (RFC 9421 section 2): a
// field or derived component name with its key and req parameters.
type component struct {
	name string
	key  string
	req  bool
}

func (c component) String() string {
	s := strconv.Quote(c.name) // names are lowercase ASCII tokens
	if c.key != "" {
		s += ";key=" + strconv.Quote(c.key)
	}
	if c.req {
		s += ";req"
	}
	return s
}

// param is one signature parameter: an int64 or a string value.
type param struct {
	name  string
	value any
}

// input is a signature's covered components and parameters, the inner list
// that is both the Signature-Input member and the @signature-params line.
type input struct {
	components []component
	params     []param
}

func (in input) String() (string, error) {
	var b strings.Builder
	b.WriteByte('(')
	for i, c := range in.components {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(c.String())
	}
	b.WriteByte(')')
	for _, p := range in.params {
		b.WriteByte(';')
		b.WriteString(p.name)
		b.WriteByte('=')
		switch v := p.value.(type) {
		case int64:
			b.WriteString(strconv.FormatInt(v, 10))
		case string:
			s, err := sfString(v)
			if err != nil {
				return "", err
			}
			b.WriteString(s)
		default:
			return "", errors.New("unsupported signature parameter type")
		}
	}
	return b.String(), nil
}

// signatureBase builds the RFC 9421 section 2.5 signature base. values are
// the canonical component values, one per covered component, in order. It
// returns the base and the serialized signature parameters.
func signatureBase(in input, values []string) (base, params string, err error) {
	if len(values) != len(in.components) {
		return "", "", errors.New("one value per covered component is required")
	}
	if params, err = in.String(); err != nil {
		return "", "", err
	}
	var b strings.Builder
	for i, c := range in.components {
		v := values[i]
		for j := 0; j < len(v); j++ {
			if v[j] < 0x20 || v[j] > 0x7e {
				return "", "", errASCII
			}
		}
		b.WriteString(c.String())
		b.WriteString(": ")
		b.WriteString(v)
		b.WriteByte('\n')
	}
	b.WriteString("\"@signature-params\": ")
	b.WriteString(params)
	return b.String(), params, nil
}
