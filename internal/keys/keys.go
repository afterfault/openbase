// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

// Package keys gives each project its own data encryption keys (DEKs) for
// everything it keeps in blob storage: saved browser profiles and cookies,
// session recordings and logs, screenshots, downloads, uploads and rendered videos.
//
// A project's DEK is 32 random bytes, stored only wrapped by a key-encryption
// key (KEK) from a Provider: the local provider, derived from
// OPENBASE_SECRET_KEY, or a customer-held key in Vault transit. A project may
// hold several DEK versions after rotations; new data is sealed under the
// newest and older versions stay readable. Unwrapped DEKs are cached in memory
// only, briefly, and every use checks the wrapped row still exists, so
// destroying a project's rows (crypto-shred) takes effect at once on every
// replica.
//
// Blobs wraps a blob store so every object written under a project's context
// (ForProject) is sealed under that project's data key, and every object
// written outside one under the installation's blob key.
package keys

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/afterfault/openbase/internal/blob"
	"github.com/afterfault/openbase/internal/contract"
	"github.com/afterfault/openbase/internal/netguard"
	"github.com/afterfault/openbase/internal/store"
)

// Provider wraps and unwraps data keys with one named key-encryption key. It
// is the shape AWS KMS (Encrypt/Decrypt with an encryption context), GCP KMS
// (encrypt/decrypt with additional authenticated data) and Vault transit
// (encrypt/decrypt with associated data) all share.
type Provider interface {
	// ID names the key-encryption key, stable across processes, such as
	// "local:3f2a…" or "vault:https://vault.example.com/v1/transit/keys/ob".
	ID() string
	// Wrap encrypts a data key, binding aad to it.
	Wrap(ctx context.Context, plaintext, aad []byte) ([]byte, error)
	// Unwrap decrypts what Wrap returned for the same aad.
	Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error)
}

var (
	// ErrUnavailable means the project's key-encryption key refused or failed
	// to unwrap or wrap a data key: a revoked token, a disabled or deleted
	// key, an unreachable key service or a changed OPENBASE_SECRET_KEY. The
	// project's saved logins cannot be opened until the key works again.
	ErrUnavailable = errors.New("the project's encryption key could not be used")
	// ErrDestroyed means the project's data key no longer exists: the
	// project is being deleted and its keys were destroyed.
	ErrDestroyed = errors.New("the project's data encryption key was destroyed")
)

// Refused reports whether err means a project's sealed data cannot be opened
// or written because of its keys.
func Refused(err error) bool {
	return errors.Is(err, ErrUnavailable) || errors.Is(err, ErrDestroyed) || errors.Is(err, ErrUnsealed) || errors.Is(err, ErrOtherProject)
}

// Providers a project can choose.
const (
	Local = "local"
	Vault = "vault"
)

// Store is what the manager keeps in the database (store.Store).
type Store interface {
	KeyProvider(ctx context.Context, project string) (*store.KeyProvider, error)
	ProjectKey(ctx context.Context, project string, version int) (store.ProjectKey, error)
	ProjectKeys(ctx context.Context, project string) ([]store.ProjectKey, error)
	AddProjectKey(ctx context.Context, k store.ProjectKey, initial store.KeyProvider) (store.ProjectKey, error)
	SwitchKeyProvider(ctx context.Context, p store.KeyProvider, rewrapped []store.ProjectKey) error
}

// Options are the operator's limits on customer key services.
type Options struct {
	// AllowHTTP lets a Vault address use plain http (OPENBASE_KMS_ALLOW_HTTP).
	AllowHTTP bool
	// Allow lists CIDR ranges a Vault address may resolve to despite the
	// private-range deny (OPENBASE_KMS_ALLOW).
	Allow []string
	// TTL is how long an unwrapped data key stays cached; 5 minutes when zero.
	TTL time.Duration
	// AllowUnsealed serves objects that have no encryption header, stored
	// before encryption at rest, and logs each one
	// (OPENBASE_ALLOW_UNSEALED_BLOBS). Without it they are refused.
	AllowUnsealed bool
}

// DefaultTTL is how long an unwrapped data key stays in memory.
const DefaultTTL = 5 * time.Minute

// Manager keeps projects' data keys.
type Manager struct {
	db        Store
	secret    string
	local     *LocalProvider
	allowHTTP bool
	unsealed  bool
	ttl       time.Duration
	client    *http.Client
	now       func() time.Time

	mu    sync.Mutex
	cache map[slot]cached
}

type slot struct {
	project string
	version int
}

// cached is an unwrapped data key and the digest of the wrapped row it came
// from: a row rewrapped or removed since is a miss.
type cached struct {
	wrapped [32]byte
	dek     []byte
	expires time.Time
}

