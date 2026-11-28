// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package resmap holds resource maps: stored responses a session's browser
// is answered from instead of the network, for deterministic runs. A map is
// built from a HAR, from a directory with a manifest, from a JSON manifest or
// from a recorded session, and is kept as a normalized archive: a gzipped tar
// with manifest.json and one file per distinct body under bodies/.
package resmap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/afterfault/openbase/internal/navpolicy"
	"github.com/afterfault/openbase/internal/redact"
)

// Modes a session can use a map in.
const (
	// ModeRecord captures what the session loads, to save as a map later.
	ModeRecord = "record"
	// ModeStrict answers from the map and fails every unmapped request.
	ModeStrict = "strict"
	// ModePassthrough answers from the map and sends unmapped requests to
	// the network, still under the session's egress policy.
	ModePassthrough = "passthrough"
)

// Limits on a map. Bodies count once however many entries share them.
const (
	MaxEntries   = 20000
	MaxBodyBytes = 16 << 20
	maxHeaders   = 200
	maxURL       = 8192
	maxManifest  = 32 << 20
	// maxRatio bounds how far a gzipped directory upload may expand, so a
	// small upload cannot make the control plane hold the whole limit.
	maxRatio = 100
)

// Header is one response header, in order; names may repeat (Set-Cookie).
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Entry is one stored response.
type Entry struct {
	// Method is the request method; "*" matches any. Empty means GET.
	Method string `json:"method,omitempty"`
	// URL is an absolute http(s) URL without fragment. With Pattern set, each
	// * in it matches any run of characters, query and path included.
	URL     string `json:"url"`
	Pattern bool   `json:"pattern,omitempty"`
	// BodySHA256, when set, matches only requests whose body has this
	// SHA-256 (hex), so POSTs to one URL with different bodies differ.
	BodySHA256 string `json:"bodySha256,omitempty"`
	// BodyHMAC is BodySHA256 keyed with the project's body key (BodyHMAC):
	// recorded sessions and HAR imports store it instead of a plain digest,
	// so a stored map does not hold a guessable hash of each request body.
	BodyHMAC string   `json:"bodyHmac,omitempty"`
	Status   int      `json:"status"`
	Headers  []Header `json:"headers,omitempty"`
	// Body is the SHA-256 (hex) of the body file under bodies/, empty for no body.
	Body string `json:"body,omitempty"`
}

// Manifest is manifest.json of a normalized archive.
type Manifest struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// Map is a parsed map: entries and the bodies they name.
type Map struct {
	Entries []Entry
	Bodies  map[string][]byte
}

// Size is the total of all distinct bodies.
func (m *Map) Size() int64 {
	var n int64
	for _, b := range m.Bodies {
		n += int64(len(b))
	}
	return n
}

// Error is a problem with map input that the caller can show as is.
type Error struct{ msg string }

func (e Error) Error() string { return e.msg }

func bad(format string, args ...any) error { return Error{fmt.Sprintf(format, args...)} }

// builder collects entries and deduplicated bodies within the limits.
type builder struct {
	m     Map
	limit int64
	size  int64
	opts  Options
}

func newBuilder(limit int64) *builder {
	return &builder{m: Map{Bodies: map[string][]byte{}}, limit: limit}
}

// hopHeaders describe the stored body's transfer, not the response; the body
// is served as stored, so they are dropped.
var hopHeaders = map[string]bool{"content-encoding": true, "content-length": true, "transfer-encoding": true,
	"connection": true, "keep-alive": true, "proxy-connection": true, "upgrade": true, "trailer": true, "te": true}

