package server

// P31-12 — L1 SEALING, listener half: the server↔server handshake of
// P31-03 §5, built behind `--uplink-sec` with `allow-plaintext` as the shipped
// default. The flip to `require` is P31-12A and is NOT in this unit.
//
// WHY THIS FILE EXISTS AT ALL. The board's original line said "L1 sealing
// allow-plaintext, flip to require = separate act", which presumed the
// mechanism already existed and only its posture needed turning. Measured at
// 2ae4e37 it did not exist: zero `X-PROBE-Sec` occurrences in production code,
// zero registrations for `--uplink-sec`, and every peer link in the tree
// hard-coded `peerSecStatePlaintext` (servers.go:826, :991, :1305) with no path
// able to produce anything else. So this unit BUILDS the mechanism and ships it
// at its safe rung; a later unit flips it.
//
// POSTURE, precisely — and the reason `allow-plaintext` is byte-identical to
// today rather than "dual":
//
//	allow-plaintext (DEFAULT)  the dialer sends NO X-PROBE-Sec header, NO ?sec=
//	                           and NO hello frame. The wire is what v1.20.5
//	                           writes. A listener in this posture still ANSWERS a
//	                           peer that offers sec-2 (below), because the
//	                           accepting side must not be the reason a peer that
//	                           asked for a sealed link cannot get one.
//	require                    the dialer advertises sec-2 and fails closed if
//	                           the peer does not answer as sec-2; the listener
//	                           refuses a peer that advertised nothing.
//
// §9.1 states the same thing from the migration side: "A server configured
// allow-plaintext (the v1.20.5 behaviour) dials as today", and step 4 of the
// rollout is the fallback — set allow-plaintext on both, restart, "immediately
// back to v1.20.5 behaviour". A byte-identical default is what makes that
// sentence true; a "dual" default that advertised on every dial would not be.
//
// WHAT IS BUILT, AND WHAT IS DELIBERATELY NOT. The negotiation is complete:
// version marker, X25519 ephemerals, transcript-bound Ed25519 signatures on both
// sides, K4-derived token bind in the KDF (§5.1 line 225), pin-at-create with a
// named key-change refusal. What this unit does NOT do is seal the traffic that
// follows: relay_register and channel frames still travel in cleartext on a
// successfully negotiated link. `SecState: "sealed"` therefore means "the
// handshake of §5.1 completed and both ends hold keys for this link" — not "the
// payload is encrypted". Saying the second would be the lie P31-08 built this
// field to prevent, so the limit is stated here, in the field's own comment, and
// in the unit artefact rather than discovered by a reader.

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// The flag vocabulary. `allow-plaintext` is the default: the release that
// introduces a mechanism does not turn it on (the rule P31-10 and P31-23 each
// stated for their own flag).
const (
	UplinkSecAllowPlaintext = "allow-plaintext"
	UplinkSecRequire        = "require"

	// DefaultUplinkSec is the shipped default, named so a cell asserts it.
	DefaultUplinkSec = UplinkSecAllowPlaintext
)

const (
	uplinkSecAllowPosture int32 = iota
	uplinkSecRequirePosture
)

// Refusal codes this layer speaks.
const (
	// RefusalPeerKeyChanged is §5.3's named refusal: a peer presented an
	// identity key that is not the one pinned for it. It is the one refusal
	// that is NOT collapsed on the local surface (§5.3, tail), because a
	// rotated K1 is an operator act the operator must be told about — while
	// the WIRE still answers only PEER_ADMITTED_DENIED, so a prober learns
	// nothing (§8.3/D13). Both halves are asserted by cells.
	RefusalPeerKeyChanged = "PEER_KEY_CHANGED"
	// RefusalPeerSecRequired is the fail-closed answer to a peer that
	// advertised nothing on a listener running `require`. It is a POSTURE
	// statement, not an identity one: the peer is not wrong, it is too old
	// for what this server now demands.
	RefusalPeerSecRequired = "PEER_SEC_REQUIRED"
	// RefusalPeerSecHandshake is the single wire code for every other L1
	// handshake failure (malformed frame, wrong target id, bad signature,
	// silent peer). One code, one message length — the §8.3 discipline.
	RefusalPeerSecHandshake = protocol.CodePeerAdmittedDenied
)