// New builds a manager. secret is OPENBASE_SECRET_KEY.
func New(secret string, db Store, o Options) *Manager {
	guard, err := netguard.New(o.Allow)
	if err != nil {
		// The configuration validated the ranges; failing closed here
		// only denies more.
		guard, _ = netguard.New(nil)
	}
	ttl := o.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Manager{db: db, secret: secret, local: NewLocal(secret), allowHTTP: o.AllowHTTP, unsealed: o.AllowUnsealed, ttl: ttl,
		client: vaultClient(guard.DialContext), now: time.Now, cache: map[slot]cached{}}
}

// Local is the installation's own provider.
func (m *Manager) Local() *LocalProvider { return m.local }

const dekSize = 32

// binding is bound to a wrapped data key as additional data, and carried in
// its plaintext too, so a key wrapped for one project and version unwraps as
// no other even at a provider that ignores additional data.
func binding(project string, version int) []byte {
	return []byte("openbase project data key v1\x00" + project + "\x00" + strconv.Itoa(version))
}

func envelope(project string, version int, dek []byte) []byte {
	d := sha256.Sum256(binding(project, version))
	return append(d[:16:16], dek...)
}

func unenvelope(project string, version int, plain []byte) ([]byte, error) {
	d := sha256.Sum256(binding(project, version))
	if len(plain) != 16+dekSize || subtle.ConstantTimeCompare(plain[:16], d[:16]) != 1 {
		return nil, fmt.Errorf("%w: the wrapped data key does not belong to this project", ErrUnavailable)
	}
	return plain[16:], nil
}

// wrapWith wraps a data key for project and version.
func wrapWith(ctx context.Context, p Provider, project string, version int, dek []byte) ([]byte, error) {
	return p.Wrap(ctx, envelope(project, version, dek), binding(project, version))
}

func unwrapWith(ctx context.Context, p Provider, project string, version int, wrapped []byte) ([]byte, error) {
	plain, err := p.Unwrap(ctx, wrapped, binding(project, version))
	if err != nil {
		return nil, err
	}
	return unenvelope(project, version, plain)
}

// providerOf builds the provider a stored setting names; nil means local.
func (m *Manager) providerOf(p *store.KeyProvider) (Provider, error) {
	if p == nil || p.Provider == Local {
		return m.local, nil
	}
	if p.Provider != Vault {
		return nil, fmt.Errorf("%w: unknown key provider %q", ErrUnavailable, p.Provider)
	}
	token, err := m.openToken(p.ProjectID, p.SealedToken)
	if err != nil {
		return nil, fmt.Errorf("%w: the stored Vault token could not be unsealed (was OPENBASE_SECRET_KEY changed?)", ErrUnavailable)
	}
	return newVault(VaultConfig{Address: p.Address, Mount: p.Mount, KeyName: p.KeyName, Namespace: p.Namespace, Token: token}, m.allowHTTP, m.client)
}

func (m *Manager) tokenKey(project string) ([]byte, error) {
	return blob.DeriveKey(m.secret, "kms tokens v1 "+project)
}

func (m *Manager) sealToken(project, token string) ([]byte, error) {
	k, err := m.tokenKey(project)
	if err != nil {
		return nil, err
	}
	return blob.SealBytes(k, []byte(token))
}

func (m *Manager) openToken(project string, sealed []byte) (string, error) {
	k, err := m.tokenKey(project)
	if err != nil {
		return "", err
	}
	b, err := blob.OpenBytes(k, sealed)
	return string(b), err
}

// unwrapped returns the data key of a stored row, from the cache when the
// row is unchanged since it was cached.
func (m *Manager) unwrapped(ctx context.Context, k store.ProjectKey) ([]byte, error) {
	digest := sha256.Sum256(k.Wrapped)
	at := slot{k.ProjectID, k.Version}
	now := m.now()
	m.mu.Lock()
	c, ok := m.cache[at]
	m.mu.Unlock()
	if ok && c.wrapped == digest && now.Before(c.expires) {
		return c.dek, nil
	}
	setting, err := m.db.KeyProvider(ctx, k.ProjectID)
	if err != nil {
		return nil, err
	}
	p, err := m.providerOf(setting)
	if err != nil {
		return nil, err
	}
	dek, err := unwrapWith(ctx, p, k.ProjectID, k.Version, k.Wrapped)
	switch {
	case err != nil && p.ID() != k.KEKID:
		return nil, fmt.Errorf("%w: data key version %d was wrapped by %s, but this server's key for the project is %s", ErrUnavailable, k.Version, k.KEKID, p.ID())
	case err != nil && !errors.Is(err, ErrUnavailable):
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	case err != nil:
		return nil, err
	}
	m.put(at, digest, dek, now)
	return dek, nil
}