func (b *builder) add(e Entry, body []byte) error {
	if len(b.m.Entries) >= MaxEntries {
		return bad("a resource map holds at most %d entries", MaxEntries)
	}
	method, u, err := normalize(e.Method, e.URL, e.Pattern)
	if err != nil {
		return err
	}
	e.Method, e.URL = method, u
	if e.Status == 0 {
		e.Status = 200
	}
	if e.Status < 100 || e.Status > 599 {
		return bad("entry %s %s: status must be 100 to 599", e.Method, e.URL)
	}
	if e.BodySHA256 != "" {
		e.BodySHA256 = strings.ToLower(e.BodySHA256)
		if d, err := hex.DecodeString(e.BodySHA256); err != nil || len(d) != sha256.Size {
			return bad("entry %s %s: bodySha256 must be a hex SHA-256", e.Method, e.URL)
		}
	}
	if e.BodyHMAC != "" {
		e.BodyHMAC = strings.ToLower(e.BodyHMAC)
		if d, err := hex.DecodeString(e.BodyHMAC); err != nil || len(d) != sha256.Size || e.BodySHA256 != "" {
			return bad("entry %s %s: bodyHmac must be a hex HMAC-SHA256, without bodySha256", e.Method, e.URL)
		}
	}
	headers := make([]Header, 0, len(e.Headers))
	for _, h := range e.Headers {
		name := strings.TrimSpace(h.Name)
		if name == "" || strings.HasPrefix(name, ":") || hopHeaders[strings.ToLower(name)] {
			continue
		}
		if !validHeader(name, h.Value) {
			return bad("entry %s %s: invalid header %q", e.Method, e.URL, name)
		}
		headers = append(headers, Header{name, h.Value})
	}
	if len(headers) > maxHeaders {
		return bad("entry %s %s: at most %d headers", e.Method, e.URL, maxHeaders)
	}
	e.Headers = headers
	if e.Status >= 300 && e.Status < 400 && e.Status != 304 && Get(headers, "location") == "" {
		return bad("entry %s %s: a %d redirect needs a Location header", e.Method, e.URL, e.Status)
	}
	e.Body = ""
	if len(body) > 0 {
		if len(body) > MaxBodyBytes {
			return bad("entry %s %s: body is over %d bytes", e.Method, e.URL, MaxBodyBytes)
		}
		sum := sha256.Sum256(body)
		e.Body = hex.EncodeToString(sum[:])
		if _, ok := b.m.Bodies[e.Body]; !ok {
			if b.size+int64(len(body)) > b.limit {
				return bad("the resource map's bodies are over %d bytes", b.limit)
			}
			b.size += int64(len(body))
			b.m.Bodies[e.Body] = body
		}
	}
	b.m.Entries = append(b.m.Entries, e)
	return nil
}

func validHeader(name, value string) bool {
	for _, c := range name {
		if c <= ' ' || c >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", c) {
			return false
		}
	}
	return !strings.ContainsAny(value, "\r\n\x00")
}

// Get returns the first value of a header, case-insensitively.
func Get(headers []Header, name string) string {
	for _, h := range headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

// normalize checks an entry's method and URL and returns their stored form.
func normalize(method, raw string, pattern bool) (string, string, error) {
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = http.MethodGet
	}
	if method != "*" && strings.ContainsFunc(method, func(r rune) bool { return r < 'A' || r > 'Z' }) {
		return "", "", bad("invalid method %q", method)
	}
	if len(raw) > maxURL {
		return "", "", bad("URL over %d bytes", maxURL)
	}
	if pattern {
		scheme, rest, ok := strings.Cut(raw, "://")
		scheme = strings.ToLower(scheme)
		if !ok || (scheme != "http" && scheme != "https" && scheme != "*") || strings.ContainsAny(raw, " \r\n#") {
			return "", "", bad("pattern %q must start with http://, https:// or *:// and hold no fragment", raw)
		}
		// Hosts are matched in their canonical form, as Key writes them.
		authority, tail := rest, ""
		if i := strings.IndexAny(rest, "/?"); i >= 0 {
			authority, tail = rest[:i], rest[i:]
		}
		authority = strings.ToLower(authority)
		if (scheme == "http" && strings.HasSuffix(authority, ":80")) || (scheme == "https" && strings.HasSuffix(authority, ":443")) {
			authority = authority[:strings.LastIndexByte(authority, ':')]
		}
		if tail == "" && !strings.HasSuffix(authority, "*") {
			tail = "/"
		}
		return method, scheme + "://" + authority + tail, nil
	}
	key, err := Key(raw)
	if err != nil {
		return "", "", err
	}
	return method, key, nil
}

