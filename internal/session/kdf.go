package session

// P31-06 — the key-derivation seam, and why the default implementation is not
// crypto/hkdf.
//
// P31-03 §4.2 specifies HKDF-SHA256 for the L2 key schedule. The pinned
// toolchain cannot compile crypto/hkdf: `make build`/`make vet` run
// GOCMD=/opt/data/go/bin/go1.23.12 (Makefile:3), whose stdlib
// (/opt/data/sdk/go1.23.12/src/crypto) has no hkdf directory. Reaching for
// crypto/hkdf here would either fail the pinned build or force a go.mod floor
// bump — and P31-05 measured that the floor bump is not a local act: with
// GOTOOLCHAIN=auto the pinned binary silently resolves to go1.24.0 once go.mod
// says `go 1.24`, so the toolchain moves as a side effect. That atomic move is
// P31-10's, not this unit's.
//
// So the KDF is a seam: this package derives every key through the KDF
// interface below and never imports crypto/hkdf. The shipped default is
// RFC 5869 HKDF-SHA256 built from crypto/hmac, asserted against the RFC's own
// test vectors in p3106_kdf_test.go (TC1 and TC3, byte for byte) so the
// hand-rolled construction is measured, not assumed. When P31-10 bumps the
// floor and the GOCMD pin together, a crypto/hkdf-backed KDF is injected at
// DeriveKeys and nothing else in this package changes.

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
)

var (
	// ErrKDFInput reports key material the KDF cannot legally consume:
	// empty input keying material, a PRK shorter than the hash size, or a
	// requested output length outside RFC 5869's bound.
	ErrKDFInput = errors.New("session: kdf input invalid")
)

// KDF is the HKDF-shaped seam. Extract turns (secret, salt) into a
// pseudorandom key; Expand turns a PRK plus context info into L key bytes.
//
// A crypto/hkdf-backed implementation satisfies this shape in ~15 lines
// (hkdf.Key/hkdf.Extract/hkdf.Expand with sha256.New); nothing in this package
// needs to change to accept it. Implementations must be safe for concurrent
// use.
type KDF interface {
	// Name identifies the implementation in audit output and in Keys.KDFName.
	Name() string
	// Extract returns a 32-byte PRK from the input keying material and salt.
	// An empty salt is legal and means the all-zero salt (RFC 5869 §2.2).
	Extract(secret, salt []byte) ([]byte, error)
	// Expand returns length bytes derived from prk and info. length must be
	// in [1, 255*32].
	Expand(prk, info []byte, length int) ([]byte, error)
}

// hmacKDF is RFC 5869 HKDF-SHA256 over crypto/hmac. Stdlib only; available on
// the pinned go1.23.12 toolchain.
type hmacKDF struct{}

// Name implements KDF.
func (hmacKDF) Name() string { return "hmac-sha256/rfc5869" }

// Extract implements KDF (RFC 5869 §2.2).
func (hmacKDF) Extract(secret, salt []byte) ([]byte, error) {
	if len(secret) == 0 {
		return nil, fmt.Errorf("%w: empty input keying material", ErrKDFInput)
	}
	if len(salt) == 0 {
		// RFC 5869: "if not provided, it is set to a string of HashLen zeros".
		salt = make([]byte, sha256.Size)
	}
	m := hmac.New(sha256.New, salt)
	m.Write(secret)
	return m.Sum(nil), nil
}

// Expand implements KDF (RFC 5869 §2.3). The loop bound is the RFC's own
// limit: at most 255 blocks of HashLen bytes.
func (hmacKDF) Expand(prk, info []byte, length int) ([]byte, error) {
	if len(prk) < sha256.Size {
		return nil, fmt.Errorf("%w: prk is %d bytes, want at least %d",
			ErrKDFInput, len(prk), sha256.Size)
	}
	if length <= 0 || length > 255*sha256.Size {
		return nil, fmt.Errorf("%w: requested length %d outside [1,%d]",
			ErrKDFInput, length, 255*sha256.Size)
	}
	out := make([]byte, 0, length+sha256.Size)
	var block []byte
	for i := byte(1); len(out) < length; i++ {
		m := hmac.New(sha256.New, prk)
		m.Write(block)
		m.Write(info)
		m.Write([]byte{i})
		block = m.Sum(nil)
		out = append(out, block...)
	}
	return out[:length], nil
}

// DefaultKDF returns the KDF this unit ships: RFC 5869 HKDF-SHA256 over
// crypto/hmac. It exists so callers never have to handle a nil KDF, and so the
// P31-10 swap is an explicit injection rather than a silent default change.
func DefaultKDF() KDF { return hmacKDF{} }
