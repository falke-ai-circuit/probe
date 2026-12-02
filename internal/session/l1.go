package session

// P31-12 — the L1 (server ↔ server) key schedule and frame vocabulary.
//
// P31-03 §5.1 specifies the L1 exchange as a separate layer from L2: its own
// domain separator, its own transcript field order, and — the part that makes
// it different in kind — the peer password K4 fed into the KDF as the token
// bind:
//
//	tk    = HKDF-Expand(HKDF-Extract("probe/l1/v1", K4), "token-bind", 32)
//	prk   = HKDF-Extract(salt = tk ‖ nonce_A ‖ nonce_B,
//	                     ikm  = X25519(eph_priv, eph_peer))
//	k_a2b = HKDF-Expand(prk, "probe/l1/v2 a2b" ‖ T₁, 32)
//	k_b2a = HKDF-Expand(prk, "probe/l1/v2 b2a" ‖ T₁, 32)
//
// Why this file exists at all, and why it lives in session rather than in the
// two packages that speak it: BOTH ends derive the same bytes from the same
// inputs, so two independent transcript builders is a drift bug waiting for a
// field to be added on one side. There is one builder, one token-bind, one key
// schedule, and the server and the relay call the same functions. This is also
// why the frame structs live here: a JSON key spelled differently on one side
// would fail every handshake with no diagnosable cause.
//
// Deviation from §5.1, stated rather than hidden (the same one P31-06 made for
// L2): T₁ is written with u16 length prefixes on the variable-length fields
// (from_id, to_id, token_fp). A bare concatenation of variable-length strings is
// ambiguous — ("ab","c") and ("a","bc") hash the same — and this transcript is a
// signature input, so an ambiguity there is a signature that two handshakes
// share. Domain tag, field ORDER and the fixed 32-byte fields are unchanged.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

const (
	// L1Domain is §5.1's domain separator, first bytes of T₁. Note the /v2:
	// the L1 transcript is versioned independently of the L2 one.
	L1Domain = "probe/l1/v2"
	// L1TokenBindDomain is the Extract salt §5.1 line 225 names for the
	// token bind. It is a STRING used as salt, not key material: the secret
	// is K4.
	L1TokenBindDomain = "probe/l1/v1"
	// L1TokenBindInfo is the Expand info for tk.
	L1TokenBindInfo = "token-bind"
	// L1KeyLen is the width of tk and of each direction key.
	L1KeyLen = 32

	// L1Version is the value advertised in X-PROBE-Sec / ?sec= and carried as
	// `v` in every handshake frame. A peer that answers with a different v is
	// refused: nothing in this release can negotiate anything else, and
	// pretending to is how a downgrade becomes invisible.
	L1Version = 2
)

var (
	// ErrL1Field reports a handshake value that cannot form T₁: an empty or
	// oversized id, or a fixed-width field of the wrong length. Fail closed;
	// there is no lenient encoding.
	ErrL1Field = errors.New("session: l1 transcript field invalid")
	// ErrL1Unbuilt reports use of a zero-value L1Transcript.
	ErrL1Unbuilt = errors.New("session: l1 transcript was never built")
)

// TokenBind derives tk from the peer password K4 (§5.1 line 225).
//
//	k4bytes -> Extract(salt = "probe/l1/v1") -> prk -> Expand("token-bind", 32)
//
// K4 is the credential the peer link already authenticates with, unsealed from
// `servers.json` → `default_peers[...].token_sealed` on the dialing side and
// carried as the Bearer credential the listener already validated on the
// accepting side. This function does not choose where that secret comes from;
// it never touches disk and it never returns anything derived from a value that
// was on the wire in plaintext.
//
// An empty K4 is a refusal, not a zero-length salt: a token bind over nothing
// is a key any peer can derive.
func TokenBind(k KDF, k4 []byte) ([]byte, error) {
	if k == nil {
		return nil, fmt.Errorf("%w: nil kdf", ErrKDFInput)
	}
	if len(k4) == 0 {
		return nil, fmt.Errorf("%w: K4 (peer password) is empty; the token bind has no secret", ErrKDFInput)
	}
	prk, err := k.Extract(k4, []byte(L1TokenBindDomain))
	if err != nil {
		return nil, fmt.Errorf("token-bind extract: %w", err)
	}
	tk, err := k.Expand(prk, []byte(L1TokenBindInfo), L1KeyLen)
	if err != nil {
		return nil, fmt.Errorf("token-bind expand: %w", err)
	}
	return tk, nil
}