// Key is the form requests are matched in: an absolute http(s) URL without
// its fragment, canonicalised as Chromium reports request URLs: lowercase
// scheme and host (punycode for IDNs, one form for IP literals), no default
// port, and "/" for an empty path.
func Key(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return "", bad("%q is not an absolute http(s) URL without credentials", truncate(raw, 200))
	}
	host, port := u.Host, ""
	if h, p, err := net.SplitHostPort(u.Host); err == nil {
		host, port = h, p
		if strings.Contains(h, ":") {
			host = "[" + h + "]"
		}
	} else if strings.HasSuffix(u.Host, ":") {
		host = strings.TrimSuffix(u.Host, ":")
	}
	canon, err := navpolicy.Host(host)
	if err != nil {
		return "", bad("%q has an invalid host", truncate(raw, 200))
	}
	if strings.Contains(canon, ":") {
		canon = "[" + canon + "]"
	}
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	u.Host = canon
	if port != "" {
		u.Host += ":" + port
	}
	if u.Path == "" {
		u.Path, u.RawPath = "/", ""
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String(), nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// ---- archive ----

// Archive returns the normalized archive of m.
func (m *Map) Archive() ([]byte, error) {
	var buf bytes.Buffer
	if err := m.WriteArchive(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// WriteArchive writes the normalized archive of m to w.
func (m *Map) WriteArchive(w io.Writer) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	manifest, err := json.Marshal(Manifest{Version: 1, Entries: m.Entries})
	if err != nil {
		return err
	}
	put := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := put("manifest.json", manifest); err != nil {
		return err
	}
	keys := make([]string, 0, len(m.Bodies))
	for k := range m.Bodies {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if err := put("bodies/"+k, m.Bodies[k]); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// ReadArchive parses a normalized archive, checking every entry again.
func ReadArchive(r io.Reader, limit int64) (*Map, error) {
	files, err := readTar(r, limit, false)
	if err != nil {
		return nil, err
	}
	raw, ok := files["manifest.json"]
	if !ok {
		return nil, bad("archive has no manifest.json")
	}
	var man Manifest
	if err := json.Unmarshal(raw, &man); err != nil || man.Version != 1 {
		return nil, bad("archive manifest.json is not a version 1 manifest")
	}
	b := newBuilder(limit)
	for _, e := range man.Entries {
		var body []byte
		if e.Body != "" {
			if body, ok = files["bodies/"+e.Body]; !ok {
				return nil, bad("archive is missing body %s", e.Body)
			}
			if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != e.Body {
				return nil, bad("archive body %s does not match its digest", e.Body)
			}
		}
		if err := b.add(e, body); err != nil {
			return nil, err
		}
	}
	return &b.m, nil
}

// readTar reads a (possibly gzipped) tar into memory. Only regular files and
// directories are allowed, with relative names that stay inside the archive.
// upload marks a directory a client sent: its gzip expansion is capped by
// maxRatio and global PAX headers are skipped. Stored archives are written by
// WriteArchive, where a recorded body of repeated bytes may legitimately
// compress far better than that; limit still bounds them.
func readTar(r io.Reader, limit int64, upload bool) (map[string][]byte, error) {
	in := &countingReader{r: r}
	br := &peekReader{r: in}
	head, _ := br.peek(2)
	var src io.Reader = br
	if len(head) == 2 && head[0] == 0x1f && head[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, bad("invalid gzip data")
		}
		defer func() { _ = gz.Close() }()
		src = gz
		if upload {
			src = &ratioReader{r: gz, in: in}
		}
	}
	tr := tar.NewReader(src)
	files := map[string][]byte{}
	var total int64
	var re Error
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.As(err, &re) {
			return nil, re
		}
		if err != nil {
			return nil, bad("invalid tar archive")
		}
		name, err := SafePath(h.Name)
		if err != nil {
			return nil, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			if upload && (h.Typeflag == tar.TypeXGlobalHeader) {
				continue
			}
			return nil, bad("archive entry %q is not a regular file or directory", truncate(h.Name, 200))
		}
		if len(files) >= MaxEntries+1 {
			return nil, bad("archive holds too many files")
		}
		if h.Size > MaxBodyBytes && name != "manifest.json" || h.Size > maxManifest {
			return nil, bad("archive file %q is too large", truncate(name, 200))
		}
		total += h.Size
		if total > limit+maxManifest {
			return nil, bad("archive is over %d bytes", limit)
		}
		data, err := io.ReadAll(io.LimitReader(tr, h.Size+1))
		if errors.As(err, &re) {
			return nil, re
		}
		if err != nil || int64(len(data)) != h.Size {
			return nil, bad("invalid tar archive")
		}
		if _, dup := files[name]; dup {
			return nil, bad("archive names %q twice", truncate(name, 200))
		}
		files[name] = data
	}
	return files, nil
}

// SafePath cleans an archive member name and refuses absolute names, names
// that leave the archive (..), backslashes and control characters.
func SafePath(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\\\x00") || strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", bad("unsafe archive path %q", truncate(name, 200))
	}
	if strings.HasPrefix(name, "/") || (len(name) > 1 && name[1] == ':') {
		return "", bad("unsafe archive path %q", truncate(name, 200))
	}
	for part := range strings.SplitSeq(strings.TrimSuffix(name, "/"), "/") {
		if part == ".." {
			return "", bad("unsafe archive path %q", truncate(name, 200))
		}
	}
	clean := path.Clean(name)
	if clean == "." || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", bad("unsafe archive path %q", truncate(name, 200))
	}
	return clean, nil
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}

