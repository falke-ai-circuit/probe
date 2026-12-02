package relay

// P31-12 — L1 SEALING, dialer half: the A side of P31-03 §5.1.
//
// The relay is the dialing end of an uplink, so it is A: it advertises the
// version marker on the upgrade, sends peer_sec_hello, verifies B's signature
// over T₁ and only then sends relay_register.
//
// WHEN THIS RUNS, EXACTLY. Under `--uplink-sec=allow-plaintext` — the shipped
// default — this file is never entered: no header, no query parameter, no
// hello frame, and the registration is byte-identical to v1.20.5. That is what
// §9.1 means by "a server configured allow-plaintext (the v1.20.5 behaviour)
// dials as today", and it is what makes the rollout's step 4 fallback ("set
// allow-plaintext on both, restart the link, immediately back to v1.20.5
// behaviour") a true sentence rather than an aspiration.
//
// Under `require` the handshake runs and FAILS CLOSED: a v1.20.5 listener
// ignores X-PROBE-Sec and the hello frame (handleRelayControl's default arm
// drops an unknown control type), so the accept never arrives — the deadline
// expires and the link is refused with PEER_SEC_REQUIRED rather than silently
// proceeding plaintext. A `require` that falls back to plaintext on an old peer
// is worse than no flag at all, because the operator would believe the uplink
// is sealed.
//
// WHAT "SEALED" MEANS HERE. The §5.1 negotiation completed and both ends hold
// k_a2b / k_b2a for this link. Payload sealing on the uplink is P31-12A's; this
// unit does not claim traffic is encrypted, and no field on any surface says it
// is.

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// The two postures, restated here so the relay package does not depend on the
// server package's constants (and so a value cannot drift silently).
const (
	UplinkSecAllowPlaintext = "allow-plaintext"
	UplinkSecRequire        = "require"
)

// SecHeader is §5.1 step 0's version marker. The query spelling is the same
// value in ?sec= for a listener that inspects the request URL rather than the
// header; both are sent because §5.1 lists both.
const (
	SecHeader = "X-PROBE-Sec"
	SecQuery  = "sec"
)

// L1Refusal is a refused handshake carrying the wire code the peer sent.
//
// It is a *ForwardRefusal's sibling rather than an instance of it: the
// forwarding family's prefix (FORWARD_) is what the relay's Retryable/terminal
// classification keys on, and a handshake refusal is a different family with
// the same consequence — reconnecting cannot fix it. peerManager checks for
// this type explicitly.
type L1Refusal struct {
	Code   string
	Reason string
}

// Error implements error.
func (e *L1Refusal) Error() string { return e.Reason }

// Retryable reports false: a posture or identity refusal is terminal, exactly
// like a policy refusal (§9.1's fail-closed rule).
func (e *L1Refusal) Retryable() bool { return false }

// UplinkSecRequires reports whether this relay's config demands a sealed link.
func (r *Relay) UplinkSecRequires() bool {
	return strings.EqualFold(strings.TrimSpace(r.cfg.UplinkSec), UplinkSecRequire)
}

// l1HandshakeTimeout bounds the pre-registration exchange on the dialing side.
// It is deliberately the same 10s the listener uses: a peer that stalls must
// not hold the reconnect loop, and both ends timing out together is the
// readable failure.
const l1HandshakeTimeout = 10 * time.Second

// l1FrameMagic is the framing magic used for handshake control frames. The
// registration that follows uses the relay's own random magic; a handshake
// frame must be identifiable before the listener knows that magic, and the byte
// is not a security boundary in either direction.
const l1FrameMagic = 0x42

// l1SealedValue is the label the dialer records for a completed negotiation.
const l1SealedValue = "sealed"

