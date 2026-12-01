// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"archive/zip"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/keys"
	"github.com/afterfault/openbase/internal/session"
	"github.com/afterfault/openbase/internal/store"
)

// stateRoutes are the Phase 1 state endpoints (contexts, uploads, downloads
// and certificates).
func (a *API) stateRoutes() map[string]endpoint {
	return map[string]endpoint{
		"POST /v1/contexts": a.createContext, "GET /v1/contexts/{id}": a.getContext,
		"PUT /v1/contexts/{id}": a.updateContext, "DELETE /v1/contexts/{id}": a.deleteContext,
		"POST /v1/sessions/{id}/uploads": a.uploadFile,
		"GET /v1/downloads":              a.listDownloads, "GET /v1/downloads/{id}": a.getDownload, "DELETE /v1/downloads/{id}": a.deleteDownload,
		"GET /v1/sessions/{id}/downloads": a.sessionDownloads,
		"POST /v1/certificates":           a.createCertificate, "GET /v1/certificates": a.listCertificates,
		"GET /v1/certificates/{id}": a.getCertificate, "DELETE /v1/certificates/{id}": a.deleteCertificate,
	}
}

// Browserbase's context create response carries a public key for client-side
// profile encryption and a presigned upload URL. Both are deprecated there and
// unused here; the key is real so SDKs that parse it keep working.
var contextKey struct {
	once sync.Once
	pem  string
}

func contextPublicKey() string {
	contextKey.once.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return
		}
		der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if err != nil {
			return
		}
		contextKey.pem = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	})
	return contextKey.pem
}

func (a *API) contextUpload(id string, upload bool) map[string]any {
	v := map[string]any{"id": id, "publicKey": contextPublicKey(), "cipherAlgorithm": "AES-256-CBC", "initializationVectorSize": 16}
	if upload {
		// Only the deprecated update returns the SDK's presigned upload URL.
		v["uploadUrl"] = a.cfg.PublicURL + "/v1/x/contexts/" + id + "/upload"
	}
	return v
}

