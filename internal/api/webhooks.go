// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/base64"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/store"
	"github.com/afterfault/openbase/internal/webhook"
)

// rotationOverlap is how long the previous webhook secret keeps signing.
const rotationOverlap = 24 * time.Hour

func queryLimit(r *http.Request, def, maxN int) (int, error) {
	s := r.URL.Query().Get("limit")
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxN {
		return 0, bad("limit must be between 1 and " + strconv.Itoa(maxN))
	}
	return n, nil
}

func cursorPage(w http.ResponseWriter, data any, limit int, next string) {
	var nextCursor *string
	if next != "" {
		nextCursor = &next
	}
	write(w, 200, map[string]any{"data": data, "limit": limit, "nextCursor": nextCursor})
}

func validID(id string) error {
	if uuid.Validate(id) != nil {
		return contract.ErrNotFound
	}
	return nil
}

// ---- Webhooks ----

func (a *API) webhooksOn() error {
	if a.platform.Webhooks == nil {
		return problem{501, "webhooks are not enabled on this server"}
	}
	return nil
}

func eventTypes(list []string) ([]string, error) {
	if len(list) == 0 {
		return nil, bad("eventTypes must list at least one event type")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, t := range list {
		n := webhook.Normalize(t)
		if n == "" {
			return nil, bad("unknown event type " + t)
		}
		if seen[n] {
			return nil, bad("eventTypes must be unique")
		}
		seen[n] = true
		out = append(out, n)
	}
	return out, nil
}

func (a *API) checkEndpoint(raw string) error {
	if err := webhook.CheckEndpoint(raw, a.cfg.WebhookAllowHTTP); err != nil {
		return bad(err.Error())
	}
	// Name a literal address the egress policy denies now, rather than
	// only in the delivery log later.
	if u, err := url.Parse(raw); err == nil && a.platform.Guard != nil {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && a.platform.Guard.Denied(ip.Unmap()) {
			return bad("endpoint address is not allowed by the egress policy")
		}
	}
	return nil
}

func (a *API) createWebhook(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.webhooksOn(); err != nil {
		return err
	}
	var v struct {
		Endpoint   string   `json:"endpoint"`
		EventTypes []string `json:"eventTypes"`
	}
	if _, err := strict(w, r, &v, false, "endpoint", "eventTypes"); err != nil {
		return err
	}
	if err := a.checkEndpoint(v.Endpoint); err != nil {
		return err
	}
	types, err := eventTypes(v.EventTypes)
	if err != nil {
		return err
	}
	secret, err := webhook.NewSecret()
	if err != nil {
		return err
	}
	sealed, err := a.platform.Webhooks.SealSecret(secret)
	if err != nil {
		return err
	}
	hook, err := a.db.CreateWebhook(r.Context(), p.ID, v.Endpoint, types, sealed, a.cfg.WebhookMaxEndpoints)
	if err != nil {
		return err
	}
	write(w, 201, struct {
		store.Webhook
		Secret string `json:"secret"`
	}{hook, secret})
	return nil
}

func (a *API) listWebhooks(w http.ResponseWriter, r *http.Request, p store.Project) error {
	limit, err := queryLimit(r, 20, 100)
	if err != nil {
		return err
	}
	cursor := r.URL.Query().Get("cursor")
	if cursor != "" && uuid.Validate(cursor) != nil {
		return bad("invalid cursor")
	}
	list, next, err := a.db.Webhooks(r.Context(), p.ID, cursor, limit)
	if err != nil {
		return err
	}
	cursorPage(w, list, limit, next)
	return nil
}

func (a *API) getWebhook(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	hook, err := a.db.GetWebhook(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, hook)
	return nil
}

func (a *API) updateWebhook(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var v struct {
		Endpoint   *string  `json:"endpoint"`
		EventTypes []string `json:"eventTypes"`
		Enabled    *bool    `json:"enabled"`
	}
	raw, err := strict(w, r, &v, false, "endpoint", "eventTypes", "enabled")
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return bad("provide endpoint, eventTypes or enabled")
	}
	if v.Endpoint != nil {
		if err := a.checkEndpoint(*v.Endpoint); err != nil {
			return err
		}
	}
	var types []string
	if _, ok := raw["eventTypes"]; ok {
		if types, err = eventTypes(v.EventTypes); err != nil {
			return err
		}
	}
	if v.Enabled != nil && !*v.Enabled {
		return bad("enabled can only be set to true; delete the webhook to stop deliveries")
	}
	hook, err := a.db.UpdateWebhook(r.Context(), p.ID, id, v.Endpoint, types, v.Enabled != nil)
	if err != nil {
		return err
	}
	if v.Enabled != nil && a.platform.Webhooks != nil {
		a.platform.Webhooks.Wake()
	}
	write(w, 200, hook)
	return nil
}