// L1TranscriptInput is the nine values §5.1 hashes into T₁.
type L1TranscriptInput struct {
	// FromID is the dialing server's unique id (servers.json local.id).
	FromID string
	// ToID is the id the dialer believes it is reaching. The listener refuses
	// the handshake when this is not its own id: that is the check that
	// catches a MITM redirecting A to C.
	ToID string
	// FromPub is A's identity public key (K1_A.pub), 32 bytes.
	FromPub []byte
	// ToPub is B's identity public key (K1_B.pub), 32 bytes.
	ToPub []byte
	// EphA / EphB are the X25519 ephemerals, 32 bytes each.
	EphA []byte
	EphB []byte
	// NonceA / NonceB are the handshake nonces, 32 bytes each.
	NonceA []byte
	NonceB []byte
	// TokenFP is the fingerprint of K4 — a public value, bound into the
	// transcript so a link negotiated under one credential cannot be
	// replayed under another.
	TokenFP string
}

// L1Transcript is T₁: built once, immutable, and unusable in its zero value.
type L1Transcript struct {
	sum   [sha256.Size]byte
	built bool
}

// Built reports whether the transcript was derived.
func (t L1Transcript) Built() bool { return t.built }

// Sum returns the 32-byte digest (a copy's slice; callers must not mutate it —
// it is returned as a fresh slice below so they cannot).
func (t L1Transcript) Sum() []byte {
	out := make([]byte, sha256.Size)
	copy(out, t.sum[:])
	return out
}

// Hex renders T₁ for a log line or an audit row.
func (t L1Transcript) Hex() string { return hex.EncodeToString(t.sum[:]) }

// BuildL1Transcript validates the nine values and derives T₁.
func BuildL1Transcript(in L1TranscriptInput) (L1Transcript, error) {
	var t L1Transcript
	h := sha256.New()
	h.Write([]byte(L1Domain))
	for _, f := range []struct {
		name  string
		value string
	}{
		{"from_id", in.FromID},
		{"to_id", in.ToID},
	} {
		if f.value == "" {
			return t, fmt.Errorf("%w: %s is empty", ErrL1Field, f.name)
		}
		if len(f.value) > idMaxLen {
			return t, fmt.Errorf("%w: %s is %d bytes, max %d", ErrL1Field, f.name, len(f.value), idMaxLen)
		}
		var prefix [2]byte
		binary.BigEndian.PutUint16(prefix[:], uint16(len(f.value)))
		h.Write(prefix[:])
		h.Write([]byte(f.value))
	}
	for _, f := range []struct {
		name  string
		value []byte
	}{
		{"from_pub", in.FromPub},
		{"to_pub", in.ToPub},
		{"eph_a", in.EphA},
		{"eph_b", in.EphB},
		{"nonce_a", in.NonceA},
		{"nonce_b", in.NonceB},
	} {
		if len(f.value) != handshakeValueLen {
			return t, fmt.Errorf("%w: %s is %d bytes, want %d", ErrL1Field, f.name, len(f.value), handshakeValueLen)
		}
		h.Write(f.value)
	}
	// token_fp is the one trailing variable-length field. Its absence is a
	// refusal: §5.1 binds the credential into the transcript, and an empty
	// string would silently bind "no credential".
	if in.TokenFP == "" {
		return t, fmt.Errorf("%w: token_fp is empty", ErrL1Field)
	}
	if len(in.TokenFP) > idMaxLen {
		return t, fmt.Errorf("%w: token_fp is %d bytes, max %d", ErrL1Field, len(in.TokenFP), idMaxLen)
	}
	var prefix [2]byte
	binary.BigEndian.PutUint16(prefix[:], uint16(len(in.TokenFP)))
	h.Write(prefix[:])
	h.Write([]byte(in.TokenFP))

	copy(t.sum[:], h.Sum(nil))
	t.built = true
	return t, nil
}