// runL1DialerHandshake performs §5.1 steps 0-4 as A, on an upgraded socket,
// before any registration is sent.
//
// On success it returns nil and the caller proceeds to relay_register on the
// same socket — the registration now travels on a link both ends have
// authenticated. On failure it returns an error the caller must treat as
// terminal: the link cannot be fixed by redialling.
func (r *Relay) runL1DialerHandshake(conn *websocket.Conn) error {
	ident := r.cfg.L1Identity
	if ident == nil || len(ident.Priv) == 0 {
		return &L1Refusal{
			Code: "PEER_SEC_REQUIRED",
			Reason: "PEER_SEC_REQUIRED: --uplink-sec=require needs this server's K1 identity, " +
				"and none was supplied to the relay — refusing rather than dialling unsealed",
		}
	}
	fromID := strings.TrimSpace(r.cfg.L1FromID)
	if fromID == "" {
		return &L1Refusal{Code: "PEER_SEC_REQUIRED",
			Reason: "PEER_SEC_REQUIRED: this server has no resolved id (servers.json local.id); the handshake's from_id would be empty"}
	}
	toID := strings.TrimSpace(r.cfg.L1ToID)
	if toID == "" {
		return &L1Refusal{Code: "PEER_SEC_REQUIRED",
			Reason: "PEER_SEC_REQUIRED: the peer record names no target id; to_id is what the listener checks to catch a redirect"}
	}

	// Step 0's marker rides the upgrade request, which is already sent by the
	// time we are here. It is NOT the security decision (§5.1: the marker is
	// version negotiation; a v1 peer ignores it). The decision is the timeout
	// below and the signature after it.
	ephKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "generate ephemeral: " + err.Error()}
	}
	nonceA := make([]byte, session.L1KeyLen)
	if _, err := rand.Read(nonceA); err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "generate nonce: " + err.Error()}
	}
	tokenFP := TokenFingerprint(r.Token())

	// Step 1: hello.
	if err := writeL1Control(conn, session.L1Hello{
		Type:        session.L1FrameHello,
		V:           session.L1Version,
		FromID:      fromID,
		ToID:        toID,
		Eph:         base64.StdEncoding.EncodeToString(ephKey.PublicKey().Bytes()),
		Nonce:       base64.StdEncoding.EncodeToString(nonceA),
		IdentityPub: base64.StdEncoding.EncodeToString(ident.Pub),
		TokenFP:     tokenFP,
	}); err != nil {
		return err
	}

	// Step 2: B's accept. A v1.20.5 listener never sends one — it dropped our
	// hello as an unknown control type — so this read is where `require` fails
	// closed on an old peer.
	var accept session.L1Accept
	if err := readL1Control(conn, &accept); err != nil {
		return &L1Refusal{
			Code: "PEER_SEC_REQUIRED",
			Reason: "PEER_SEC_REQUIRED: --uplink-sec=require and the peer did not answer the sealed handshake " +
				"(a v1.20.5 listener ignores " + SecHeader + " and the hello); refusing rather than proceeding plaintext: " + err.Error(),
		}
	}
	if accept.Type != session.L1FrameAccept {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: fmt.Sprintf("PEER_ADMITTED_DENIED: expected %s, got %q", session.L1FrameAccept, accept.Type)}
	}
	if accept.V != session.L1Version {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: fmt.Sprintf("PEER_ADMITTED_DENIED: peer answered v=%d, this release speaks v=%d", accept.V, session.L1Version)}
	}
	ephB, err := l1DecodeValue("eph", accept.Eph)
	if err != nil {
		return err
	}
	nonceB, err := l1DecodeValue("nonce", accept.Nonce)
	if err != nil {
		return err
	}
	peerPub, err := l1DecodeValue("identity_pub", accept.IdentityPub)
	if err != nil {
		return err
	}

	// The pin gate BEFORE any signature, and before we trust the ECDH peer at
	// all (§5.3). A pin that differs is refused BY NAME on this side — the
	// dialer knows which peer it tried to reach, so there is no enumeration to
	// protect against here; the LISTENER's wire answer stays collapsed.
	presentedFP := session.PeerFingerprint(peerPub)
	if want := strings.TrimSpace(r.cfg.L1ToPin); want != "" && want != presentedFP {
		return &L1Refusal{
			Code: "PEER_KEY_CHANGED",
			Reason: fmt.Sprintf("PEER_KEY_CHANGED: peer %q presented identity %s but the pin says %s — operator re-pin required",
				toID, presentedFP, want),
		}
	}

	t, err := session.BuildL1Transcript(session.L1TranscriptInput{
		FromID:  fromID,
		ToID:    toID,
		FromPub: ident.Pub,
		ToPub:   peerPub,
		EphA:    ephKey.PublicKey().Bytes(),
		EphB:    ephB,
		NonceA:  nonceA,
		NonceB:  nonceB,
		TokenFP: tokenFP,
	})
	if err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "PEER_ADMITTED_DENIED: " + err.Error()}
	}

	// Steps 3 and 4: A signs, then B signs. A's signature goes first because B
	// must have proven the transcript before it signs one — a peer that signs
	// whatever it is handed is a signing oracle.
	sigA, err := ident.SignL1(t)
	if err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "PEER_ADMITTED_DENIED: sign transcript: " + err.Error()}
	}
	if err := writeL1Control(conn, session.L1Finish{
		Type: session.L1FrameFinish,
		Sig:  base64.StdEncoding.EncodeToString(sigA),
	}); err != nil {
		return err
	}

	var ready session.L1Ready
	if err := readL1Control(conn, &ready); err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: "PEER_ADMITTED_DENIED: no " + session.L1FrameReady + " from peer: " + err.Error()}
	}
	if ready.Type != session.L1FrameReady {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: fmt.Sprintf("PEER_ADMITTED_DENIED: expected %s, got %q", session.L1FrameReady, ready.Type)}
	}
	sigB, derr := base64.StdEncoding.DecodeString(ready.Sig)
	if derr != nil || len(sigB) != 64 {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: "PEER_ADMITTED_DENIED: sig_b is not a 64-byte base64 signature"}
	}
	if verr := session.VerifyL1Signature(peerPub, t, sigB); verr != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: "PEER_ADMITTED_DENIED: sig_b does not verify over T=" + t.Hex()[:16]}
	}

	// Keys: tk from K4 — the credential this relay sealed from token_sealed and
	// is about to present in the Bearer header. §5.1's salt order is
	// tk ‖ nonce_A ‖ nonce_B on BOTH sides; A holds the nonces in the opposite
	// variables, so the order is written out rather than inferred.
	tk, err := session.TokenBind(session.DefaultKDF(), []byte(r.Token()))
	if err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "PEER_ADMITTED_DENIED: token bind: " + err.Error()}
	}
	pubB, kerr := ecdh.X25519().NewPublicKey(ephB)
	if kerr != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "PEER_ADMITTED_DENIED: eph_b is not an X25519 key"}
	}
	shared, serr := ephKey.ECDH(pubB)
	if serr != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "PEER_ADMITTED_DENIED: ecdh: " + serr.Error()}
	}
	salt := append(append(append([]byte{}, tk...), nonceA...), nonceB...)
	keys, kerr := session.DeriveL1Keys(session.DefaultKDF(), shared, salt, t)
	if kerr != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "PEER_ADMITTED_DENIED: " + kerr.Error()}
	}

	// Report the outcome to whoever owns the peer record, so the pin and the
	// state land on a surface an operator can read (§5.3).
	r.statusMu.Lock()
	r.uplink.secState = l1SealedValue
	r.uplink.secPeerFP = presentedFP
	r.uplink.secTranscript = t.Hex()
	r.statusMu.Unlock()

	if fn := r.cfg.L1SealedFunc; fn != nil {
		fn(presentedFP, t.Hex())
	}
	log.Printf("[l1] uplink SEALED to %s (kdf=%s, T=%s, peer_fp=%s, transport=%s)",
		toID, keys.KDFName(), t.Hex()[:16], presentedFP, upstreamURLForLog(r))
	return nil
}

