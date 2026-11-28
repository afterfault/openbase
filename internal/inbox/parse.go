// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"bytes"
	"encoding/base64"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	maxPartDepth  = 8
	maxParts      = 64
	maxSubject    = 1000
	maxAddresses  = 50
	maxHeaderText = 1000
)

// parsed is the stored view of one message.
type parsed struct {
	From    string
	To      []string
	Subject string
	Text    string
	HTML    string
	Links   []string
}

var wordDecoder = &mime.WordDecoder{CharsetReader: charsetReader}

// parseMessage extracts headers, the first text and HTML bodies and links.
// It never fails: a message it cannot parse is kept as plain text.
func parseMessage(raw []byte) parsed {
	var p parsed
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		p.Text = clip(clean(raw), maxField)
		p.Links = extractLinks("", p.Text)
		return p
	}
	p.Subject = clip(printable(decodeHeader(msg.Header.Get("Subject"))), maxSubject)
	ap := mail.AddressParser{WordDecoder: wordDecoder}
	if a, err := ap.Parse(msg.Header.Get("From")); err == nil {
		p.From = printable(a.Address)
	} else {
		p.From = clip(printable(decodeHeader(msg.Header.Get("From"))), maxHeaderText)
	}
	if to := msg.Header.Get("To"); to != "" {
		if list, err := ap.ParseList(to); err == nil {
			for _, a := range list[:min(len(list), maxAddresses)] {
				p.To = append(p.To, printable(a.Address))
			}
		} else {
			p.To = []string{clip(printable(decodeHeader(to)), maxHeaderText)}
		}
	}
	w := walker{}
	w.walk(msg.Header, msg.Body, 0)
	p.Text, p.HTML = w.text, w.html
	if p.Text == "" && p.HTML != "" {
		p.Text = clip(htmlToText(p.HTML), maxField)
	}
	p.Links = extractLinks(p.HTML, p.Text)
	return p
}

func decodeHeader(s string) string {
	d, err := wordDecoder.DecodeHeader(s)
	if err != nil {
		return s
	}
	return d
}

type header interface{ Get(string) string }

type walker struct {
	text, html string
	parts      int
}

func (w *walker) walk(h header, body io.Reader, depth int) {
	if w.parts >= maxParts {
		return
	}
	w.parts++
	mt, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		mt, params = "text/plain", nil
	}
	body = transferDecode(h.Get("Content-Transfer-Encoding"), body)
	if strings.HasPrefix(mt, "multipart/") {
		if depth >= maxPartDepth || params["boundary"] == "" {
			return
		}
		mr := multipart.NewReader(body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				return
			}
			w.walk(part.Header, part, depth+1)
		}
	}
	if d, _, err := mime.ParseMediaType(h.Get("Content-Disposition")); err == nil && d == "attachment" {
		return
	}
	switch {
	case mt == "text/plain" && w.text == "":
		w.text = readText(body, params["charset"])
	case mt == "text/html" && w.html == "":
		w.html = readText(body, params["charset"])
	}
}

// readText reads at most maxField bytes of a body as UTF-8. A body that fails
// to decode part-way keeps what was read.
func readText(r io.Reader, charset string) string {
	b, _ := io.ReadAll(io.LimitReader(r, maxField))
	return clip(decodeCharset(b, charset), maxField)
}

func transferDecode(cte string, r io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, blankStripper{r})
	}
	return r
}

// blankStripper drops spaces and tabs, which base64.NewDecoder rejects.
type blankStripper struct{ r io.Reader }

func (b blankStripper) Read(p []byte) (int, error) {
	for {
		n, err := b.r.Read(p)
		k := 0
		for _, c := range p[:n] {
			if c != ' ' && c != '\t' {
				p[k] = c
				k++
			}
		}
		if k > 0 || err != nil {
			return k, err
		}
	}
}

func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	b, err := io.ReadAll(io.LimitReader(input, maxHeaderText*4))
	if err != nil {
		return nil, err
	}
	return strings.NewReader(decodeCharset(b, charset)), nil
}

// cp1252 maps Windows-1252 bytes 0x80-0x9F; zero entries are undefined.
var cp1252 = [32]rune{
	0x20AC, 0, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0, 0x017D, 0,
	0, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0, 0x017E, 0x0178,
}

// decodeCharset converts latin-1 and windows-1252 to UTF-8; every other
// charset is read as UTF-8 with invalid bytes replaced (best effort).
func decodeCharset(b []byte, charset string) string {
	switch strings.ToLower(strings.Trim(charset, "\" ")) {
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "l1", "iso_8859-1", "windows-1252", "cp1252":
		var sb strings.Builder
		sb.Grow(len(b))
		for _, c := range b {
			r := rune(c)
			if c >= 0x80 && c < 0xA0 && cp1252[c-0x80] != 0 {
				r = cp1252[c-0x80]
			}
			if r != 0 {
				sb.WriteRune(r)
			}
		}
		return sb.String()
	}
	return clean(b)
}

// clean returns valid UTF-8 without NUL bytes, which Postgres text rejects.
func clean(b []byte) string {
	return strings.ReplaceAll(strings.ToValidUTF8(string(b), "\uFFFD"), "\x00", "")
}

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var (
	scriptRE   = regexp.MustCompile(`(?is)<script\b.*?</script\s*>`)
	styleRE    = regexp.MustCompile(`(?is)<style\b.*?</style\s*>`)
	commentRE  = regexp.MustCompile(`(?s)<!--.*?-->`)
	breakRE    = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|tr|li|h[1-6]|table|blockquote)\s*>`)
	tagRE      = regexp.MustCompile(`(?s)<[^>]*>`)
	blankRunRE = regexp.MustCompile(`[ \t\r\f\v]+`)
)

// htmlToText is a readable plain-text rendering for HTML-only mail, so
// verification codes are visible without parsing HTML.
func htmlToText(h string) string {
	h = scriptRE.ReplaceAllString(h, "")
	h = styleRE.ReplaceAllString(h, "")
	h = commentRE.ReplaceAllString(h, "")
	h = breakRE.ReplaceAllString(h, "\n")
	h = html.UnescapeString(tagRE.ReplaceAllString(h, " "))
	var lines []string
	for _, l := range strings.Split(h, "\n") {
		if l = strings.TrimSpace(blankRunRE.ReplaceAllString(strings.ReplaceAll(l, "\u00a0", " "), " ")); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}