// DeriveL1Keys builds the two direction keys from the ECDH secret and T₁.
//
// salt is tk ‖ nonce_A ‖ nonce_B, assembled by the caller because the two roles
// hold the nonces in different variables but the same ORDER is what matters.
// The mapping onto Keys is fixed and documented: DirectionKey(DirC2S) is
// k_a2b (dialer → listener) and DirectionKey(DirS2C) is k_b2a. Reusing the Keys
// type rather than inventing a second one means the AEAD helpers
// (SealHello/OpenHello) work on L1 keys without a parallel implementation.
func DeriveL1Keys(k KDF, shared, salt []byte, t L1Transcript) (*Keys, error) {
	if k == nil {
		return nil, fmt.Errorf("%w: nil kdf", ErrKDFInput)
	}
	if len(shared) == 0 {
		return nil, fmt.Errorf("%w: empty ecdh secret", ErrKDFInput)
	}
	if len(salt) == 0 {
		return nil, fmt.Errorf("%w: empty salt (tk ‖ nonce_A ‖ nonce_B)", ErrKDFInput)
	}
	if !t.Built() {
		return nil, ErrL1Unbuilt
	}
	prk, err := k.Extract(shared, salt)
	if err != nil {
		return nil, fmt.Errorf("derive prk: %w", err)
	}
	sum := t.Sum()
	a2b, err := k.Expand(prk, append([]byte(L1Domain+" a2b"), sum...), L1KeyLen)
	if err != nil {
		return nil, fmt.Errorf("derive k_a2b: %w", err)
	}
	b2a, err := k.Expand(prk, append([]byte(L1Domain+" b2a"), sum...), L1KeyLen)
	if err != nil {
		return nil, fmt.Errorf("derive k_b2a: %w", err)
	}
	return &Keys{kdfName: k.Name(), c2s: a2b, s2c: b2a}, nil
}

// ---------------------------------------------------------------------------
// Frame vocabulary (§5.1 steps 1-4)
// ---------------------------------------------------------------------------
//
// These ride control channel 0 inside the existing relay framing
// (magic|chanID|json), exactly as relay_register does, so no framing change is
// needed and a peer that does not understand them never sees one.

// L1Frame types, in exchange order.
const (
	L1FrameHello  = "peer_sec_hello"
	L1FrameAccept = "peer_sec_accept"
	L1FrameFinish = "peer_sec_finish"
	L1FrameReady  = "peer_sec_ready"
)

// L1Hello is A→B step 1. IdentityPub is the key A PRESENTS; B checks it against
// the pin before any signature is used.
type L1Hello struct {
	Type        string `json:"type"`
	V           int    `json:"v"`
	FromID      string `json:"from_id"`
	ToID        string `json:"to_id"`
	Eph         string `json:"eph"`
	Nonce       string `json:"nonce"`
	IdentityPub string `json:"identity_pub"`
	TokenFP     string `json:"token_fp"`
}

// L1Accept is B→A step 2.
type L1Accept struct {
	Type        string `json:"type"`
	V           int    `json:"v"`
	FromID      string `json:"from_id"`
	Eph         string `json:"eph"`
	Nonce       string `json:"nonce"`
	IdentityPub string `json:"identity_pub"`
	TokenFP     string `json:"token_fp"`
}

// L1Finish is A→B step 3: A's signature over T₁.
type L1Finish struct {
	Type string `json:"type"`
	Sig  string `json:"sig"`
}

// L1Ready is B→A step 4: B's signature over T₁.
type L1Ready struct {
	Type string `json:"type"`
	Sig  string `json:"sig"`
}

// ---------------------------------------------------------------------------
// Signature helpers over T₁
// ---------------------------------------------------------------------------
//
// The L2 helpers in identity.go are typed on Transcript (the L2 digest). T₁ is
// a different type on purpose — a signature over one transcript must never be
// accepted for the other, and Go's type system is the cheapest place to make
// that impossible rather than to remember it.

// SignL1 signs T₁ with this identity's private key. §5.1 step 3/4: each side
// signs the same digest, so a verifier that re-derives T₁ can check it.
func (i Identity) SignL1(t L1Transcript) ([]byte, error) {
	if len(i.Priv) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%w: private key is %d bytes", ErrNilKey, len(i.Priv))
	}
	if !t.Built() {
		return nil, ErrL1Unbuilt
	}
	return ed25519.Sign(i.Priv, t.sum[:]), nil
}

// VerifyL1Signature checks sig over T₁ with pub. pub is the PINNED key on the
// verifying side — never a key the peer merely presented, which would make the
// pin decorative (P31-06's rule, restated for L1).
func VerifyL1Signature(pub []byte, t L1Transcript, sig []byte) error {
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: public key is %d bytes, want %d", ErrNilKey, len(pub), ed25519.PublicKeySize)
	}
	if !t.Built() {
		return ErrL1Unbuilt
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), t.sum[:], sig) {
		return ErrTranscriptSignature
	}
	return nil
}

// PeerFingerprint is the operator-comparable value a pin stores: sha256 over the
// public key, hex. It is the SAME function Identity.Fingerprint uses, exposed
// for the path that holds raw bytes before it holds an Identity — the listener
// receives `identity_pub` on the wire and must compare it to a stored string
// without minting an Identity it has no private half for.
func PeerFingerprint(pub []byte) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}
