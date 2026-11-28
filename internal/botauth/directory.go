// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package botauth

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/afterfault/openbase/internal/secret"
)

// DirectoryKey is one key a directory publishes and signs with. Nbf and
// Exp, when non-zero, are listed with the key.
type DirectoryKey struct {
	Key      secret.Value[ed25519.PrivateKey]
	Nbf, Exp int64
}

// DirectoryHeaders are the response header values of a signed directory.
type DirectoryHeaders struct {
	ContentDigest, SignatureInput, Signature string
}

// MaxDirectoryKeys is the most keys one directory lists; verifiers refuse
// larger ones.
const MaxDirectoryKeys = 100

// Directory renders a key directory (a JWK Set) and signs it once with each
// key, as draft-ietf-webbotauth-httpsig-protocol-01 appendix B.1 describes:
// each signature covers the @authority of the request that fetched the
// directory (with req) and the body's Content-Digest, and is valid from
// created to expires. Signatures are labelled binding0, binding1 and so on.
func Directory(keys []DirectoryKey, authority string, created, expires int64) ([]byte, DirectoryHeaders, error) {
	return directory(keys, authority, created, expires, func(i int) string { return "binding" + strconv.Itoa(i) })
}

func directory(keys []DirectoryKey, authority string, created, expires int64, label func(int) string) ([]byte, DirectoryHeaders, error) {
	var h DirectoryHeaders
	if len(keys) > MaxDirectoryKeys {
		return nil, h, errors.New("too many directory keys")
	}
	if expires <= created {
		return nil, h, errors.New("expires must be after created")
	}
	set := struct {
		Keys []JWK `json:"keys"`
	}{Keys: make([]JWK, 0, len(keys))}
	for _, k := range keys {
		j := PublicJWK(k.Key.Reveal().Public().(ed25519.PublicKey))
		j.Nbf, j.Exp = k.Nbf, k.Exp
		set.Keys = append(set.Keys, j)
	}
	body, err := json.Marshal(set)
	if err != nil {
		return nil, h, err
	}
	sum := sha256.Sum256(body)
	h.ContentDigest = "sha-256=" + sfBytes(sum[:])
	inputs, sigs := make([]string, 0, len(keys)), make([]string, 0, len(keys))
	for i, k := range keys {
		in := input{
			components: []component{{name: "@authority", req: true}, {name: "content-digest"}},
			params:     []param{{"created", created}, {"expires", expires}, {"keyid", set.Keys[i].Kid}, {"tag", DirectoryTag}},
		}
		base, list, err := signatureBase(in, []string{authority, h.ContentDigest})
		if err != nil {
			return nil, h, err
		}
		inputs = append(inputs, label(i)+"="+list)
		sigs = append(sigs, label(i)+"="+sfBytes(ed25519.Sign(k.Key.Reveal(), []byte(base))))
	}
	h.SignatureInput, h.Signature = strings.Join(inputs, ", "), strings.Join(sigs, ", ")
	return body, h, nil
}
