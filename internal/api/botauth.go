// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/secret"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/botauth"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
)

const (
	// botAuthKeyLimit is the most keys one project's directory publishes.
	botAuthKeyLimit = 10
	// botAuthDirectoryMaxAge is how long verifiers may cache a directory,
	// and so the longest a revoked key may still verify at a cache.
	botAuthDirectoryMaxAge = time.Hour
	// botAuthDirectoryTTL is how long a directory response's signatures are
	// valid; longer than the cache lifetime so a cached copy still verifies.
	botAuthDirectoryTTL = 24 * time.Hour
	// botAuthDefaultActivation is how long a rotated-in key is published
	// before it signs, so verifiers' cached directories pick it up first.
	botAuthDefaultActivation = botAuthDirectoryMaxAge
	// botAuthDefaultOverlap is how long an old key stays published after its
	// successor starts signing.
	botAuthDefaultOverlap = 24 * time.Hour
	botAuthMaxDelay       = 30 * 24 * time.Hour
	botAuthMaxOverlap     = 90 * 24 * time.Hour
)

// botAuthDirectories caches each project's signed directory response, so a
// burst of verifier fetches does not unseal and sign every key each time.
// An entry is reused while the signed inputs (the agent's authority and the
// published keys with their validity) are unchanged and it is younger than
// botAuthDirectoryMaxAge, so a cached copy at a verifier still verifies for
// most of botAuthDirectoryTTL. A key or settings change alters the inputs,
// so it is re-signed at the next fetch, on every API replica.
type botAuthDirectories struct {
	mu      sync.Mutex
	entries map[string]botAuthDirectory
}

type botAuthDirectory struct {
	inputs string
	signed time.Time
	body   []byte
	h      botauth.DirectoryHeaders
}

func (c *botAuthDirectories) get(project, inputs string, now time.Time) (botAuthDirectory, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[project]
	if !ok || e.inputs != inputs || now.Before(e.signed) || now.Sub(e.signed) >= botAuthDirectoryMaxAge {
		return botAuthDirectory{}, false
	}
	return e, true
}

func (c *botAuthDirectories) put(project string, e botAuthDirectory) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]botAuthDirectory{}
	}
	c.entries[project] = e
}

// botAuthSealKey derives the key that seals a project's signing keys.
func botAuthSealKey(secret, project string) ([]byte, error) {
	return blob.DeriveKey(secret, "botauth v1 "+project)
}