// ratioReader fails once the decompressed bytes exceed maxRatio times the
// compressed bytes read so far (plus 1 MiB for small archives).
type ratioReader struct {
	r   io.Reader
	in  *countingReader
	out int64
}

func (x *ratioReader) Read(b []byte) (int, error) {
	n, err := x.r.Read(b)
	x.out += int64(n)
	if x.out > x.in.n*maxRatio+(1<<20) {
		return n, bad("the archive expands more than %d times; send it uncompressed or compress it less", maxRatio)
	}
	return n, err
}

type peekReader struct {
	r   io.Reader
	buf []byte
}

func (p *peekReader) peek(n int) ([]byte, error) {
	for len(p.buf) < n {
		tmp := make([]byte, n-len(p.buf))
		k, err := p.r.Read(tmp)
		p.buf = append(p.buf, tmp[:k]...)
		if err != nil {
			return p.buf, err
		}
	}
	return p.buf[:n], nil
}

func (p *peekReader) Read(b []byte) (int, error) {
	if len(p.buf) > 0 {
		n := copy(b, p.buf)
		p.buf = p.buf[n:]
		return n, nil
	}
	return p.r.Read(b)
}

// ---- sources ----

// Options control how a source becomes a map.
type Options struct {
	// Limit caps the stored bodies, in bytes.
	Limit int64
	// BodyKey keys request body digests: HAR imports store BodyHMAC instead
	// of BodySHA256 when it is set.
	BodyKey []byte
	// KeepCredentials keeps Set-Cookie, Authorization, Cookie and other
	// credential headers in recorded sources (HAR imports and recorded
	// sessions), which are otherwise dropped.
	KeepCredentials bool
}

// ProjectKey is a project's body key: derived from the control plane's
// secret, so a stored map's BodyHMAC values cannot be checked against
// guessed bodies without it, and differ between projects. Rotating the
// secret changes the key: maps stored before then match bodies no more.
func ProjectKey(secret, projectID string) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(secret), nil, "openbase resource map body v1 "+projectID, 32)
}