func (a *API) deleteWebhook(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if err := a.db.DeleteWebhook(r.Context(), p.ID, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) rotateWebhook(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.webhooksOn(); err != nil {
		return err
	}
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var v struct {
		RevokeImmediately bool `json:"revokeImmediately"`
	}
	if _, err := strict(w, r, &v, true, "revokeImmediately"); err != nil {
		return err
	}
	hook, err := a.db.GetWebhook(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	if !v.RevokeImmediately && hook.PreviousUntil != nil && hook.PreviousUntil.After(time.Now()) {
		return problem{http.StatusTooManyRequests, "the previous secret is still active; wait until it expires or pass revokeImmediately"}
	}
	secret, err := webhook.NewSecret()
	if err != nil {
		return err
	}
	sealed, err := a.platform.Webhooks.SealSecret(secret)
	if err != nil {
		return err
	}
	var until *time.Time
	if !v.RevokeImmediately {
		t := time.Now().Add(rotationOverlap)
		until = &t
	}
	if err := a.db.RotateWebhook(r.Context(), p.ID, id, sealed, until); err != nil {
		return err
	}
	write(w, 200, map[string]string{"secret": secret})
	return nil
}

func (a *API) webhookDeliveries(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	limit, err := queryLimit(r, 50, 500)
	if err != nil {
		return err
	}
	hook, err := a.db.GetWebhook(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	list, err := a.db.Deliveries(r.Context(), p.ID, id, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"data": list, "enabled": hook.Enabled, "consecutiveFailures": hook.ConsecutiveFailures})
	return nil
}

func (a *API) redeliver(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.webhooksOn(); err != nil {
		return err
	}
	id, did := r.PathValue("id"), r.PathValue("did")
	if err := validID(id); err != nil {
		return err
	}
	if err := validID(did); err != nil {
		return err
	}
	d, err := a.db.Redeliver(r.Context(), p.ID, id, did)
	if err != nil {
		return err
	}
	a.platform.Webhooks.Wake()
	write(w, 202, d)
	return nil
}

// ---- Secrets ----

var secretSuite = struct {
	kem  hpke.KEM
	kdf  hpke.KDF
	aead hpke.AEAD
}{hpke.DHKEM(ecdh.X25519()), hpke.HKDFSHA256(), hpke.AES256GCM()}

func (a *API) secretsOn() error {
	if a.platform.Functions == nil {
		return problem{501, "secrets need functions, which are not enabled on this server"}
	}
	return nil
}

func (a *API) keypairFor(r *http.Request, p store.Project) (store.Keypair, error) {
	key, err := blob.DeriveKey(a.cfg.SecretKey, "secrets keypair v1")
	if err != nil {
		return store.Keypair{}, err
	}
	return a.db.EnsureKeypair(r.Context(), p.ID, func() ([]byte, []byte, error) {
		priv, err := secretSuite.kem.GenerateKey()
		if err != nil {
			return nil, nil, err
		}
		raw, err := priv.Bytes()
		if err != nil {
			return nil, nil, err
		}
		sealed, err := blob.SealBytes(key, raw)
		return priv.PublicKey().Bytes(), sealed, err
	})
}

func (a *API) keypair(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.secretsOn(); err != nil {
		return err
	}
	k, err := a.keypairFor(r, p)
	if err != nil {
		return err
	}
	write(w, 200, map[string]string{"id": k.ID, "publicKey": base64.StdEncoding.EncodeToString(k.PublicKey)})
	return nil
}

// unseal opens an HPKE-sealed value with the project's keypair and reseals
// it with the server key for storage.
func (a *API) unseal(r *http.Request, p store.Project, keypairID, sealedValue string) ([]byte, error) {
	if keypairID == "" || sealedValue == "" {
		return nil, bad("sealedSecretValue and keypairId are required")
	}
	if uuid.Validate(keypairID) != nil {
		return nil, bad("unknown keypairId; fetch GET /v1/secrets/keypair")
	}
	k, err := a.db.KeypairByID(r.Context(), p.ID, keypairID)
	if errors.Is(err, contract.ErrNotFound) {
		return nil, bad("unknown keypairId; fetch GET /v1/secrets/keypair")
	}
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(sealedValue)
	if err != nil {
		return nil, bad("sealedSecretValue must be base64")
	}
	key, err := blob.DeriveKey(a.cfg.SecretKey, "secrets keypair v1")
	if err != nil {
		return nil, err
	}
	raw, err := blob.OpenBytes(key, k.SealedPrivate)
	if err != nil {
		return nil, err
	}
	priv, err := secretSuite.kem.NewPrivateKey(raw)
	if err != nil {
		return nil, err
	}
	plain, err := hpke.Open(priv, secretSuite.kdf, secretSuite.aead, nil, ct)
	if err != nil {
		return nil, bad("sealedSecretValue could not be opened with this keypair")
	}
	if len(plain) > 64<<10 {
		return nil, bad("secret values are limited to 64 KiB")
	}
	return a.platform.Functions.SealSecret(plain)
}

func validSecretKey(k string) error {
	if k == "" || len(k) > 256 {
		return bad("secretKey must be 1 to 256 characters")
	}
	for _, c := range k {
		if unicode.IsControl(c) || unicode.IsSpace(c) {
			return bad("secretKey must not contain spaces or control characters")
		}
	}
	return nil
}

func (a *API) createSecret(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.secretsOn(); err != nil {
		return err
	}
	var v struct {
		SecretKey         string `json:"secretKey"`
		SealedSecretValue string `json:"sealedSecretValue"`
		KeypairID         string `json:"keypairId"`
	}
	if _, err := strict(w, r, &v, false, "secretKey", "sealedSecretValue", "keypairId"); err != nil {
		return err
	}
	if err := validSecretKey(v.SecretKey); err != nil {
		return err
	}
	sealed, err := a.unseal(r, p, v.KeypairID, v.SealedSecretValue)
	if err != nil {
		return err
	}
	s, err := a.db.CreateSecret(r.Context(), p.ID, v.SecretKey, sealed)
	if err != nil {
		return err
	}
	write(w, 201, s)
	return nil
}

func (a *API) updateSecret(w http.ResponseWriter, r *http.Request, p store.Project) error {
	if err := a.secretsOn(); err != nil {
		return err
	}
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	var v struct {
		SealedSecretValue string `json:"sealedSecretValue"`
		KeypairID         string `json:"keypairId"`
	}
	if _, err := strict(w, r, &v, false, "sealedSecretValue", "keypairId"); err != nil {
		return err
	}
	if _, err := a.db.GetSecret(r.Context(), p.ID, id); err != nil {
		return err
	}
	sealed, err := a.unseal(r, p, v.KeypairID, v.SealedSecretValue)
	if err != nil {
		return err
	}
	s, err := a.db.UpdateSecret(r.Context(), p.ID, id, sealed)
	if err != nil {
		return err
	}
	write(w, 200, s)
	return nil
}

func (a *API) getSecret(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	s, err := a.db.GetSecret(r.Context(), p.ID, id)
	if err != nil {
		return err
	}
	write(w, 200, s)
	return nil
}

func (a *API) deleteSecret(w http.ResponseWriter, r *http.Request, p store.Project) error {
	id := r.PathValue("id")
	if err := validID(id); err != nil {
		return err
	}
	if err := a.db.DeleteSecret(r.Context(), p.ID, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func secretPage(r *http.Request) (store.SecretPage, error) {
	q := r.URL.Query()
	pg := store.SecretPage{Cursor: q.Get("cursor")}
	var err error
	if pg.Limit, err = queryLimit(r, 20, 1000); err != nil {
		return pg, err
	}
	if pg.Cursor != "" && uuid.Validate(pg.Cursor) != nil {
		return pg, bad("invalid cursor")
	}
	for name, dst := range map[string]**time.Time{"startAt": &pg.StartAt, "endAt": &pg.EndAt} {
		if s := q.Get(name); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				return pg, bad(name + " must be an RFC 3339 date-time")
			}
			*dst = &t
		}
	}
	return pg, nil
}

func (a *API) listSecrets(w http.ResponseWriter, r *http.Request, p store.Project) error {
	pg, err := secretPage(r)
	if err != nil {
		return err
	}
	list, next, err := a.db.Secrets(r.Context(), p.ID, pg)
	if err != nil {
		return err
	}
	cursorPage(w, list, pg.Limit, next)
	return nil
}
