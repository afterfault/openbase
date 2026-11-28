// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package blob

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
)

// Sealed streams encrypt large objects at rest with AES-256-GCM in 64 KiB
// records, so neither side holds a whole browser profile in memory. Each record
// is "uint32 length | sealed bytes". The high bit of the length marks the final
// record and is bound into the record's additional data, so truncating or
// extending a stream fails authentication.
const (
	sealMagic   = "OBS1"
	sealRecord  = 64 << 10
	sealFinal   = 1 << 31
	sealPrefixN = 8
)

// ErrSealed reports a stream that is corrupt, truncated or under another key.
var ErrSealed = errors.New("sealed object is corrupt or was written with another key")

// DeriveKey derives a 32-byte key for one purpose from the installation secret.
func DeriveKey(secret, purpose string) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(secret), nil, "openbase "+purpose, 32)
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(prefix []byte, counter uint32) []byte {
	n := make([]byte, 12)
	copy(n, prefix)
	binary.BigEndian.PutUint32(n[8:], counter)
	return n
}

func additional(final bool) []byte {
	if final {
		return []byte{1}
	}
	return []byte{0}
}

// Seal returns a reader of the encrypted form of src.
func Seal(key []byte, src io.Reader) (io.Reader, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	s := &sealer{aead: aead, src: src, prefix: make([]byte, sealPrefixN)}
	if _, err := rand.Read(s.prefix); err != nil {
		return nil, err
	}
	return s, nil
}

type sealer struct {
	aead          cipher.AEAD
	src           io.Reader
	prefix        []byte
	counter       uint32
	out, cur      []byte
	curEnd        bool
	started, done bool
	err           error
}

func (s *sealer) chunk() ([]byte, bool) {
	b := make([]byte, sealRecord)
	n, err := io.ReadFull(s.src, b)
	switch {
	case err == nil:
		return b, false
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return b[:n], true
	default:
		s.err = err
		return nil, true
	}
}

func (s *sealer) fill() {
	if !s.started {
		s.started = true
		s.out = append([]byte(sealMagic), s.prefix...)
		s.cur, s.curEnd = s.chunk()
		return
	}
	final := s.curEnd
	var next []byte
	var nextEnd bool
	if !final {
		next, nextEnd = s.chunk()
		if s.err != nil {
			return
		}
		final = len(next) == 0 && nextEnd
	}
	header := uint32(len(s.cur)) // #nosec G115 -- at most sealRecord
	if final {
		header |= sealFinal
	}
	s.out = binary.BigEndian.AppendUint32(nil, header)
	s.out = s.aead.Seal(s.out, nonce(s.prefix, s.counter), s.cur, additional(final))
	s.counter++
	s.cur, s.curEnd = next, nextEnd
	s.done = final
}

func (s *sealer) Read(p []byte) (int, error) {
	for len(s.out) == 0 {
		if s.err != nil {
			return 0, s.err
		}
		if s.done {
			return 0, io.EOF
		}
		s.fill()
	}
	n := copy(p, s.out)
	s.out = s.out[n:]
	return n, nil
}

// Open returns a reader of the plaintext of a sealed stream. Reads fail with
// ErrSealed if the stream was altered, truncated or written with another key.
func Open(key []byte, src io.Reader) (io.Reader, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	head := make([]byte, len(sealMagic)+sealPrefixN)
	if _, err := io.ReadFull(src, head); err != nil || string(head[:len(sealMagic)]) != sealMagic {
		return nil, ErrSealed
	}
	return &opener{aead: aead, src: src, prefix: head[len(sealMagic):]}, nil
}

type opener struct {
	aead    cipher.AEAD
	src     io.Reader
	prefix  []byte
	counter uint32
	out     []byte
	done    bool
}

func (o *opener) Read(p []byte) (int, error) {
	for len(o.out) == 0 {
		if o.done {
			var probe [1]byte
			if n, _ := o.src.Read(probe[:]); n > 0 {
				return 0, ErrSealed
			}
			return 0, io.EOF
		}
		var h [4]byte
		if _, err := io.ReadFull(o.src, h[:]); err != nil {
			return 0, ErrSealed
		}
		header := binary.BigEndian.Uint32(h[:])
		final := header&sealFinal != 0
		size := int(header &^ sealFinal)
		if size > sealRecord {
			return 0, ErrSealed
		}
		sealed := make([]byte, size+o.aead.Overhead())
		if _, err := io.ReadFull(o.src, sealed); err != nil {
			return 0, ErrSealed
		}
		plain, err := o.aead.Open(sealed[:0], nonce(o.prefix, o.counter), sealed, additional(final))
		if err != nil {
			return 0, ErrSealed
		}
		o.counter++
		o.out, o.done = plain, final
	}
	n := copy(p, o.out)
	o.out = o.out[n:]
	return n, nil
}