// BodyDigest is the keyed digest of a request body stored as BodyHMAC.
func BodyDigest(key, body []byte) string {
	h := hmac.New(sha256.New, key)
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// CredentialHeader reports whether a header carries a credential that a
// recorded map drops by default: cookies, authorization and the API key and
// token headers the redaction rules name. Authentication challenges stay.
func CredentialHeader(name string) bool {
	switch strings.ToLower(name) {
	case "www-authenticate", "proxy-authenticate":
		return false
	}
	return redact.Header(name)
}

// dropCredentials removes credential headers from every entry.
func (m *Map) dropCredentials() {
	for i := range m.Entries {
		m.Entries[i].Headers = slices.DeleteFunc(m.Entries[i].Headers, func(h Header) bool { return CredentialHeader(h.Name) })
	}
}

// harEntry is the part of a HAR entry a map uses.
type harEntry struct {
	Request struct {
		Method   string
		URL      string
		PostData *struct{ Text string }
	}
	Response struct {
		Status  int
		Headers []Header
		Content struct {
			MimeType string
			Text     string
			Encoding string
		}
		RedirectURL string
	}
}

// harAdd adds one HAR entry, reporting false when it is skipped: no
// response, a data: URL, or a 304 or 206 whose body is not the resource.
func (b *builder) harAdd(e harEntry) (bool, error) {
	if s := e.Response.Status; s == 0 || s == http.StatusNotModified || s == http.StatusPartialContent || strings.HasPrefix(e.Request.URL, "data:") {
		return false, nil
	}
	body := []byte(e.Response.Content.Text)
	if strings.EqualFold(e.Response.Content.Encoding, "base64") {
		d, err := base64.StdEncoding.DecodeString(e.Response.Content.Text)
		if err != nil {
			return false, bad("entry %s: content.text is not valid base64", truncate(e.Request.URL, 200))
		}
		body = d
	}
	headers := e.Response.Headers
	if Get(headers, "content-type") == "" && e.Response.Content.MimeType != "" {
		headers = append(headers, Header{"Content-Type", e.Response.Content.MimeType})
	}
	if e.Response.RedirectURL != "" && Get(headers, "location") == "" {
		headers = append(headers, Header{"Location", e.Response.RedirectURL})
	}
	entry := Entry{Method: e.Request.Method, URL: e.Request.URL, Status: e.Response.Status, Headers: headers}
	if e.Request.PostData != nil && e.Request.PostData.Text != "" && !strings.EqualFold(e.Request.Method, "GET") {
		if b.opts.BodyKey != nil {
			entry.BodyHMAC = BodyDigest(b.opts.BodyKey, []byte(e.Request.PostData.Text))
		} else {
			sum := sha256.Sum256([]byte(e.Request.PostData.Text))
			entry.BodySHA256 = hex.EncodeToString(sum[:])
		}
	}
	return true, b.add(entry, body)
}

// Upload is a JSON resource map upload: a HAR ({"log": ...} or
// {"har": {...}}), a manifest ({"entries": [...]}) or a recorded session
// ({"sessionId": ...}), plus an optional name and keepCredentials flag.
type Upload struct {
	Name            string
	SessionID       string
	KeepCredentials bool
	// Source is har or manifest when Map is set.
	Source  string
	Map     *Map
	Skipped int
}

// errUpload is the message for a body that is not an upload object.
const errUpload = "expected a JSON object: a HAR, {\"har\": ...}, {\"entries\": [...]} or {\"sessionId\": ...}"

// ParseUpload reads a JSON upload as it streams in, so the request is never
// held whole: only the map being built is kept.
func ParseUpload(r io.Reader, o Options) (*Upload, error) {
	dec := json.NewDecoder(r)
	b := &builder{m: Map{Bodies: map[string][]byte{}}, limit: o.Limit, opts: o}
	u := &Upload{}
	if err := delim(dec, '{'); err != nil {
		return nil, bad(errUpload)
	}
	set := 0
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, jsonError(err)
		}
		key, _ := t.(string)
		switch key {
		case "name":
			err = dec.Decode(&u.Name)
		case "sessionId":
			err = dec.Decode(&u.SessionID)
			set++
		case "keepCredentials":
			err = dec.Decode(&u.KeepCredentials)
		case "har":
			set++
			u.Source = "har"
			err = objectKeys(dec, func(k string) (bool, error) {
				if k != "log" {
					return false, nil
				}
				return true, b.harLog(dec, &u.Skipped)
			})
		case "log":
			set++
			u.Source = "har"
			err = b.harLog(dec, &u.Skipped)
		case "entries":
			set++
			u.Source = "manifest"
			err = b.manifestEntries(dec)
		default:
			err = skip(dec)
		}
		if err != nil {
			return nil, jsonError(err)
		}
	}
	if set != 1 {
		return nil, bad("give exactly one of sessionId, har, log (a HAR) or entries (a manifest)")
	}
	if u.Source != "" {
		if len(b.m.Entries) == 0 {
			return nil, bad("the resource map has no entries")
		}
		if u.Source == "har" && !u.KeepCredentials && !o.KeepCredentials {
			b.m.dropCredentials()
		}
		u.Map = &b.m
	}
	return u, nil
}