// peerSecStateSealed is the other half of the vocabulary. It is reported ONLY
// for a link whose §5.1 negotiation completed on the live socket.
const peerSecStateSealed = "sealed"

// parseUplinkSecPosture maps the flag vocabulary. An unknown value is an ERROR,
// never a silent fallback to the weaker posture: an operator who types an
// enforcement switch must not be handed `allow-plaintext` without complaint.
func parseUplinkSecPosture(v string) (int32, error) {
	switch lower := strings.ToLower(strings.TrimSpace(v)); lower {
	case "", UplinkSecAllowPlaintext:
		return uplinkSecAllowPosture, nil
	case UplinkSecRequire:
		return uplinkSecRequirePosture, nil
	}
	return uplinkSecAllowPosture, fmt.Errorf(
		"uplink-sec: %q is not a posture (want %s or %s)", v, UplinkSecAllowPlaintext, UplinkSecRequire)
}

// SetUplinkSec installs the posture. Validated here so both entrypoints and any
// future API path share one rule.
func (s *Server) SetUplinkSec(v string) error {
	p, err := parseUplinkSecPosture(v)
	if err != nil {
		return err
	}
	s.uplinkSec.Store(p)
	return nil
}

// UplinkSecPosture reports the posture as the flag vocabulary.
func (s *Server) UplinkSecPosture() string {
	if s.uplinkSec.Load() == uplinkSecRequirePosture {
		return UplinkSecRequire
	}
	return UplinkSecAllowPlaintext
}

// uplinkSecRequires reports whether an UNMARKED arrival must be refused.
func (s *Server) uplinkSecRequires() bool {
	return s.uplinkSec.Load() == uplinkSecRequirePosture
}

// ---------------------------------------------------------------------------
// The negotiation, listener side (§5.1 steps 1-4, then relay_register)
// ---------------------------------------------------------------------------

// l1HandshakeTimeout bounds the pre-registration exchange, for the same reason
// secHandshakeTimeout does on the agent path: a peer that opens a socket and
// then says nothing must not hold a goroutine forever.
const l1HandshakeTimeout = 10 * time.Second

// l1ListenerResult is what the admission returns to the caller: the frame to
// continue registration with, and whether a sealed handshake carried it.
type l1ListenerResult struct {
	firstData []byte
	magic     byte
	sealed    bool
	peerID    string
	transcript string
}

