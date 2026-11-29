// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package verify

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
)

// SignatureFile holds manifest.json's signature, when the run signed it.
const SignatureFile = "manifest.sig.json"

// Signature is a signature over manifest.json's exact bytes. The manifest
// holds every other file's SHA-256, so it covers the whole proof.
type Signature struct {
	Alg   string `json:"alg"`
	KeyID string `json:"keyId,omitempty"`
	// Sig is the signature, base64.
	Sig string `json:"sig"`
}

// Signer signs a proof's manifest.
type Signer interface {
	Sign(ctx context.Context, manifest []byte) (Signature, error)
}

// Verifier checks a manifest's signature.
type Verifier interface {
	Verify(manifest []byte, sig Signature) error
}

// Ed25519Signer signs with an Ed25519 key.
type Ed25519Signer struct {
	Key   ed25519.PrivateKey
	KeyID string
}

// Sign implements Signer.
func (s Ed25519Signer) Sign(_ context.Context, manifest []byte) (Signature, error) {
	if len(s.Key) != ed25519.PrivateKeySize {
		return Signature{}, errors.New("the signing key is not an Ed25519 private key")
	}
	return Signature{Alg: "ed25519", KeyID: s.KeyID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(s.Key, manifest))}, nil
}

// Ed25519Verifier checks Ed25519 signatures.
type Ed25519Verifier struct{ Key ed25519.PublicKey }

// Verify implements Verifier.
func (v Ed25519Verifier) Verify(manifest []byte, sig Signature) error {
	if sig.Alg != "ed25519" {
		return fmt.Errorf("the manifest is signed with %q, not ed25519", sig.Alg)
	}
	b, err := base64.StdEncoding.DecodeString(sig.Sig)
	if err != nil || len(v.Key) != ed25519.PublicKeySize || !ed25519.Verify(v.Key, manifest, b) {
		return errors.New("the manifest's signature does not match")
	}
	return nil
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// digests is the SHA-256 of every staged file but the manifest and its
// signature.
func (st *staging) digests() map[string]string {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make(map[string]string, len(st.files))
	for name, b := range st.files {
		if name != "manifest.json" && name != SignatureFile {
			out[name] = digest(b)
		}
	}
	return out
}

// sign signs the staged manifest.json into manifest.sig.json.
func (st *staging) sign(ctx context.Context, s Signer) error {
	st.mu.Lock()
	m, ok := st.files["manifest.json"]
	st.mu.Unlock()
	if !ok {
		return errors.New("there is no manifest to sign")
	}
	sig, err := s.Sign(ctx, m)
	if err != nil {
		return fmt.Errorf("signing the manifest: %w", err)
	}
	b, err := json.MarshalIndent(sig, "", "  ")
	if err != nil {
		return err
	}
	return st.write(SignatureFile, append(b, '\n'))
}

// ErrTampered is returned by CheckProof when a proof folder does not match
// its manifest.
var ErrTampered = errors.New("the proof does not match its manifest")

// ProofCheck is what CheckProof found.
type ProofCheck struct {
	Files int `json:"files"`
	// Signed is true when the folder has a signature; SignatureChecked when
	// a verifier checked it.
	Signed           bool `json:"signed"`
	SignatureChecked bool `json:"signatureChecked"`
}

// CheckProof checks a proof folder against its manifest: every file's
// SHA-256, no file missing or added, no links, and, with a verifier, the
// manifest's signature. A failure wraps ErrTampered.
func CheckProof(dir string, v Verifier) (*ProofCheck, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	read := func(name string) ([]byte, error) {
		f, err := root.Open(name)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(io.LimitReader(f, maxProofFile+1))
		if err == nil && len(b) > maxProofFile {
			err = fmt.Errorf("%s is over %d MB", name, maxProofFile>>20)
		}
		return b, err
	}
	raw, err := read("manifest.json")
	if err != nil {
		return nil, fmt.Errorf("%w: manifest.json: %w", ErrTampered, err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%w: manifest.json is not a manifest", ErrTampered)
	}
	if len(m.Digests) == 0 {
		return nil, fmt.Errorf("%w: the manifest lists no digests (it was made before openbase verify recorded them)", ErrTampered)
	}
	var problems []string
	found := map[string]bool{}
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			problems = append(problems, p+" is not a regular file")
			return nil
		}
		if p == "manifest.json" || p == SignatureFile {
			return nil
		}
		found[p] = true
		want, ok := m.Digests[p]
		if !ok {
			problems = append(problems, p+" is not in the manifest")
			return nil
		}
		b, err := read(p)
		if err != nil {
			return err
		}
		if digest(b) != want {
			problems = append(problems, p+" was changed")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(m.Digests)) {
		if !found[name] {
			problems = append(problems, name+" is missing")
		}
	}
	out := &ProofCheck{Files: len(found)}
	sigRaw, serr := read(SignatureFile)
	out.Signed = serr == nil
	if m.Signed != "" && !out.Signed {
		problems = append(problems, "the manifest says it is signed, but "+SignatureFile+" is missing")
	}
	if v != nil {
		var sig Signature
		switch {
		case !out.Signed:
			problems = append(problems, "the proof is not signed")
		case json.Unmarshal(sigRaw, &sig) != nil:
			problems = append(problems, SignatureFile+" is not a signature")
		default:
			if err := v.Verify(raw, sig); err != nil {
				problems = append(problems, err.Error())
			} else {
				out.SignatureChecked = true
			}
		}
	}
	if len(problems) > 0 {
		if len(problems) > 20 {
			problems = append(problems[:20], fmt.Sprintf("and %d more", len(problems)-20))
		}
		return out, fmt.Errorf("%w: %s", ErrTampered, strings.Join(problems, "; "))
	}
	return out, nil
}