// jsonError keeps map errors and reports anything else as malformed input.
func jsonError(err error) error {
	var re Error
	if errors.As(err, &re) {
		return re
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return err
	}
	return bad("the upload is not valid JSON: %v", err)
}

func delim(dec *json.Decoder, want json.Delim) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != want {
		return bad("expected %q in the JSON", string(want))
	}
	return nil
}

// objectKeys walks the object at the decoder, letting fn consume the values
// it wants (true) and skipping the rest.
func objectKeys(dec *json.Decoder, fn func(string) (bool, error)) error {
	if err := delim(dec, '{'); err != nil {
		return err
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := t.(string)
		used, err := fn(key)
		if err != nil {
			return err
		}
		if !used {
			if err := skip(dec); err != nil {
				return err
			}
		}
	}
	return delim(dec, '}')
}

// skip consumes one JSON value.
func skip(dec *json.Decoder) error {
	depth := 0
	for {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := t.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
	}
}

// harLog reads a HAR log object, one entry at a time.
func (b *builder) harLog(dec *json.Decoder, skipped *int) error {
	return objectKeys(dec, func(k string) (bool, error) {
		if k != "entries" {
			return false, nil
		}
		if err := delim(dec, '['); err != nil {
			return true, err
		}
		for dec.More() {
			var e harEntry
			if err := dec.Decode(&e); err != nil {
				return true, err
			}
			ok, err := b.harAdd(e)
			if err != nil {
				return true, err
			}
			if !ok {
				*skipped++
			}
		}
		return true, delim(dec, ']')
	})
}

// manifestEntries reads a manifest's entry list, one entry at a time.
func (b *builder) manifestEntries(dec *json.Decoder) error {
	if err := delim(dec, '['); err != nil {
		return bad("entries must be a list of manifest entries")
	}
	for i := 0; dec.More(); i++ {
		var s SourceEntry
		if err := dec.Decode(&s); err != nil {
			return bad("entries must be a list of manifest entries")
		}
		if err := b.source(i, s, nil); err != nil {
			return err
		}
	}
	return delim(dec, ']')
}

// FromHAR builds a map from a HAR 1.2 log. Entries without a response
// (status 0), 304s and 206s are skipped; bodies come from content.text
// (base64 when content.encoding says so).
func FromHAR(r io.Reader, o Options) (*Map, int, error) {
	u, err := ParseUpload(r, o)
	if err != nil {
		return nil, 0, err
	}
	if u.Source != "har" {
		return nil, 0, bad("the HAR is not valid JSON with a log object")
	}
	return u.Map, u.Skipped, nil
}

// SourceEntry is one entry of a directory or JSON manifest: the stored entry
// plus where its body comes from.
type SourceEntry struct {
	Method     string            `json:"method"`
	URL        string            `json:"url"`
	Pattern    bool              `json:"pattern"`
	BodySHA256 string            `json:"bodySha256"`
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers"`
	// ContentType is a shortcut for the Content-Type header.
	ContentType string `json:"contentType"`
	// One of: a file in the directory, literal text, or base64 bytes.
	BodyFile   string  `json:"bodyFile"`
	BodyText   *string `json:"bodyText"`
	BodyBase64 string  `json:"bodyBase64"`
}

// SourceManifest is the manifest.json of a directory map, or a JSON body.
type SourceManifest struct {
	Entries []SourceEntry `json:"entries"`
}

// FromManifest builds a map from a manifest whose bodyFile names resolve in
// files (nil when there is no directory). Manifests are taken as written:
// their headers are kept, credentials included.
func FromManifest(man SourceManifest, files map[string][]byte, limit int64) (*Map, error) {
	if len(man.Entries) == 0 {
		return nil, bad("the manifest has no entries")
	}
	b := newBuilder(limit)
	for i, s := range man.Entries {
		if err := b.source(i, s, files); err != nil {
			return nil, err
		}
	}
	return &b.m, nil
}