// l1DecodeValue decodes a fixed-width base64 handshake value, refusing a short
// one before the transcript builder would.
func l1DecodeValue(name, b64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: fmt.Sprintf("PEER_ADMITTED_DENIED: %s is not base64", name)}
	}
	if len(raw) != session.L1KeyLen {
		return nil, &L1Refusal{Code: "PEER_ADMITTED_DENIED",
			Reason: fmt.Sprintf("PEER_ADMITTED_DENIED: %s is %d bytes, want %d", name, len(raw), session.L1KeyLen)}
	}
	return raw, nil
}

// writeL1Control writes one handshake frame on control channel 0.
func writeL1Control(conn *websocket.Conn, v interface{}) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "marshal handshake frame: " + err.Error()}
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, MakeFrame(l1FrameMagic, 0, payload)); err != nil {
		return &L1Refusal{Code: "PEER_ADMITTED_DENIED", Reason: "write handshake frame: " + err.Error()}
	}
	return nil
}

// readL1Control reads one control frame and decodes it into v, under the
// handshake deadline. A stall is a refusal, never a hang: the reconnect loop
// must not be parked by a peer that opened a socket and went quiet.
func readL1Control(conn *websocket.Conn, v interface{}) error {
	_ = conn.SetReadDeadline(time.Now().Add(l1HandshakeTimeout))
	_, data, err := conn.ReadMessage()
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return err
	}
	_, chanID, payload, perr := ParseFrame(data)
	if perr != nil || chanID != 0 {
		return fmt.Errorf("handshake frame is not a control frame")
	}
	return json.Unmarshal(payload, v)
}

// l1DialHeaders is step 0: the version marker on the upgrade request. It is
// EMPTY under allow-plaintext, which is what keeps the default's wire
// byte-identical to v1.20.5.
func (r *Relay) l1DialHeaders() http.Header {
	h := http.Header{}
	if r.UplinkSecRequires() {
		h.Set(SecHeader, fmt.Sprintf("%d", session.L1Version))
	}
	return h
}

// l1MarkURL appends ?sec=2 for a require dial. The query spelling exists so a
// listener that makes its decision in a mux/middleware (before the header is
// read) can still see the marker; the header and the query carry one value.
func (r *Relay) l1MarkURL(raw string) string {
	if !r.UplinkSecRequires() {
		return raw
	}
	sep := "?"
	if strings.Contains(raw, "?") {
		sep = "&"
	}
	return raw + sep + SecQuery + "=" + fmt.Sprintf("%d", session.L1Version)
}

// upstreamURLForLog names the transport without a credential.
func upstreamURLForLog(r *Relay) string {
	if len(r.candidates) == 0 {
		return ""
	}
	return r.candidates[0].url
}