func (m *Manager) put(at slot, digest [32]byte, dek []byte, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for s, c := range m.cache {
		if !now.Before(c.expires) {
			delete(m.cache, s)
		}
	}
	m.cache[at] = cached{wrapped: digest, dek: dek, expires: now.Add(m.ttl)}
}

// Forget drops a project's cached data keys.
func (m *Manager) Forget(project string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for s := range m.cache {
		if s.project == project {
			delete(m.cache, s)
		}
	}
}

// dataKey returns version of the project's data key.
func (m *Manager) dataKey(ctx context.Context, project string, version int) ([]byte, error) {
	k, err := m.db.ProjectKey(ctx, project, version)
	if errors.Is(err, contract.ErrNotFound) {
		return nil, fmt.Errorf("%w (version %d)", ErrDestroyed, version)
	}
	if err != nil {
		return nil, err
	}
	return m.unwrapped(ctx, k)
}

// current returns the project's newest data key and its version, creating
// the first one under the project's provider when it has none.
func (m *Manager) current(ctx context.Context, project string) ([]byte, int, error) {
	for range 3 {
		list, err := m.db.ProjectKeys(ctx, project)
		if err != nil {
			return nil, 0, err
		}
		if n := len(list); n > 0 {
			dek, err := m.unwrapped(ctx, list[n-1])
			return dek, list[n-1].Version, err
		}
		dek, err := m.add(ctx, project, 1)
		if errors.Is(err, store.ErrKeysChanged) {
			continue // another writer created it first
		}
		return dek, 1, err
	}
	return nil, 0, store.ErrKeysChanged
}

// add creates version of a project's data key under its current provider.
func (m *Manager) add(ctx context.Context, project string, version int) ([]byte, error) {
	setting, err := m.db.KeyProvider(ctx, project)
	if err != nil {
		return nil, err
	}
	p, err := m.providerOf(setting)
	if err != nil {
		return nil, err
	}
	dek := make([]byte, dekSize)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	wrapped, err := wrapWith(ctx, p, project, version, dek)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if _, err := m.db.AddProjectKey(ctx, store.ProjectKey{ProjectID: project, Version: version, Wrapped: wrapped, KEKID: p.ID()},
		store.KeyProvider{ProjectID: project, Provider: Local, KEKID: m.local.ID()}); err != nil {
		return nil, err
	}
	return dek, nil
}

// Rotate adds a new data key version to the project: new data is sealed
// under it, and data sealed under older versions stays readable.
func (m *Manager) Rotate(ctx context.Context, project string) (int, error) {
	for range 3 {
		list, err := m.db.ProjectKeys(ctx, project)
		if err != nil {
			return 0, err
		}
		next := 1
		if n := len(list); n > 0 {
			next = list[n-1].Version + 1
		}
		_, err = m.add(ctx, project, next)
		if errors.Is(err, store.ErrKeysChanged) {
			continue
		}
		return next, err
	}
	return 0, store.ErrKeysChanged
}

func purposeKey(dek []byte, project, purpose string, version int) ([]byte, error) {
	return hkdf.Key(sha256.New, dek, nil, "openbase "+purpose+" "+project+" v"+strconv.Itoa(version), 32)
}

// objectKey is the key one object is sealed under: derived from the project's
// (or the installation's) blob key and the object's id, so an object copied
// over another id, in the same project or another, fails to open.
func objectKey(key []byte, id string) ([]byte, error) {
	if id == "" {
		return nil, errors.New("keys: an object needs an id")
	}
	return hkdf.Key(sha256.New, key, nil, "openbase object\x00"+id, 32)
}

var (
	// ErrUnsealed means an object has no encryption header: it was stored
	// before encryption at rest, or written to storage by something other
	// than OpenBase. It is served only with OPENBASE_ALLOW_UNSEALED_BLOBS.
	ErrUnsealed = errors.New("the stored object is not encrypted; OPENBASE_ALLOW_UNSEALED_BLOBS=true serves objects stored before encryption at rest")
	// ErrOtherProject means an object was sealed for another project than
	// the one reading it.
	ErrOtherProject = errors.New("the stored object belongs to another project")
)

// Sealed objects start with a header naming how they were sealed:
//
//	"OBK1" | uint32 version | uint8 n | n bytes project ID | blob.Seal stream
//
// under a key derived from that version of the project's data key and the
// object's id, or "OBI1" | blob.Seal stream under a key derived from the
// installation's blob key and the object's id, for an object written outside
// any project. The project and the id are bound into the key, so an altered
// header, or an object copied over another id, fails authentication. Objects
// without either header are refused unless Options.AllowUnsealed is set.
const (
	projectMagic      = "OBK1"
	installationMagic = "OBI1"
	blobPurpose       = "blobs"
	maxProjectID      = 255
)