func (a *API) createContext(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct {
		ProjectID *string
		Name      *string
		// Personal, Locale and Timezone are OpenBase extensions: the
		// context holds a person's own logins, so sessions using it run in
		// stealth by default and report the person's locale and zone.
		Personal         bool
		Locale, Timezone string
	}
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	if v.ProjectID != nil && *v.ProjectID != p.ID {
		return contract.ErrUnauthorized
	}
	if v.Name != nil && (*v.Name == "" || len(*v.Name) > 128) {
		return bad("name must be 1 to 128 characters")
	}
	if v.Locale != "" && !localeTag.MatchString(v.Locale) {
		return bad("locale must be a BCP 47 tag such as de-DE")
	}
	if v.Timezone != "" && !validZone(v.Timezone) {
		return bad("timezone must be an IANA zone such as Europe/Berlin")
	}
	c, err := a.db.CreateContext(r.Context(), p.ID, v.Name, store.ContextOptions{Personal: v.Personal, Locale: v.Locale, Timezone: v.Timezone})
	if err != nil {
		return err
	}
	write(w, 201, a.contextUpload(c.ID, false))
	return nil
}
func (a *API) getContext(w http.ResponseWriter, r *http.Request, p store.Project) error {
	c, err := a.db.Context(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, c)
	return nil
}
func (a *API) updateContext(w http.ResponseWriter, r *http.Request, p store.Project) error {
	c, err := a.db.TouchContext(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, a.contextUpload(c.ID, true))
	return nil
}
func (a *API) deleteContext(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id, err := a.db.DeleteContext(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	for _, b := range id {
		_ = a.blobs.Remove(r.Context(), b)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// contextUploadGone answers the deprecated presigned upload URL.
func (a *API) contextUploadGone(w http.ResponseWriter, _ *http.Request) {
	fail(w, problem{http.StatusGone, "client-side context upload is deprecated; sessions save contexts with browserSettings.context.persist"})
}

// uploadName keeps a client file name usable as a single path element.
func uploadName(name string) (string, bool) {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" || len(name) > 255 || strings.ContainsAny(name, "\x00/") {
		return "", false
	}
	return name, true
}

func (a *API) uploadFile(w http.ResponseWriter, r *http.Request, p store.Project) error {
	record, err := a.db.Get(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if record.Status != store.Running {
		return contract.ErrNotRunning
	}
	r.Body = http.MaxBytesReader(w, r.Body, a.cfg.UploadMaxBytes+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		return bad("expected a multipart/form-data body with a file field")
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return bad("expected a file field")
		}
		if err != nil {
			return bad("invalid multipart body")
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		name, ok := uploadName(part.FileName())
		if !ok {
			return bad("the uploaded file needs a plain file name")
		}
		err = a.service.Upload(r.Context(), record, name, &session.Capped{R: part, N: a.cfg.UploadMaxBytes})
		switch {
		case errors.Is(err, session.ErrTooLarge):
			return problem{http.StatusRequestEntityTooLarge, "the file exceeds OPENBASE_UPLOAD_MAX_BYTES"}
		case errors.Is(err, session.ErrUploadRejected):
			return bad("the session rejected the file name")
		case err != nil:
			return err
		}
		write(w, 200, map[string]string{"message": "File uploaded successfully"})
		return nil
	}
}

func optionalFloat(q map[string][]string, name string) (*float64, error) {
	s := ""
	if v := q[name]; len(v) > 0 {
		s = v[0]
	}
	if s == "" {
		return nil, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return nil, bad("invalid " + name)
	}
	return &f, nil
}
func optionalTime(q map[string][]string, name string) (*time.Time, error) {
	s := ""
	if v := q[name]; len(v) > 0 {
		s = v[0]
	}
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil, bad("invalid " + name)
	}
	return &t, nil
}

func (a *API) listDownloads(w http.ResponseWriter, r *http.Request, p store.Project) error {
	q := r.URL.Query()
	f := store.DownloadFilter{SessionID: q.Get("sessionId"), Filename: q.Get("filename"), MimeType: q.Get("mimeType"), Limit: 20}
	if f.SessionID == "" {
		return bad("sessionId is required")
	}
	if len(f.Filename) > 255 || len(f.MimeType) > 255 {
		return bad("filename and mimeType accept at most 255 characters")
	}
	var err error
	if f.MinSize, err = optionalFloat(q, "minSize"); err != nil {
		return err
	}
	if f.MaxSize, err = optionalFloat(q, "maxSize"); err != nil {
		return err
	}
	if f.CreatedAfter, err = optionalTime(q, "createdAfter"); err != nil {
		return err
	}
	if f.CreatedBefore, err = optionalTime(q, "createdBefore"); err != nil {
		return err
	}
	if s := q.Get("limit"); s != "" {
		if f.Limit, err = strconv.Atoi(s); err != nil || f.Limit < 1 || f.Limit > 100 {
			return bad("limit must be between 1 and 100")
		}
	}
	if s := q.Get("offset"); s != "" {
		if f.Offset, err = strconv.Atoi(s); err != nil || f.Offset < 0 {
			return bad("offset must not be negative")
		}
	}
	if _, err := a.db.Get(r.Context(), p.ID, f.SessionID); err != nil {
		return err
	}
	list, total, err := a.db.Downloads(r.Context(), p.ID, f)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"downloads": list, "total": total, "limit": f.Limit, "offset": f.Offset})
	return nil
}

// wantsBytes reads the Accept negotiation of GET /v1/downloads/{id}: JSON
// metadata unless the client asks for the file's bytes and not for JSON.
func wantsBytes(accept string) bool {
	return strings.Contains(accept, "application/octet-stream") && !strings.Contains(accept, "application/json")
}