// source adds one manifest entry.
func (b *builder) source(i int, s SourceEntry, files map[string][]byte) error {
	var body []byte
	sources := 0
	if s.BodyFile != "" {
		sources++
		if files == nil {
			return bad("entry %d: bodyFile needs a directory archive; use bodyText or bodyBase64 in a JSON manifest", i)
		}
		name, err := SafePath(s.BodyFile)
		if err != nil {
			return err
		}
		var ok bool
		if body, ok = files[name]; !ok {
			return bad("entry %d: bodyFile %q is not in the archive", i, truncate(name, 200))
		}
	}
	if s.BodyText != nil {
		sources++
		body = []byte(*s.BodyText)
	}
	if s.BodyBase64 != "" {
		sources++
		d, err := base64.StdEncoding.DecodeString(s.BodyBase64)
		if err != nil {
			return bad("entry %d: bodyBase64 is not valid base64", i)
		}
		body = d
	}
	if sources > 1 {
		return bad("entry %d: give at most one of bodyFile, bodyText and bodyBase64", i)
	}
	names := make([]string, 0, len(s.Headers))
	for k := range s.Headers {
		names = append(names, k)
	}
	slices.Sort(names)
	headers := make([]Header, 0, len(names)+1)
	for _, k := range names {
		headers = append(headers, Header{k, s.Headers[k]})
	}
	if s.ContentType != "" && Get(headers, "content-type") == "" {
		headers = append(headers, Header{"Content-Type", s.ContentType})
	}
	if Get(headers, "content-type") == "" && s.BodyFile != "" {
		if t := mime.TypeByExtension(path.Ext(s.BodyFile)); t != "" {
			headers = append(headers, Header{"Content-Type", t})
		}
	}
	e := Entry{Method: s.Method, URL: s.URL, Pattern: s.Pattern, BodySHA256: s.BodySHA256, Status: s.Status, Headers: headers}
	if err := b.add(e, body); err != nil {
		var re Error
		if errors.As(err, &re) {
			return bad("entry %d: %s", i, re.msg)
		}
		return err
	}
	return nil
}

// FromDirectory builds a map from a tar or tar.gz of a directory holding
// manifest.json and the files it names.
func FromDirectory(r io.Reader, limit int64) (*Map, error) {
	files, err := readTar(r, limit, true)
	if err != nil {
		return nil, err
	}
	raw, ok := files["manifest.json"]
	if !ok {
		return nil, bad("the directory archive has no manifest.json at its top level")
	}
	var man SourceManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return nil, bad("manifest.json is not a valid manifest")
	}
	return FromManifest(man, files, limit)
}

// Captured is one response a recording session saw (the agent's record mode).
type Captured struct {
	Method     string `json:"method"`
	URL        string `json:"url"`
	BodySHA256 string `json:"bodySha256,omitempty"`
	// BodyHMAC is the request body's keyed digest (BodyDigest).
	BodyHMAC string   `json:"bodyHmac,omitempty"`
	Status   int      `json:"status"`
	Headers  []Header `json:"headers,omitempty"`
	Body     string   `json:"body,omitempty"` // base64
	// Truncated means the body was not kept (over a cap, refused by the
	// budget, or a stream).
	Truncated bool `json:"truncated,omitempty"`
}

// FromCaptured builds a map from a recording session's captured responses,
// in the order they were seen. Responses whose body was not kept, 304s and
// 206s are left out; credential headers are dropped unless o keeps them.
func FromCaptured(next func(func(Captured) error) error, o Options) (*Map, int, error) {
	b := newBuilder(o.Limit)
	skipped := 0
	err := next(func(c Captured) error {
		if c.Truncated || c.Status == 0 || c.Status == http.StatusNotModified || c.Status == http.StatusPartialContent {
			skipped++
			return nil
		}
		body, err := base64.StdEncoding.DecodeString(c.Body)
		if err != nil {
			skipped++
			return nil
		}
		return b.add(Entry{Method: c.Method, URL: c.URL, BodySHA256: c.BodySHA256, BodyHMAC: c.BodyHMAC, Status: c.Status, Headers: c.Headers}, body)
	})
	if err != nil {
		return nil, 0, err
	}
	if len(b.m.Entries) == 0 {
		return nil, skipped, bad("the session captured no responses (was it created with browserSettings.resourceMap.mode \"record\"?)")
	}
	if !o.KeepCredentials {
		b.m.dropCredentials()
	}
	return &b.m, skipped, nil
}