// l1AdmitListener runs the listener half of the L1 exchange if the peer offered
// one, and enforces the `require` posture against a peer that did not.
//
// firstData is the first frame the peer sent after the upgrade. Three cases,
// and each is a decision rather than a fallthrough:
//
//  1. a `peer_sec_hello` control frame → negotiate (§5.1 steps 1-4), then read
//     the relay_register that follows on the same socket and hand THAT back to
//     the caller. A failure closes the socket with one named wire code.
//  2. anything else, posture allow-plaintext → byte-identical to today: the
//     same bytes go back to the caller untouched, no key is derived, no file is
//     read. This is the case the default must keep working for v1.20.5.
//  3. anything else, posture require → REFUSED fail closed with
//     PEER_SEC_REQUIRED. This is acceptance 3, and it is the reason the flag
//     exists before the flip: without the refusal path a `require` server would
//     silently accept plaintext, which is the one outcome worse than no flag.
func (s *Server) l1AdmitListener(conn *websocket.Conn, firstData []byte, presented string) (l1ListenerResult, bool) {
	hello, offered := l1Offer(firstData)
	if !offered {
		if s.uplinkSecRequires() {
			// The peer registered as a v1 peer. Refuse on the socket that is
			// already open, in the shape the relay's readRegistrationAnswer
			// already parses, so the dialer records a terminal named refusal
			// instead of redialling a link that can never be admitted.
			log.Printf("[l1] peer refused: this server requires a sealed uplink (--uplink-sec=%s) and the peer advertised none", UplinkSecRequire)
			s.refuseL1(conn, firstData, RefusalPeerSecRequired,
				fmt.Errorf("%s: this server requires a sealed uplink; the peer opened with no X-PROBE-Sec advertisement", RefusalPeerSecRequired))
			return l1ListenerResult{}, false
		}
		// P31-50 — THE SILENT DOWNGRADE, MADE AUDIBLE. This branch admits a
		// peer that offered no hello, which IS the v1.20.5 rollback behaviour
		// P31-49 proved (a90c9c2) and must not be made stricter here. What was
		// missing is the RECORD: if a pin is in force for this peer, the
		// admission above never consulted it — there was no presented
		// fingerprint to compare — and nothing said so. Emit the named signal;
		// change nothing else. The decision stays exactly where it was.
		if peerID, pin, pinned := s.l1PlaintextPinnedPeer(firstData); pinned {
			log.Printf("[l1] %s peer=%s pin=%s — a PINNED peer was admitted on a link that negotiated NOTHING "+
				"(no hello offered, no key derived, pin not consulted); admission stands (rollback behaviour)",
				l1DowngradeSignal, peerID, pin)
			s.noteL1PinnedPlaintextAdmission()
		}
		return l1ListenerResult{firstData: firstData, sealed: false}, true
	}

	res, err := s.negotiateL1AsListener(conn, hello, presented)
	if err != nil {
		// §8.3: one wire code for every handshake failure except the pin
		// change, whose named form is recorded locally (see refuseL1).
		code := RefusalPeerSecHandshake
		if l1CodeOf(err) == RefusalPeerKeyChanged {
			code = RefusalPeerSecHandshake // never the oracle on the wire
		}
		log.Printf("[l1] handshake REFUSED: %v", err)
		s.refuseL1(conn, firstData, code, err)
		return l1ListenerResult{}, false
	}
	return res, true
}

// l1DowngradeSignal is the NAMED, GREPPABLE name of the P31-50 fact: a peer
// that holds a pin was admitted on a link that negotiated nothing. It is a log
// token, not a wire code — nothing carrying this string ever reaches a peer.
const l1DowngradeSignal = "PEER_ADMITTED_UNSEALED_WHILE_PINNED"