func (a *API) getDownload(w http.ResponseWriter, r *http.Request, p store.Project) error {
	d, err := a.db.Download(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	if !wantsBytes(r.Header.Get("Accept")) {
		write(w, 200, d)
		return nil
	}
	f, err := a.blobs.Open(keys.ForProject(r.Context(), p.ID), d.BlobID)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(d.Size, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.Filename}))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, f)
	return nil
}
func (a *API) deleteDownload(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id, err := a.db.DeleteDownload(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	_ = a.blobs.Remove(r.Context(), id)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// sessionDownloads serves the SDK's legacy ZIP of every file a session saved.
func (a *API) sessionDownloads(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if _, err := a.db.Get(r.Context(), p.ID, id); err != nil {
		return err
	}
	list, err := a.db.SessionDownloads(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": id + ".zip"}))
	w.Header().Set("Cache-Control", "no-store")
	z := zip.NewWriter(w)
	for i, d := range list {
		f, err := a.blobs.Open(keys.ForProject(r.Context(), p.ID), d.BlobID)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			if i == 0 {
				return err // nothing written yet, so the client gets the reason
			}
			break
		}
		entry, err := z.CreateHeader(&zip.FileHeader{Name: d.Filename, Method: zip.Deflate, Modified: d.CreatedAt})
		if err == nil {
			_, err = io.Copy(entry, f)
		}
		_ = f.Close()
		if err != nil {
			break
		}
	}
	_ = z.Close()
	return nil
}

// parseCertificate accepts one PEM or DER certificate authority certificate.
func parseCertificate(data []byte) (string, error) {
	der := data
	if block, rest := pem.Decode(data); block != nil {
		if block.Type != "CERTIFICATE" || len(strings.TrimSpace(string(rest))) > 0 {
			return "", bad("expected exactly one PEM CERTIFICATE block")
		}
		der = block.Bytes
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return "", bad("the file is not an X.509 certificate")
	}
	if !c.IsCA {
		return "", bad("the certificate is not a certificate authority")
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})), nil
}

