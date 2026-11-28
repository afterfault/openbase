// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package inbox

import (
	"slices"
	"strings"
	"testing"
)

func TestParseMultipartAlternativeQP(t *testing.T) {
	p := parseMessage([]byte(verifyMail))
	if p.Subject != "Verify your email \u2714" || p.From != "no-reply@app.test" {
		t.Fatalf("headers %+v", p)
	}
	if p.Text != "Open https://app.test/verify?token=abc123&user=42 to verify." {
		t.Fatalf("text %q", p.Text)
	}
	// The soft line break joins the href.
	if !strings.Contains(p.HTML, `href="https://app.test/verify?token=abc123&amp;user=42"`) {
		t.Fatalf("html %q", p.HTML)
	}
}

func TestParseBase64AndLatin1(t *testing.T) {
	msg := "Subject: =?ISO-8859-1?Q?Caf=E9?= =?UTF-8?B?w7xiZXI=?=\r\n" +
		"Content-Type: multipart/mixed; boundary=outer\r\n\r\n" +
		"--outer\r\n" +
		"Content-Type: multipart/alternative; boundary=inner\r\n\r\n" +
		"--inner\r\n" +
		"Content-Type: text/plain; charset=\"UTF-8\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		"R3LDvMOfZSBodHRwczovL3gudGVzdC9h\r\n" +
		"--inner\r\n" +
		"Content-Type: text/html; charset=iso-8859-1\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"<b>caf=E9 =\r\nlatte</b>\r\n" +
		"--inner--\r\n" +
		"--outer\r\n" +
		"Content-Type: text/plain\r\n" +
		"Content-Disposition: attachment; filename=a.txt\r\n\r\n" +
		"attachment https://attachment.test/\r\n" +
		"--outer--\r\n"
	p := parseMessage([]byte(msg))
	if p.Subject != "Caf\u00e9\u00fcber" {
		t.Fatalf("subject %q", p.Subject)
	}
	if p.Text != "Gr\u00fc\u00dfe https://x.test/a" {
		t.Fatalf("text %q", p.Text)
	}
	if p.HTML != "<b>caf\u00e9 latte</b>" {
		t.Fatalf("html %q", p.HTML)
	}
	if !slices.Equal(p.Links, []string{"https://x.test/a"}) {
		t.Fatalf("links %q (attachment must be skipped)", p.Links)
	}
}

func TestParseSinglePartAndHTMLOnly(t *testing.T) {
	p := parseMessage([]byte("From: a@b.test\r\nSubject: plain\r\n\r\nYour code is 123456\r\n"))
	if p.Text != "Your code is 123456\r\n" || p.HTML != "" {
		t.Fatalf("plain %+v", p)
	}
	p = parseMessage([]byte("Subject: h\r\nContent-Type: text/html\r\n\r\n" +
		"<style>p{color:red}</style><p>Your code:&nbsp;<b>987654</b></p><p>Thanks &amp; bye</p>"))
	if p.Text != "Your code: 987654\nThanks & bye" {
		t.Fatalf("html-only text %q", p.Text)
	}
}

func TestParseMalformedKeepsText(t *testing.T) {
	p := parseMessage([]byte("not a header line\r\nhttps://x.test/z\r\n"))
	if !strings.Contains(p.Text, "not a header") || !slices.Equal(p.Links, []string{"https://x.test/z"}) {
		t.Fatalf("parsed %+v", p)
	}
}

func TestParseBoundsAndCleansBodies(t *testing.T) {
	big := strings.Repeat("\u00e9", maxField) // 2 bytes per rune
	p := parseMessage([]byte("Subject: big\r\n\r\n" + big + "\x00\xff"))
	if len(p.Text) > maxField || !strings.HasPrefix(big, p.Text) {
		t.Fatalf("text not clipped on a rune boundary: %d bytes", len(p.Text))
	}
	p = parseMessage([]byte("Subject: a\x00b\r\n\r\nx\x00y\xffz"))
	if p.Subject != "ab" || p.Text != "xy\ufffdz" {
		t.Fatalf("subject %q text %q", p.Subject, p.Text)
	}
}