// Seal returns the sealed form of src, stored as object id, under the
// project's newest data key.
func (m *Manager) Seal(ctx context.Context, project, id string, src io.Reader) (io.Reader, error) {
	if project == "" || len(project) > maxProjectID {
		return nil, fmt.Errorf("keys: invalid project ID %q", project)
	}
	dek, version, err := m.current(ctx, project)
	if err != nil {
		return nil, err
	}
	key, err := purposeKey(dek, project, blobPurpose, version)
	if err != nil {
		return nil, err
	}
	if key, err = objectKey(key, id); err != nil {
		return nil, err
	}
	sealed, err := blob.Seal(key, src)
	if err != nil {
		return nil, err
	}
	head := make([]byte, 9, 9+len(project))
	copy(head, projectMagic)
	binary.BigEndian.PutUint32(head[4:], uint32(version)) // #nosec G115 -- versions are positive int32 in the database
	head[8] = byte(len(project))                          // #nosec G115 -- checked above: at most maxProjectID (< 256) bytes
	head = append(head, project...)
	return io.MultiReader(bytes.NewReader(head), sealed), nil
}

func (m *Manager) installationKey() ([]byte, error) {
	return blob.DeriveKey(m.secret, "blobs v1")
}

// sealInstallation seals object id, which belongs to no project.
func (m *Manager) sealInstallation(id string, src io.Reader) (io.Reader, error) {
	key, err := m.installationKey()
	if err != nil {
		return nil, err
	}
	if key, err = objectKey(key, id); err != nil {
		return nil, err
	}
	sealed, err := blob.Seal(key, src)
	if err != nil {
		return nil, err
	}
	return io.MultiReader(strings.NewReader(installationMagic), sealed), nil
}

// Header is what a sealed object's header says about it.
type Header struct {
	// Project and Version name the data key; Project is "" for an object
	// sealed with the installation key or stored before encryption.
	Project string
	Version int
	// Sealed is false for an object stored before encryption at rest.
	Sealed bool
}

// readHeader reads an object's header. It returns the bytes it read that
// belong to the object itself, for an object with no header.
func readHeader(src *bufio.Reader) (Header, error) {
	magic, err := src.Peek(4)
	if err != nil {
		return Header{}, nil // shorter than any header: stored before encryption
	}
	switch string(magic) {
	case installationMagic:
		_, _ = src.Discard(4)
		return Header{Sealed: true}, nil
	case projectMagic:
		head := make([]byte, 9)
		if _, err := io.ReadFull(src, head); err != nil {
			return Header{}, blob.ErrSealed
		}
		v := binary.BigEndian.Uint32(head[4:8])
		project := make([]byte, head[8])
		if _, err := io.ReadFull(src, project); err != nil || v == 0 || v > 1<<31-1 || len(project) == 0 {
			return Header{}, blob.ErrSealed
		}
		return Header{Project: string(project), Version: int(v), Sealed: true}, nil
	}
	return Header{}, nil
}

// Open returns the plaintext of object id, which Seal or sealInstallation
// wrote. When ctx acts for a project (ForProject), an object sealed for
// another project is refused with ErrOtherProject. An object with no header
// is refused with ErrUnsealed, or served as it is, and logged, with
// Options.AllowUnsealed.
func (m *Manager) Open(ctx context.Context, id string, src io.Reader) (io.Reader, Header, error) {
	r := bufio.NewReaderSize(src, 512)
	h, err := readHeader(r)
	switch {
	case err != nil:
		return nil, h, err
	case !h.Sealed:
		if !m.unsealed {
			return nil, h, ErrUnsealed
		}
		slog.Warn("served a stored object that is not encrypted", "object", id, "project", ProjectOf(ctx))
		return r, h, nil
	case h.Project != "" && ProjectOf(ctx) != "" && h.Project != ProjectOf(ctx):
		return nil, h, ErrOtherProject
	case h.Project == "":
		key, err := m.installationKey()
		if err != nil {
			return nil, h, err
		}
		if key, err = objectKey(key, id); err != nil {
			return nil, h, err
		}
		plain, err := blob.Open(key, r)
		return plain, h, err
	}
	dek, err := m.dataKey(ctx, h.Project, h.Version)
	if err != nil {
		return nil, h, err
	}
	key, err := purposeKey(dek, h.Project, blobPurpose, h.Version)
	if err != nil {
		return nil, h, err
	}
	if key, err = objectKey(key, id); err != nil {
		return nil, h, err
	}
	plain, err := blob.Open(key, r)
	return plain, h, err
}

// WriteKey checks the project's newest data key can be used for new data,
// creating the first one if needed.
func (m *Manager) WriteKey(ctx context.Context, project string) error {
	_, _, err := m.current(ctx, project)
	return err
}