type botAuthKeyView struct {
	ID          string      `json:"id"`
	Status      string      `json:"status"`
	JWK         botauth.JWK `json:"publicKey"`
	CreatedAt   time.Time   `json:"createdAt"`
	ActivatesAt time.Time   `json:"activatesAt"`
	RetiresAt   *time.Time  `json:"retiresAt,omitempty"`
	RevokedAt   *time.Time  `json:"revokedAt,omitempty"`
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

// keyView is the public face of a key: its public JWK and lifecycle, never
// the private key.
func keyView(k store.BotAuthKey, now time.Time) botAuthKeyView {
	return botAuthKeyView{ID: k.ID, Status: k.Status(now), JWK: botauth.PublicJWK(ed25519.PublicKey(k.PublicKey)), CreatedAt: k.CreatedAt.UTC(),
		ActivatesAt: k.ActivatesAt.UTC(), RetiresAt: utc(k.RetiresAt), RevokedAt: utc(k.RevokedAt)}
}

type botAuthSettingsView struct {
	SignatureAgent string    `json:"signatureAgent"`
	Format         string    `json:"format"`
	Scope          any       `json:"scope"`
	DirectoryURL   string    `json:"directoryUrl"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

func scopeView(all bool, hosts []string) any {
	if all {
		return "all"
	}
	if hosts == nil {
		return []string{}
	}
	return hosts
}

func (a *API) settingsView(p string, v store.BotAuthSettings) botAuthSettingsView {
	return botAuthSettingsView{SignatureAgent: v.SignatureAgent, Format: v.Format, Scope: scopeView(v.All, v.Hosts),
		DirectoryURL: a.cfg.PublicURL + "/v1/x/botauth/directories/" + p, CreatedAt: v.CreatedAt.UTC(), UpdatedAt: v.UpdatedAt.UTC()}
}

func (a *API) botAuthRoutes(m *http.ServeMux) {
	for pattern, fn := range map[string]endpoint{
		"GET /v1/x/botauth/keys":              a.botAuthKeys,
		"POST /v1/x/botauth/keys":             a.createBotAuthKey,
		"POST /v1/x/botauth/keys/rotate":      a.rotateBotAuthKey,
		"POST /v1/x/botauth/keys/{id}/revoke": a.revokeBotAuthKey,
		"GET /v1/x/botauth/settings":          a.getBotAuthSettings,
		"PUT /v1/x/botauth/settings":          a.putBotAuthSettings,
		"DELETE /v1/x/botauth/settings":       a.deleteBotAuthSettings,
	} {
		m.HandleFunc(pattern, a.secured(fn))
	}
	// Directories are public: verifiers fetch them without credentials.
	m.HandleFunc("GET /v1/x/botauth/directories/{projectId}", func(w http.ResponseWriter, r *http.Request) {
		a.serveDirectory(w, r, r.PathValue("projectId"))
	})
	m.HandleFunc("GET "+botauth.WellKnownPath, func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.BotAuthDirectoryProject == "" {
			fail(w, contract.ErrNotFound)
			return
		}
		a.serveDirectory(w, r, a.cfg.BotAuthDirectoryProject)
	})
}

func (a *API) botAuthKeys(w http.ResponseWriter, r *http.Request, p store.Project) error {
	keys, err := a.db.BotAuthKeys(r.Context(), p.ID)
	if err != nil {
		return err
	}
	now := time.Now()
	out := make([]botAuthKeyView, 0, len(keys))
	for _, k := range keys {
		out = append(out, keyView(k, now))
	}
	write(w, 200, map[string]any{"keys": out})
	return nil
}

type keyRequest struct {
	ActivateAfterSeconds *int64
	OverlapSeconds       *int64
}

func seconds(v *int64, def, limit time.Duration, name string) (time.Duration, error) {
	if v == nil {
		return def, nil
	}
	if *v < 0 || *v > int64(limit/time.Second) {
		return 0, bad(name + " must be 0 to " + strconv.FormatInt(int64(limit/time.Second), 10))
	}
	return time.Duration(*v) * time.Second, nil
}

// newBotAuthKey generates a key for the project and seals its seed.
func (a *API) newBotAuthKey(project string) (store.BotAuthKey, error) {
	priv, id, err := botauth.GenerateKey()
	if err != nil {
		return store.BotAuthKey{}, err
	}
	key, err := botAuthSealKey(a.cfg.SecretKey, project)
	if err != nil {
		return store.BotAuthKey{}, err
	}
	sealed, err := blob.SealBytes(key, priv.Seed())
	if err != nil {
		return store.BotAuthKey{}, err
	}
	return store.BotAuthKey{ID: id, ProjectID: project, PublicKey: priv.Public().(ed25519.PublicKey), SealedSeed: sealed}, nil
}

func (a *API) createBotAuthKey(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v keyRequest
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	if v.OverlapSeconds != nil {
		return bad("overlapSeconds applies to rotation only")
	}
	// Like a rotation, a key added beside published ones waits until
	// verifiers' cached directories list it before it signs; the project's
	// first key signs at once. An explicit activateAfterSeconds applies
	// either way.
	first, err := seconds(v.ActivateAfterSeconds, 0, botAuthMaxDelay, "activateAfterSeconds")
	if err != nil {
		return err
	}
	delay, err := seconds(v.ActivateAfterSeconds, botAuthDefaultActivation, botAuthMaxDelay, "activateAfterSeconds")
	if err != nil {
		return err
	}
	k, err := a.newBotAuthKey(p.ID)
	if err != nil {
		return err
	}
	if k, err = a.db.AddBotAuthKey(r.Context(), k, first, delay, botAuthKeyLimit); err != nil {
		return err
	}
	write(w, 201, keyView(k, time.Now()))
	return nil
}

func (a *API) rotateBotAuthKey(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v keyRequest
	if err := body(w, r, &v, true); err != nil {
		return err
	}
	delay, err := seconds(v.ActivateAfterSeconds, botAuthDefaultActivation, botAuthMaxDelay, "activateAfterSeconds")
	if err != nil {
		return err
	}
	overlap, err := seconds(v.OverlapSeconds, botAuthDefaultOverlap, botAuthMaxOverlap, "overlapSeconds")
	if err != nil {
		return err
	}
	k, err := a.newBotAuthKey(p.ID)
	if err != nil {
		return err
	}
	k, old, err := a.db.RotateBotAuthKey(r.Context(), k, delay, overlap, botAuthKeyLimit)
	if err != nil {
		return err
	}
	now := time.Now()
	retiring := make([]botAuthKeyView, 0, len(old))
	for _, o := range old {
		retiring = append(retiring, keyView(o, now))
	}
	write(w, 201, map[string]any{"key": keyView(k, now), "retiring": retiring})
	return nil
}

func (a *API) revokeBotAuthKey(w http.ResponseWriter, r *http.Request, p store.Project) error {
	k, err := a.db.RevokeBotAuthKey(r.Context(), p.ID, r.PathValue("id"))
	if err != nil {
		return err
	}
	write(w, 200, keyView(k, time.Now()))
	return nil
}

func (a *API) getBotAuthSettings(w http.ResponseWriter, r *http.Request, p store.Project) error {
	v, err := a.db.BotAuthSettings(r.Context(), p.ID)
	if err != nil {
		return err
	}
	if v == nil {
		return problem{http.StatusNotFound, "this project has no bot auth settings"}
	}
	write(w, 200, a.settingsView(p.ID, *v))
	return nil
}

// parseScope reads a scope: the string "all" or a list of hosts.
func parseScope(raw json.RawMessage, name string) (all bool, hosts []string, set bool, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, nil, false, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s != "all" {
			return false, nil, true, bad(name + " must be \"all\" or a list of hosts")
		}
		return true, nil, true, nil
	}
	if err := json.Unmarshal(raw, &hosts); err != nil {
		return false, nil, true, bad(name + " must be \"all\" or a list of hosts")
	}
	if hosts, err = botauth.CanonicalHosts(hosts); err != nil {
		return false, nil, true, bad(name + ": " + err.Error())
	}
	return false, hosts, true, nil
}

// agentURL validates a Signature-Agent URL. An origin alone means the
// directory at its well-known path.
func agentURL(raw, name string) (string, error) {
	u, err := botauth.CheckAgentURL(raw)
	if err != nil {
		return "", bad(name + ": " + err.Error())
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = botauth.WellKnownPath
	}
	return u.String(), nil
}

func (a *API) putBotAuthSettings(w http.ResponseWriter, r *http.Request, p store.Project) error {
	var v struct {
		SignatureAgent string
		Format         string
		Scope          json.RawMessage
	}
	if err := body(w, r, &v, false); err != nil {
		return err
	}
	agent, err := agentURL(v.SignatureAgent, "signatureAgent")
	if err != nil {
		return err
	}
	format, err := botauth.ParseFormat(v.Format)
	if err != nil {
		return bad("format must be cloudflare or ietf")
	}
	all, hosts, _, err := parseScope(v.Scope, "scope")
	if err != nil {
		return err
	}
	saved, err := a.db.SetBotAuthSettings(r.Context(), p.ID, store.BotAuthSettings{SignatureAgent: agent, Format: string(format), All: all, Hosts: hosts})
	if err != nil {
		return err
	}
	write(w, 200, a.settingsView(p.ID, saved))
	return nil
}

func (a *API) deleteBotAuthSettings(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.db.DeleteBotAuthSettings(r.Context(), p.ID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// openSeed unseals a key's private seed. It never leaves the process except
// to the agent of a session signing with it.
func (a *API) openSeed(k store.BotAuthKey) (ed25519.PrivateKey, error) {
	key, err := botAuthSealKey(a.cfg.SecretKey, k.ProjectID)
	if err != nil {
		return nil, err
	}
	seed, err := blob.OpenBytes(key, k.SealedSeed)
	if err != nil {
		return nil, err
	}
	return botauth.KeyFromSeed(seed, k.ID)
}

// serveDirectory serves a project's key directory: every published key,
// with one signature per key proving possession (directory draft,
// appendix B). It is cacheable for botAuthDirectoryMaxAge. A project
// without bot auth settings has no directory; one whose keys are all
// revoked serves an empty one, so verifiers drop the revoked keys.
func (a *API) serveDirectory(w http.ResponseWriter, r *http.Request, project string) {
	body, h, err := a.directory(r.Context(), project, time.Now())
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", botauth.MediaType)
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(int(botAuthDirectoryMaxAge/time.Second)))
	w.Header().Set("Content-Digest", h.ContentDigest)
	if h.Signature != "" {
		w.Header().Set("Signature-Input", h.SignatureInput)
		w.Header().Set("Signature", h.Signature)
	}
	w.WriteHeader(200)
	_, _ = w.Write(body)
}

func (a *API) directory(ctx context.Context, project string, now time.Time) ([]byte, botauth.DirectoryHeaders, error) {
	var h botauth.DirectoryHeaders
	settings, err := a.db.BotAuthSettings(ctx, project)
	if err != nil {
		return nil, h, err
	}
	if settings == nil {
		return nil, h, contract.ErrNotFound
	}
	u, err := botauth.CheckAgentURL(settings.SignatureAgent)
	if err != nil {
		return nil, h, err
	}
	authority, err := botauth.Authority(u)
	if err != nil {
		return nil, h, err
	}
	keys, err := a.db.BotAuthKeys(ctx, project)
	if err != nil {
		return nil, h, err
	}
	published := make([]store.BotAuthKey, 0, len(keys))
	inputs := []string{authority}
	for _, k := range keys {
		if !k.Published(now) {
			continue
		}
		published = append(published, k)
		input := k.ID + " " + strconv.FormatInt(k.ActivatesAt.Unix(), 10)
		if k.RetiresAt != nil {
			input += " " + strconv.FormatInt(k.RetiresAt.Unix(), 10)
		}
		inputs = append(inputs, input)
	}
	fingerprint := strings.Join(inputs, "\n")
	if e, ok := a.directories.get(project, fingerprint, now); ok {
		return e.body, e.h, nil
	}
	list := []botauth.DirectoryKey{}
	for _, k := range published {
		priv, err := a.openSeed(k)
		if err != nil {
			return nil, h, errors.New("a bot auth key could not be unsealed; was OPENBASE_SECRET_KEY changed?")
		}
		d := botauth.DirectoryKey{Key: secret.New(priv), Nbf: k.ActivatesAt.Unix()}
		if k.RetiresAt != nil {
			d.Exp = k.RetiresAt.Unix()
		}
		list = append(list, d)
	}
	body, h, err := botauth.Directory(list, authority, now.Unix(), now.Add(botAuthDirectoryTTL).Unix())
	if err != nil {
		return nil, h, err
	}
	a.directories.put(project, botAuthDirectory{inputs: fingerprint, signed: now, body: body, h: h})
	return body, h, nil
}

// agentAuthority is the authority a Signature-Agent URL names.
func agentAuthority(raw string) (string, error) {
	u, err := botauth.CheckAgentURL(raw)
	if err != nil {
		return "", err
	}
	return botauth.Authority(u)
}

// botAuthParams reads browserSettings.botAuth: the session signs with the
// project's current key (or a pinned one), for the scope given or the
// project's default scope. A session that cannot sign is refused here
// rather than starting unsigned.
func (a *API) botAuthParams(ctx context.Context, project string, raw json.RawMessage) (*store.BotAuthOptions, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var v struct {
		Enabled        bool
		KeyID          string
		SignatureAgent string
		Format         string
		Scope          json.RawMessage
	}
	if raw[0] != '{' || json.Unmarshal(raw, &v) != nil {
		return nil, bad("browserSettings.botAuth must be an object")
	}
	if !v.Enabled {
		return nil, nil
	}
	settings, err := a.db.BotAuthSettings(ctx, project)
	if err != nil {
		return nil, err
	}
	// Without settings the project serves no directory, so no verifier
	// could check what the session signs.
	if settings == nil {
		return nil, bad("this project has no bot auth settings, so it publishes no key directory for verifiers; set them with PUT /v1/x/botauth/settings")
	}
	o := &store.BotAuthOptions{KeyID: v.KeyID, SignatureAgent: settings.SignatureAgent, Format: settings.Format, All: settings.All, Hosts: settings.Hosts}
	if v.SignatureAgent != "" {
		if o.SignatureAgent, err = agentURL(v.SignatureAgent, "browserSettings.botAuth.signatureAgent"); err != nil {
			return nil, err
		}
		// The directory is signed for the settings' authority; a
		// Signature-Agent on another host would point verifiers at a
		// directory that does not vouch for these keys.
		want, err := agentAuthority(settings.SignatureAgent)
		if err != nil {
			return nil, err
		}
		if got, err := agentAuthority(o.SignatureAgent); err != nil || got != want {
			return nil, bad("browserSettings.botAuth.signatureAgent must be on " + want + ", the host the project's key directory is served for")
		}
	}
	if v.Format != "" {
		f, err := botauth.ParseFormat(v.Format)
		if err != nil {
			return nil, bad("browserSettings.botAuth.format must be cloudflare or ietf")
		}
		o.Format = string(f)
	}
	if o.Format == "" {
		o.Format = string(botauth.FormatCloudflare)
	}
	all, hosts, set, err := parseScope(v.Scope, "browserSettings.botAuth.scope")
	if err != nil {
		return nil, err
	}
	if set {
		o.All, o.Hosts = all, hosts
	}
	if !o.All && len(o.Hosts) == 0 {
		return nil, bad("browserSettings.botAuth needs a scope: a list of hosts to sign for, or \"all\"")
	}
	keys, err := a.db.BotAuthKeys(ctx, project)
	if err != nil {
		return nil, err
	}
	if _, ok := store.SigningKey(keys, v.KeyID, time.Now()); !ok {
		if v.KeyID != "" {
			return nil, bad("browserSettings.botAuth.keyId is not an active bot auth key of this project")
		}
		return nil, bad("this project has no active bot auth key; create one with POST /v1/x/botauth/keys")
	}
	return o, nil
}

// serveBotAuthKey gives a signing session's agent the private key it signs
// with now. Each call picks the key again, so a rotation or revocation
// reaches running sessions at their next refresh.
func (a *API) serveBotAuthKey(w http.ResponseWriter, r *http.Request) {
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
	if !record.Live() || record.BotAuth == nil {
		fail(w, contract.ErrNotFound)
		return
	}
	keys, err := a.db.BotAuthKeys(r.Context(), record.ProjectID)
	if err != nil {
		fail(w, err)
		return
	}
	k, ok := store.SigningKey(keys, record.BotAuth.KeyID, time.Now())
	if !ok {
		fail(w, problem{http.StatusNotFound, "no active bot auth key"})
		return
	}
	priv, err := a.openSeed(k)
	if err != nil {
		fail(w, err)
		return
	}
	write(w, 200, contract.BotAuthKey{KeyID: k.ID, Seed: base64.RawURLEncoding.EncodeToString(priv.Seed())})
}