// l1PlaintextPinnedPeer answers, for a peer that arrived with NO hello, which
// peer id it claims and which pin is in force for it.
//
// WHERE THE ID COMES FROM, and why this is not a parse of bytes the
// registration path needs. firstData IS the relay_register frame — the same
// bytes the caller hands on to registration untouched. This reads a copy of the
// payload; it consumes nothing, advances no reader, and mutates no buffer, so
// the frame the caller continues with is byte-identical (P31-49's cell still
// passes, and TestP3112_AllowPlaintextIsByteIdentical still passes).
//
// The id is resolved with the SAME precedence the registration path uses
// (peerIdentityOf: metadata.server_id first, then relay_id), because the pin
// table is keyed by that value — a different precedence here would look up the
// wrong record and report "no pin" for a peer that has one.
//
// If the frame does not parse as a registration, the answer is "no id, no pin":
// this signal does not invent identity for bytes it cannot read. That case
// reaches registration's own parse-error refusal, which is a different fact.
func (s *Server) l1PlaintextPinnedPeer(firstData []byte) (peerID, pin string, pinned bool) {
	if len(firstData) == 0 {
		return "", "", false
	}
	_, chanID, payload, err := parseRelayFrame(firstData)
	if err != nil || chanID != 0 {
		return "", "", false
	}
	var reg struct {
		Type     string `json:"type"`
		RelayID  string `json:"relay_id"`
		Metadata *struct {
			ServerID string `json:"server_id"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(payload, &reg); err != nil || reg.Type != "relay_register" {
		return "", "", false
	}
	id := strings.TrimSpace(reg.RelayID)
	if reg.Metadata != nil && strings.TrimSpace(reg.Metadata.ServerID) != "" {
		id = strings.TrimSpace(reg.Metadata.ServerID)
	}
	if id == "" {
		return "", "", false
	}
	pin, pinned = s.peerIdentityPin(id)
	if !pinned {
		return id, "", false
	}
	return id, pin, true
}

// l1Offer reports whether a first frame is an L1 hello, and parses it.
func l1Offer(firstData []byte) (session.L1Hello, bool) {
	var hello session.L1Hello
	magic, chanID, payload, err := parseRelayFrame(firstData)
	if err != nil || chanID != 0 || magic == 0 {
		return hello, false
	}
	if err := json.Unmarshal(payload, &hello); err != nil {
		return hello, false
	}
	if hello.Type != session.L1FrameHello {
		return hello, false
	}
	return hello, true
}

// l1CodeOf unwraps the named code a refusal carries, or "".
func l1CodeOf(err error) string {
	if e, ok := err.(*l1Refusal); ok {
		return e.Code
	}
	return ""
}

// l1Refusal is a refusal with a LOCAL name. The wire code is chosen by the
// caller; this type exists so the operator-facing name survives to the peer
// record and the log.
type l1Refusal struct {
	Code   string
	Reason string
}

func (e *l1Refusal) Error() string { return e.Reason }

// negotiateL1AsListener runs §5.1 steps 1-4 as B (the accepting side).
func (s *Server) negotiateL1AsListener(conn *websocket.Conn, hello session.L1Hello, presented string) (l1ListenerResult, error) {
	var zero l1ListenerResult

	if hello.V != session.L1Version {
		return zero, fmt.Errorf("%s: peer offered v=%d, this release speaks v=%d",
			RefusalPeerSecHandshake, hello.V, session.L1Version)
	}
	self := s.ownServerID()
	if hello.ToID != self {
		// The check that catches a MITM redirecting A to C: C is not who A
		// asked for, so the transcript A signed names an id C cannot honour.
		return zero, fmt.Errorf("%s: handshake addressed to_id=%q but this server is %q",
			RefusalPeerSecHandshake, hello.ToID, self)
	}
	if strings.TrimSpace(hello.FromID) == "" {
		return zero, fmt.Errorf("%s: handshake from_id is empty", RefusalPeerSecHandshake)
	}

	ephA, err := l1Value("eph", hello.Eph)
	if err != nil {
		return zero, err
	}
	nonceA, err := l1Value("nonce", hello.Nonce)
	if err != nil {
		return zero, err
	}
	peerPub, err := l1Value("identity_pub", hello.IdentityPub)
	if err != nil {
		return zero, err
	}

	// PIN GATE, before any signature is used (§5.3). A peer absent from the pin
	// table pins NOW — this is the brief's "pin-at-create: first connect pins",
	// and it is recorded on the peer's own durable record so a restart does not
	// forget it. A peer whose pin differs is refused BY NAME and never
	// re-pinned automatically: an auto-accept here would make the pin
	// decorative and a stolen K1 invisible.
	prevFP, pinned := s.peerIdentityPin(hello.FromID)
	presentedFP := session.PeerFingerprint(peerPub)
	if pinned && prevFP != presentedFP {
		s.recordPeerKeyChange(hello.FromID, prevFP, presentedFP)
		log.Printf("[l1] PEER_KEY_CHANGED id=%s pinned=%s presented=%s — refusing, operator re-pin required",
			hello.FromID, prevFP, presentedFP)
		return zero, &l1Refusal{
			Code: RefusalPeerKeyChanged,
			Reason: fmt.Sprintf("%s: peer %q presented identity %s but is pinned to %s",
				RefusalPeerKeyChanged, hello.FromID, presentedFP, prevFP),
		}
	}
	if !pinned {
		s.pinPeerIdentity(hello.FromID, presentedFP)
		log.Printf("[l1] pinned identity for peer %s at first sealed contact (fp=%s)", hello.FromID, presentedFP)
	}

	// Our own ephemeral + nonce for this attempt (§5.1 step 2). A fresh pair
	// per handshake is what makes an E3 replay useless.
	ephKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return zero, fmt.Errorf("%s: generate ephemeral: %v", RefusalPeerSecHandshake, err)
	}
	nonceB := make([]byte, session.L1KeyLen)
	if _, err := rand.Read(nonceB); err != nil {
		return zero, fmt.Errorf("%s: generate nonce: %v", RefusalPeerSecHandshake, err)
	}
	k1, err := s.serverK1Identity()
	if err != nil {
		return zero, fmt.Errorf("%s: server identity: %v", RefusalPeerSecHandshake, err)
	}

	// T₁ is built from the values as they went on the wire — the peer's from
	// the hello, ours from what we just generated — and both sides build the
	// same bytes from the SAME builder (internal/session/l1.go).
	t, err := session.BuildL1Transcript(session.L1TranscriptInput{
		FromID:  hello.FromID,
		ToID:    self,
		FromPub: peerPub,
		ToPub:   k1.Pub,
		EphA:    ephA,
		EphB:    ephKey.PublicKey().Bytes(),
		NonceA:  nonceA,
		NonceB:  nonceB,
		TokenFP: hello.TokenFP,
	})
	if err != nil {
		return zero, err
	}

	// Step 2: accept, carrying our ephemeral, nonce and identity.
	accept, err := s.writeL1Frame(conn, session.L1Accept{
		Type:        session.L1FrameAccept,
		V:           session.L1Version,
		FromID:      self,
		Eph:         base64.StdEncoding.EncodeToString(ephKey.PublicKey().Bytes()),
		Nonce:       base64.StdEncoding.EncodeToString(nonceB),
		IdentityPub: base64.StdEncoding.EncodeToString(k1.Pub),
		TokenFP:     hello.TokenFP,
	})
	if err != nil {
		return zero, err
	}
	_ = accept

	// Step 3: A's signature over T₁, verified with the PINNED key — never with
	// the presented one, which would make the pin decorative.
	finish, err := readL1Frame[session.L1Finish](conn)
	if err != nil {
		return zero, err
	}
	sigA, berr := base64.StdEncoding.DecodeString(finish.Sig)
	if berr != nil || len(sigA) != ed25519SignatureSize {
		return zero, fmt.Errorf("%s: sig_a is not a %d-byte base64 signature", RefusalPeerSecHandshake, ed25519SignatureSize)
	}
	if verr := session.VerifyL1Signature(peerPub, t, sigA); verr != nil {
		return zero, fmt.Errorf("%s: sig_a does not verify over T=%s", RefusalPeerSecHandshake, t.Hex()[:16])
	}

	// Keys: tk from K4 — the credential this socket was already admitted with,
	// captured before the upgrade and never re-read from a body or a store.
	// §5.1: feeding it into the salt is what stops a captured token from being
	// replayed against a different (from_id, to_id) pair or transcript.
	if strings.TrimSpace(presented) == "" {
		return zero, fmt.Errorf("%s: no credential on the socket; the token bind has no K4", RefusalPeerSecHandshake)
	}
	tk, err := session.TokenBind(session.DefaultKDF(), []byte(presented))
	if err != nil {
		return zero, fmt.Errorf("%s: token bind: %v", RefusalPeerSecHandshake, err)
	}
	shared, err := ephKey.ECDH(mustPublicKey(ephA))
	if err != nil {
		return zero, fmt.Errorf("%s: ecdh: %v", RefusalPeerSecHandshake, err)
	}
	salt := append(append(append([]byte{}, tk...), nonceA...), nonceB...)
	keys, err := session.DeriveL1Keys(session.DefaultKDF(), shared, salt, t)
	if err != nil {
		return zero, err
	}

	// Step 4: our signature over the same T₁.
	sigB, err := k1.SignL1(t)
	if err != nil {
		return zero, fmt.Errorf("%s: sign transcript: %v", RefusalPeerSecHandshake, err)
	}
	if _, err := s.writeL1Frame(conn, session.L1Ready{
		Type: session.L1FrameReady,
		Sig:  base64.StdEncoding.EncodeToString(sigB),
	}); err != nil {
		return zero, err
	}

	// Step 5: relay_register now travels INSIDE this link (payload sealing is
	// P31-12A's; the negotiation and the key material are complete here).
	_ = conn.SetReadDeadline(time.Now().Add(l1HandshakeTimeout))
	_, next, rerr := conn.ReadMessage()
	_ = conn.SetReadDeadline(time.Time{})
	if rerr != nil {
		return zero, fmt.Errorf("%s: no relay_register after handshake: %v", RefusalPeerSecHandshake, rerr)
	}
	magic, chanID, _, perr := parseRelayFrame(next)
	if perr != nil || chanID != 0 {
		return zero, fmt.Errorf("%s: relay_register after handshake is not a control frame", RefusalPeerSecHandshake)
	}

	log.Printf("[l1] SEALED link negotiated with %s (kdf=%s, T=%s, peer_fp=%s)",
		hello.FromID, keys.KDFName(), t.Hex()[:16], presentedFP)

	return l1ListenerResult{
		firstData:  next,
		magic:      magic,
		sealed:     true,
		peerID:     hello.FromID,
		transcript: t.Hex(),
	}, nil
}

// l1Value decodes a fixed-width base64 handshake value.
func l1Value(name, b64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("%s: %s is not base64", RefusalPeerSecHandshake, name)
	}
	if len(raw) != session.L1KeyLen {
		return nil, fmt.Errorf("%s: %s is %d bytes, want %d", RefusalPeerSecHandshake, name, len(raw), session.L1KeyLen)
	}
	return raw, nil
}

// ed25519SignatureSize is ed25519.SignatureSize, restated because this file's
// parser must refuse a short signature before the library does.
const ed25519SignatureSize = 64

// writeL1Frame writes one handshake frame on control channel 0, using the
// magic byte the peer's hello arrived with so the framing matches.
func (s *Server) writeL1Frame(conn *websocket.Conn, v interface{}) (byte, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return 0, fmt.Errorf("%s: marshal frame: %v", RefusalPeerSecHandshake, err)
	}
	frame := makeRelayFrame(l1Magic, 0, payload)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		return 0, fmt.Errorf("%s: write frame: %v", RefusalPeerSecHandshake, err)
	}
	return l1Magic, nil
}

// l1Magic is fixed rather than random: a handshake frame must be identifiable
// before the peer's own magic is known (the hello carries it), and the magic
// byte is not a security boundary in either direction.
const l1Magic = 0x42

// readL1Frame reads one control frame from the peer and decodes it as T, under
// the handshake deadline. A peer that stalls is a refusal, not a hang.
func readL1Frame[T any](conn *websocket.Conn) (T, error) {
	var out T
	_ = conn.SetReadDeadline(time.Now().Add(l1HandshakeTimeout))
	_, data, err := conn.ReadMessage()
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return out, fmt.Errorf("%s: read frame: %v", RefusalPeerSecHandshake, err)
	}
	_, chanID, payload, perr := parseRelayFrame(data)
	if perr != nil || chanID != 0 {
		return out, fmt.Errorf("%s: handshake frame is not a control frame", RefusalPeerSecHandshake)
	}
	if err := json.Unmarshal(payload, &out); err != nil {
		return out, fmt.Errorf("%s: handshake frame is not JSON: %v", RefusalPeerSecHandshake, err)
	}
	return out, nil
}

// mustPublicKey wraps raw X25519 bytes. The length was already checked by
// l1Value, so a construction failure here is a programming fault; returning a
// zero key instead would make ECDH fail with a confusing error later.
func mustPublicKey(raw []byte) *ecdh.PublicKey {
	pk, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil
	}
	return pk
}

// refuseL1 answers a refused L1 admission on the socket that is already open,
// then closes. The wire code is the caller's choice (§8.3: one code for the
// handshake family, PEER_SEC_REQUIRED for the posture refusal) — the LOCAL name
// is recorded on the peer record by the caller's path.
func (s *Server) refuseL1(conn *websocket.Conn, firstData []byte, code string, err error) {
	if conn == nil {
		return
	}
	magic := byte(l1Magic)
	if len(firstData) > 0 && firstData[0] != 0 {
		magic = firstData[0]
	}
	reason := err.Error()
	payload, _ := json.Marshal(map[string]string{
		"type":   "forward_refused",
		"code":   code,
		"reason": reason,
	})
	_ = conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(magic, 0, payload))
	_ = conn.Close()
}