func (a *API) createCertificate(w http.ResponseWriter, r *http.Request, p store.Project) error {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseMultipartForm(256 << 10); err != nil { // #nosec G120 -- MaxBytesReader caps the request.
		return bad("expected a multipart file of at most 256 KiB")
	}
	form := r.MultipartForm
	defer func() { _ = form.RemoveAll() }()
	files := form.File["file"]
	if len(files) != 1 {
		return bad("expected a single file field")
	}
	f, err := files[0].Open()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(f, 256<<10))
	_ = f.Close()
	if err != nil {
		return err
	}
	text, err := parseCertificate(data)
	if err != nil {
		return err
	}
	c, err := a.db.CreateCertificate(r.Context(), p.ID, text)
	if err != nil {
		return err
	}
	write(w, 200, c)
	return nil
}
func (a *API) listCertificates(w http.ResponseWriter, r *http.Request, p store.Project) error {
	list, err := a.db.Certificates(r.Context(), p.ID)
	if err != nil {
		return err
	}
	write(w, 200, list)
	return nil
}
func (a *API) getCertificate(w http.ResponseWriter, r *http.Request, p store.Project) error {
	c, err := a.db.Certificate(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, c)
	return nil
}
func (a *API) deleteCertificate(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.db.DeleteCertificate(r.Context(), p.ID, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// downloadWindow is how long after a session ends its agent may still push
// files, for the final collection that runs during release.
const downloadWindow = 2 * time.Minute

// stateInternal mounts the agent-facing state routes on the internal listener.
func (a *API) stateInternal(m *http.ServeMux) {
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/context", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("sessionId")
		if !a.signer.VerifyAgent(id, bearer(r)) {
			fail(w, contract.ErrUnauthorized)
			return
		}
		record, err := a.db.Lookup(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		if !record.Live() {
			fail(w, contract.ErrNotFound)
			return
		}
		f, err := a.service.OpenContext(r.Context(), record)
		if err != nil {
			fail(w, err)
			return
		}
		defer func() { _ = f.Close() }()
		w.Header().Set("Content-Type", "application/x-tar")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.Copy(w, f)
	})
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/cookies", a.serveCookies)
	m.HandleFunc("PUT /internal/v1/sessions/{sessionId}/cookies", a.storeCookies)
	m.HandleFunc("PUT /internal/v1/sessions/{sessionId}/usage", a.reportUsage)
	m.HandleFunc("GET /internal/v1/sessions/{sessionId}/alive", a.alive)
	m.HandleFunc("PUT /internal/v1/sessions/{sessionId}/observe/{kind}", a.storeObserve)
	m.HandleFunc("PUT /internal/v1/sessions/{sessionId}/downloads", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("sessionId")
		if !a.signer.VerifyAgent(id, bearer(r)) {
			fail(w, contract.ErrUnauthorized)
			return
		}
		record, err := a.db.Lookup(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		if !record.Live() && (record.EndedAt == nil || time.Since(*record.EndedAt) > downloadWindow) {
			fail(w, contract.ErrNotRunning)
			return
		}
		name, ok := uploadName(r.URL.Query().Get("filename"))
		if !ok {
			fail(w, bad("invalid file name"))
			return
		}
		if err := a.storeDownload(r.WithContext(keys.ForProject(r.Context(), record.ProjectID)), id, name); err != nil {
			fail(w, err)
			return
		}
		write(w, 200, map[string]string{"status": "stored"})
	})
}

// serveCookies gives a starting session's agent its context's cookie
// checkpoint.
func (a *API) serveCookies(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if !record.Live() {
		fail(w, contract.ErrNotFound)
		return
	}
	jar, err := a.service.OpenCookies(r.Context(), record)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(jar)
}

// storeCookies keeps a running persisting session's cookie checkpoint. 409:
// the session does not hold its context's writer lease (or saves only what
// its client confirms).
func (a *API) storeCookies(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	record, err := a.db.Lookup(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	lost := problem{http.StatusConflict, "session does not hold its context's writer lease"}
	if record.Status != store.Running || record.ContextID == "" || !record.ContextPersist {
		fail(w, lost)
		return
	}
	if ok, err := a.db.ContextSaveAllowed(r.Context(), id); err != nil || !ok {
		fail(w, lost)
		return
	}
	jar, err := io.ReadAll(io.LimitReader(r.Body, session.CookieJarLimit+1))
	if err != nil {
		fail(w, bad("invalid cookie checkpoint"))
		return
	}
	switch err := a.service.StoreCookies(r.Context(), record, jar); {
	case errors.Is(err, session.ErrCookieJar):
		fail(w, bad(err.Error()))
	case errors.Is(err, contract.ErrNotFound):
		fail(w, lost)
	case err != nil:
		fail(w, err)
	default:
		write(w, 200, map[string]string{"status": "stored"})
	}
}

// alive answers a sandbox agent's heartbeat: 200 while its session is live,
// 410 once it has ended (or never existed), and the agent then stops the
// sandbox. Any other answer counts as a missed heartbeat.
func (a *API) alive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	rec, err := a.db.Lookup(r.Context(), id)
	if err != nil && !errors.Is(err, contract.ErrNotFound) {
		fail(w, err)
		return
	}
	switch status := heartbeatStatus(rec, err, time.Now()); status {
	case "live", "ending":
		write(w, 200, map[string]string{"status": status})
	default:
		write(w, http.StatusGone, map[string]string{"status": status})
	}
}

// endGrace is how long after a session ends its sandbox's heartbeat is
// still answered: the owner thaws it, saves its context and downloads
// (session saveState, at most 2 minutes) and removes it (8 s) after the
// session is marked ended. Answering "gone" sooner would make the agent
// stop the browser in the middle of that save.
const endGrace = 3 * time.Minute

// heartbeatStatus is a sandbox heartbeat's answer for its session's row:
// "live", "ending" (ended within endGrace: keep running, the owner removes
// the sandbox) or "ended" (410: the agent stops the sandbox).
func heartbeatStatus(rec store.Session, err error, now time.Time) string {
	switch {
	case err != nil:
		return "ended"
	case rec.Live():
		return "live"
	case rec.EndedAt != nil && now.Sub(*rec.EndedAt) < endGrace:
		return "ending"
	}
	return "ended"
}

func (a *API) reportUsage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sessionId")
	if !a.signer.VerifyAgent(id, bearer(r)) {
		fail(w, contract.ErrUnauthorized)
		return
	}
	var v struct {
		ProxyBytes  int64 `json:"proxyBytes"`
		EgressBytes int64 `json:"egressBytes"`
		Diet        *struct {
			Mode         string           `json:"mode"`
			Blocked      map[string]int64 `json:"blocked"`
			AbortedBytes int64            `json:"abortedBytes"`
			Passthrough  int64            `json:"passthrough"`
		} `json:"diet"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&v) != nil || v.ProxyBytes < 0 || v.EgressBytes < 0 {
		fail(w, bad("invalid usage report"))
		return
	}
	var diet []byte
	if d := v.Diet; d != nil {
		if len(d.Mode) > 16 || len(d.Blocked) > 32 || d.AbortedBytes < 0 || d.Passthrough < 0 {
			fail(w, bad("invalid usage report"))
			return
		}
		for k, n := range d.Blocked {
			if len(k) > 32 || n < 0 {
				fail(w, bad("invalid usage report"))
				return
			}
		}
		diet, _ = json.Marshal(d)
	}
	if err := a.db.SetUsage(r.Context(), id, v.ProxyBytes, v.EgressBytes, diet); err != nil {
		fail(w, err)
		return
	}
	write(w, 200, map[string]string{"status": "recorded"})
}

// errSessionDownloads is a 429: the agent stops the session's downloads when it sees one.
var errSessionDownloads = problem{http.StatusTooManyRequests, "the session reached OPENBASE_DOWNLOAD_MAX_FILES or OPENBASE_DOWNLOAD_MAX_SESSION_BYTES"}

func (a *API) storeDownload(r *http.Request, sessionID, name string) error {
	// The agent pushes one file at a time per session, so this check and the
	// insert below do not race with another push of the same session.
	count, used, err := a.db.DownloadUsage(r.Context(), sessionID, name)
	if err != nil {
		return err
	}
	if count >= a.cfg.DownloadMaxFiles || used >= a.cfg.DownloadMaxSessionBytes {
		return errSessionDownloads
	}
	limit, sessionCap := a.cfg.DownloadMaxBytes, false
	if left := a.cfg.DownloadMaxSessionBytes - used; left < limit {
		limit, sessionCap = left, true
	}
	hash := sha256.New()
	counted := &countingReader{r: io.TeeReader(&session.Capped{R: r.Body, N: limit}, hash)}
	id := uuid.NewString()
	if err := a.blobs.Put(r.Context(), id, counted); err != nil {
		_ = a.blobs.Remove(r.Context(), id)
		if errors.Is(err, session.ErrTooLarge) {
			if sessionCap {
				return errSessionDownloads
			}
			return problem{http.StatusRequestEntityTooLarge, "the download exceeds OPENBASE_DOWNLOAD_MAX_BYTES"}
		}
		return err
	}
	kind := mime.TypeByExtension(path.Ext(name))
	if kind == "" {
		kind = "application/octet-stream"
	}
	old, err := a.db.PutDownload(r.Context(), sessionID, store.Download{Filename: name, MimeType: kind, Size: counted.n,
		Checksum: hex.EncodeToString(hash.Sum(nil)), BlobID: id})
	if err != nil {
		_ = a.blobs.Remove(r.Context(), id)
		return err
	}
	if old != "" && old != id {
		_ = a.blobs.Remove(r.Context(), old)
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
