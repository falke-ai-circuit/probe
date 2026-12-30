package agent

// P31-10A — the AGENT half of the sealed §4.1 handshake: K2, the offer, the
// posture, and the verification of the server's answer.
//
// P31-10 armed the SERVER side behind --agent-sec and said in place
// (internal/server/agent_sec.go:43-49) that the agent half did not exist: no K2
// material in the tree, no client that offers. This file is that half. It is a
// CLIENT, so every decision here is about what this process will and will not
// accept from a peer it does not control.
//
// POSTURE (the server's vocabulary, extended by the one word a client needs):
//
//	off     (DEFAULT) today's behaviour. No hello frame, no key is read, no file
//	        is touched. Byte-identical registration — an agent under `off` dials
//	        a v1.20.5 server exactly as it always did.
//	dual    offer the sealed handshake, and if the offer is not answered, fall
//	        back to plaintext on a FRESH socket after closing the offered one.
//	        This is the rollout posture: a fleet where only some servers speak
//	        sealing must still connect, and the session that results is labelled
//	        plaintext, never "sealed".
//	require the offer must complete. A refusal, no answer, or a missing pin is a
//	        fail-closed stop with ONE named code — PEER_SEC_REQUIRED, the same
//	        string the server's L1 layer speaks for "this peer is too old for
//	        what the posture demands". Nothing is registered.
//
// WHY `require` IS A CLIENT WORD AND NOT `enforce`. The server refuses
// `enforce` by name (parseAgentSecPosture) because turning enforcement on for a
// whole fleet is a separate act. A CLIENT requiring a sealed session only
// constrains itself: it refuses to speak plaintext to anybody, which is safe to
// offer as a posture because the failure mode is "this agent does not connect",
// not "this server admitted the wrong peer".
//
// THE OLD-SERVER HAZARD, NAMED BECAUSE IT IS THE WHOLE COMPATIBILITY PROBLEM.
// A v1.20.5 server reads the first frame as agent_info. Our offer IS a first
// frame, so that server parses a hello as an empty AgentInfo and registers the
// minted fallback id a0-<hostname>. There is no way to make an old server
// *understand* the offer — the frame is whatever it is. What this file does
// instead: (a) the shipped default never sends it at all, so no existing
// deployment changes behaviour; (b) under `dual` an unanswered offer closes that
// socket — the old server's phantom row is dropped by its own teardown — and the
// agent reconnects without offering, so the real registration happens on a clean
// socket and the fleet keeps working; (c) the "no answer" result is REMEMBERED
// for the life of the process, so the wasted dial happens once and not on every
// reconnect. TestP3110A_OldServerStillWorks pins (b) and (c) against a server
// that ignores the hello.
//
// WHAT THIS FILE DOES NOT CLAIM. A completed handshake yields keys; sealing the
// traffic with them is a later unit (the same limit P31-12 states for L1). No
// field here says a session's payload is encrypted, and SecState reports the
// negotiation label only.

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// The posture vocabulary. off and dual are the SERVER's exact strings (the
// operator types one vocabulary, not two); require is the client-side strictness
// described above.
const (
	AgentSecOff     = "off"
	AgentSecDual    = "dual"
	AgentSecRequire = "require"

	// DefaultAgentSec is what a Config that names no posture gets. Named, not
	// inlined, so a cell asserts it.
	DefaultAgentSec = AgentSecOff
)

// Wire frames, spelled exactly as internal/server/agent_sec.go parses them. A
// second spelling of "sec_hello" would be a second protocol.
const (
	secFrameHello     = "sec_hello"
	secFrameChallenge = "sec_challenge"
	secFrameSealed    = "sec_sealed"
	secFrameFinish    = "sec_finish"
)

// secOfferWait bounds the wait for the server's first handshake answer. Short on
// purpose: it is the whole cost a `dual` agent pays when it dials a server that
// ignores the offer, and it happens at most once per process.
var secOfferWait = 3 * time.Second

// ParseAgentSecPosture validates a posture string from a flag or config file.
// An unknown value is an ERROR, never a silent fallback: an operator who typed
// `enforce` (or a typo) must not be given `off` with no complaint.
func ParseAgentSecPosture(v string) (string, error) {
	switch lower := strings.ToLower(strings.TrimSpace(v)); lower {
	case "", AgentSecOff:
		return AgentSecOff, nil
	case AgentSecDual:
		return AgentSecDual, nil
	case AgentSecRequire:
		return AgentSecRequire, nil
	case "enforce":
		return "", fmt.Errorf("agent-sec: %q is the SERVER's word; a client requiring a sealed session says %q (its failure mode is this agent not connecting, not a peer being admitted)", v, AgentSecRequire)
	}
	return "", fmt.Errorf("agent-sec: %q is not a posture (want %s, %s or %s)", v, AgentSecOff, AgentSecDual, AgentSecRequire)
}

// resolveAgentSecPosture is the CONSTRUCTOR-side resolver. It cannot return an
// error (New returns an *Agent), so an unknown value is reported loudly and
// treated as off — the safe posture — rather than silently accepted as sealing.
// The entrypoints validate through ParseAgentSecPosture first and exit(1), so
// this branch is only reachable from a caller that built a Config by hand.
func resolveAgentSecPosture(v string) string {
	p, err := ParseAgentSecPosture(v)
	if err != nil {
		log.Printf("[agent-sec] IGNORING unusable posture %q (%v); this agent will dial as %s", v, err, AgentSecOff)
		return AgentSecOff
	}
	return p
}

// SealedRefusal is the client's typed fail-closed answer: the server named a
// code, or (no answer / missing configuration) this client applied its own. It
// carries the code so the operator reads one string, and the reason so the log
// says what to change.
type SealedRefusal struct {
	Code   string
	Reason string
}

func (e *SealedRefusal) Error() string {
	return fmt.Sprintf("agent-sec: %s: %s", e.Code, e.Reason)
}

// IsSealedRefusal reports whether err is this package's typed fail-closed
// refusal, and returns its code. One type, so a caller cannot mistake a dial
// fault for a posture statement.
func IsSealedRefusal(err error) (string, bool) {
	var r *SealedRefusal
	if errors.As(err, &r) {
		return r.Code, true
	}
	return "", false
}

// sealedClientSession is one negotiated session as the CLIENT holds it. It
// records what happened; it does not claim the payload is sealed.
type sealedClientSession struct {
	serverID   string
	transcript string
	kdfName    string
	at         time.Time
	keys       *session.Keys
	// l3 holds the payload keys derived from the SAME ECDH secret under the L3
	// role labels (P31-56). Nil means this session negotiated no payload
	// sealing, and the shared-token path runs exactly as before.
	l3 *l3Payload
}

// l3Payload is one connection's L3 state on the CLIENT: the three role keys, the
// outbound counter and the inbound ledger.
//
// It is a pointer held by the session record so a struct copy cannot fork the
// counter. It carries no lock of its own: outbound use is already inside
// a.writeMu (P31-12D §3.3 hazard 1 — allocate-and-seal-and-write is atomic under
// the one write lock this process has), and the inbound side is touched only by
// the single read goroutine, so its ledger needs no lock either.
type l3Payload struct {
	keys *session.L3RoleKeys
	// seq is the last seq written. Frames start at 1.
	seq uint64
	// in is this connection's inbound ledger, one per direction. It dies with
	// the session: a counter that outlived its keys would be a replay hole.
	in *session.L3Ledger
}

// secClientState is the per-process handshake state: the K2 identity (minted
// once, reloaded thereafter), the negotiated session for the live connection,
// and the learned fact that a peer does not answer offers.
type secClientState struct {
	mu sync.Mutex
	// identity is the K2 for this agent. Loaded on first offer and kept: the
	// FILE is the source of truth (LoadOrCreateAgentIdentity re-reads it), so
	// keeping the value only avoids a syscall per reconnect.
	identity *session.Identity
	// innErr is the identity load failure, kept so a retry does not re-log the
	// same read-only-directory error on every dial.
	innErr error
	// live is the session negotiated on the CURRENT socket, nil when this
	// connection is plaintext.
	live *sealedClientSession
	// unsupportedFor records, PER CANDIDATE URL, that the peer at that URL did
	// not answer a sealed offer (or refused it): a fact about THAT endpoint,
	// not about this process. Keyed by activeTarget().URL. P32-06 (design §3.3):
	// a dual-mode refusal on candidate 0 must not make candidate 1 register
	// plaintext with its own pin unchecked.
	unsupportedFor map[string]bool
	// refusals is how many offers this process has had refused, for the log.
	refusals int
}

// SecState reports the label of the CURRENT session, in the server's closed
// vocabulary: "sealed" only after a verified sec_sealed on the live socket,
// "plaintext" otherwise. Never a posture, never a prediction.
func (a *Agent) SecState() string {
	a.secMu.Lock()
	defer a.secMu.Unlock()
	if a.sec == nil || a.sec.live == nil {
		return agentSecStatePlaintext
	}
	return agentSecStateSealed
}

const (
	agentSecStatePlaintext = "plaintext"
	agentSecStateSealed    = "sealed"

	// PayloadSealV1 is the CLIENT's spelling of the same closed vocabulary the
	// server reports in `payload_seal` (P31-12D §7.2). Two packages, one word:
	// a client-side enum that drifted from the server's would make the field
	// mean two things, which is exactly what the separate field exists to
	// prevent. Declared here rather than imported because the agent does not
	// import internal/server (and must not).
	PayloadSealV1 = "v1"
)

// agentSec is the lazy state accessor.
func (a *Agent) agentSec() *secClientState {
	a.secMu.Lock()
	defer a.secMu.Unlock()
	if a.sec == nil {
		a.sec = &secClientState{}
	}
	return a.sec
}

// K2Identity returns this agent's K2, minting it once into the agent's durable
// state directory and reloading the same key on every later start. It is
// exported so a test (and, later, the enrollment/builder path) can read the
// public key that will be presented.
func (a *Agent) K2Identity() (session.Identity, error) {
	st := a.agentSec()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.identity != nil {
		return *st.identity, nil
	}
	if st.innErr != nil {
		return session.Identity{}, st.innErr
	}
	// The store is the directory the agent ALREADY keeps durable state in
	// (P8-04's spool dir): Config.StateDir, else PROBE_STATE_DIR, else
	// <config dir>/state. Not a second location, and not the working directory,
	// which changes between a service start and a console start.
	dir := a.stateDir()
	ident, err := session.LoadOrCreateAgentIdentity(dir, a.cfg.Name)
	if err != nil {
		st.innErr = err
		return session.Identity{}, err
	}
	st.identity = &ident
	return ident, nil
}

// serverPin decodes the pinned K1 for the server this agent talks to.
//
// A pin is REQUIRED to offer. P31-06 refuses trust-on-first-use for the server's
// pin table and the client half must hold the same line: a signature verified
// against the key the peer just handed us proves nothing except that the peer
// can sign.
func (a *Agent) serverPin() (ed25519.PublicKey, error) {
	// P32-04: the pin is the ACTIVE candidate's pin (New() folds the legacy
	// AgentSecServerPin into Targets[0], so a single-`server` config resolves
	// to the same key as before). Never a process-wide field when a list is
	// in force: the pin belongs to the server it names.
	raw := strings.TrimSpace(a.activeTarget().Pin)
	if raw == "" {
		return nil, fmt.Errorf("no server K1 pin configured for candidate 1/%d (%s): a sealed session is verified against the PINNED key, never against the key the peer presents", len(a.cfg.Targets), a.activeTarget().URL)
	}
	// Hex is what an operator copies out of a key file or a config dump; base64
	// is what a JSON body carries. BOTH are the 32-byte PUBLIC KEY. They are not
	// Identity.Fingerprint(), which is SHA-256 OVER the key: a fingerprint is for
	// a human to compare, a pin is for the verifier to check a signature with,
	// and confusing the two would produce a pin that can never verify.
	if b, err := hex.DecodeString(raw); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	return nil, fmt.Errorf("server K1 pin %q is not a %d-byte key in hex or base64", raw, ed25519.PublicKeySize)
}

// offerSealedHandshake runs §4.1 steps 1-4 as the CLIENT. It writes the hello,
// reads the challenge, signs T with K2, writes the finish, reads sec_sealed and
// verifies the server's signature against the PINNED K1.
//
// Every returned error is either *SealedRefusal (a posture answer) or a transport
// fault; the caller treats the first as a decision and the second as a retry.
func (a *Agent) offerSealedHandshake(conn *websocket.Conn) (*sealedClientSession, error) {
	ident, err := a.K2Identity()
	if err != nil {
		return nil, &SealedRefusal{Code: protocol.CodeAgentSecKeyUnavailable,
			Reason: fmt.Sprintf("K2 key material is unusable, refusing to offer a session this agent cannot prove: %v", err)}
	}
	pin, err := a.serverPin()
	if err != nil {
		return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired, Reason: err.Error()}
	}
	minter := strings.TrimSpace(a.cfg.AgentSecMinter)
	agentID := strings.TrimSpace(a.cfg.Name)
	if minter == "" || agentID == "" {
		// The transcript's ids are not optional: T is built from them, and the
		// server refuses a hello that names no minter. Nothing in this tree mints
		// agent ids yet (P31-13), so this is configuration, not a default.
		return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
			Reason: "cannot offer a sealed session: agent_sec_minter and the agent name are both required (the transcript's minter_id and agent_id); nothing in this build mints them yet"}
	}

	curve := ecdh.X25519()
	ephKey, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("agent ephemeral: %w", err)
	}
	cnonce := make([]byte, 32)
	if _, err := rand.Read(cnonce); err != nil {
		return nil, fmt.Errorf("agent nonce: %w", err)
	}
	ephA := ephKey.PublicKey().Bytes()

	offer, _ := json.Marshal(protocol.Envelope{
		Type: secFrameHello,
		Result: json.RawMessage(mustMarshal(map[string]interface{}{
			"type":      secFrameHello,
			"v":         1,
			"minter_id": minter,
			"agent_id":  agentID,
			"eph_a":     base64.StdEncoding.EncodeToString(ephA),
			"cnonce":    base64.StdEncoding.EncodeToString(cnonce),
			"agent_pub": base64.StdEncoding.EncodeToString(ident.Pub),
			"ts":        time.Now().Unix(),
		})),
	})
	// The hello goes through writeMessage so the E2E posture is respected: an
	// E2E-active server decrypts its first frame before parsing it. Every frame
	// AFTER this one is written raw, because that is exactly what the server half
	// reads (conn.ReadMessage + json.Unmarshal in negotiateSealedHandshake).
	if err := a.writeMessage(conn, rawEnvelope(offer)); err != nil {
		return nil, fmt.Errorf("write %s: %w", secFrameHello, err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(secOfferWait))
	_, raw, err := conn.ReadMessage()
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, errSealedNoAnswer
	}
	data, challengeSealed, oerr := a.openHandshakeFrame(raw)
	if oerr != nil {
		return nil, errSealedNoAnswer
	}
	var frame protocol.Envelope
	if uerr := json.Unmarshal(data, &frame); uerr != nil {
		return nil, errSealedNoAnswer
	}
	// A refusal arrives in the protocol's own error envelope. Under `require` it
	// is the answer; under `dual` the caller falls back to a fresh plaintext
	// socket, loudly.
	if frame.Type == "error" && frame.Error != nil {
		return nil, &SealedRefusal{Code: frame.Error.Code, Reason: frame.Error.Message}
	}
	if frame.Type != secFrameChallenge || frame.Result == nil {
		return nil, errSealedNoAnswer
	}
	var ch struct {
		ServerID string `json:"server_id"`
		EphS     string `json:"eph_s"`
		SNonce   string `json:"snonce"`
	}
	if uerr := json.Unmarshal(frame.Result, &ch); uerr != nil {
		return nil, fmt.Errorf("%w: sec_challenge is not decodable", session.ErrTranscriptField)
	}
	ephS, derr := base64.StdEncoding.DecodeString(ch.EphS)
	if derr != nil || len(ephS) != 32 {
		return nil, fmt.Errorf("%w: eph_s is not a 32-byte key", session.ErrTranscriptField)
	}
	snonce, derr := base64.StdEncoding.DecodeString(ch.SNonce)
	if derr != nil || len(snonce) != 32 {
		return nil, fmt.Errorf("%w: snonce is not a 32-byte nonce", session.ErrTranscriptField)
	}

	t, err := session.BuildTranscript(session.TranscriptInput{
		MinterID: minter,
		AgentID:  agentID,
		ServerID: ch.ServerID,
		EphA:     ephA,
		EphS:     ephS,
		CNonce:   cnonce,
		SNonce:   snonce,
	})
	if err != nil {
		return nil, err
	}
	sig, err := ident.Sign(t)
	if err != nil {
		return nil, fmt.Errorf("sign transcript: %w", err)
	}
	finishEnv := protocol.Envelope{
		Type: secFrameFinish,
		Result: json.RawMessage(mustMarshal(map[string]interface{}{
			"type":  secFrameFinish,
			"sig_a": base64.StdEncoding.EncodeToString(sig),
		})),
	}
	if challengeSealed {
		// The challenge arrived FLEET-SEALED (a relayed channel under an ACTIVE
		// E2E posture writes every handshake frame through writeSealed), so the
		// peer's reader opens the finish the same way. No L3 record exists yet,
		// so writeMessage takes its fleet-key branch; on the direct path, whose
		// challenge is cleartext JSON, the write below stays raw exactly as it
		// was.
		if err := a.writeMessage(conn, finishEnv); err != nil {
			return nil, fmt.Errorf("write %s: %w", secFrameFinish, err)
		}
	} else {
		finish, merr := json.Marshal(finishEnv)
		if merr != nil {
			return nil, fmt.Errorf("marshal %s: %w", secFrameFinish, merr)
		}
		if err := conn.WriteMessage(websocket.TextMessage, finish); err != nil {
			return nil, fmt.Errorf("write %s: %w", secFrameFinish, err)
		}
	}

	_ = conn.SetReadDeadline(time.Now().Add(secOfferWait))
	_, raw, err = conn.ReadMessage()
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, errSealedNoAnswer
	}
	ackBytes, _, aerr := a.openHandshakeFrame(raw)
	if aerr != nil {
		return nil, fmt.Errorf("%w: sec_sealed is not decodable", session.ErrTranscriptField)
	}
	var ack protocol.Envelope
	if uerr := json.Unmarshal(ackBytes, &ack); uerr != nil {
		return nil, fmt.Errorf("%w: sec_sealed is not decodable", session.ErrTranscriptField)
	}
	if ack.Type == "error" && ack.Error != nil {
		return nil, &SealedRefusal{Code: ack.Error.Code, Reason: ack.Error.Message}
	}
	if ack.Type != secFrameSealed || ack.Result == nil {
		return nil, fmt.Errorf("expected one %s frame, got %q", secFrameSealed, ack.Type)
	}
	var sealed struct {
		ServerID   string `json:"server_id"`
		ServerPub  string `json:"server_pub"`
		SigS       string `json:"sig_s"`
		Transcript string `json:"transcript"`
		KDF        string `json:"kdf"`
		SecState   string `json:"sec_state"`
	}
	if uerr := json.Unmarshal(ack.Result, &sealed); uerr != nil {
		return nil, fmt.Errorf("%w: sec_sealed is not decodable", session.ErrTranscriptField)
	}
	// The server must have signed the transcript THIS client built. A server that
	// answers with a different T is answering a different handshake.
	if sealed.Transcript != "" && !strings.EqualFold(sealed.Transcript, t.Hex()) {
		return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
			Reason: fmt.Sprintf("server signed transcript %s but this client built %s", sealed.Transcript, t.Hex())}
	}
	if sealed.SecState != "" && sealed.SecState != agentSecStateSealed {
		return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
			Reason: fmt.Sprintf("server answered a sealed handshake but reported sec_state %q", sealed.SecState)}
	}
	sigS, derr := base64.StdEncoding.DecodeString(sealed.SigS)
	if derr != nil || len(sigS) != ed25519.SignatureSize {
		return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
			Reason: "sec_sealed carries no 64-byte server signature"}
	}
	// THE PIN, NOT THE PRESENTED KEY. Verify against the configured K1, and only
	// then compare the presented key to it — the order matters for the message,
	// not for the security: both halves are the pin.
	if err := session.Verify(pin, t, sigS); err != nil {
		return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
			Reason: fmt.Sprintf("server signature does not verify against the pinned K1: %v (server presented fp %s)", err, fpOfB64(sealed.ServerPub))}
	}
	if sealed.ServerPub != "" && !strings.EqualFold(sealed.ServerPub, base64.StdEncoding.EncodeToString(pin)) {
		return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
			Reason: fmt.Sprintf("server presented fp %s, pinned fp %s", fpOfB64(sealed.ServerPub), session.Identity{Pub: pin}.Fingerprint())}
	}

	// Keys: X25519 over the two ephemerals, salted with both nonces, separated by
	// T — the same schedule the server derived. Held for the later payload-sealing
	// unit; nothing in this file encrypts with them.
	serverPub, kerr := curve.NewPublicKey(ephS)
	if kerr != nil {
		return nil, fmt.Errorf("%w: eph_s is not an X25519 key", session.ErrTranscriptField)
	}
	shared, kerr := ephKey.ECDH(serverPub)
	if kerr != nil {
		return nil, fmt.Errorf("ecdh: %w", kerr)
	}
	salt := append(append([]byte{}, cnonce...), snonce...)
	keys, kerr := session.DeriveKeys(session.DefaultKDF(), shared, salt, t)
	if kerr != nil {
		return nil, kerr
	}
	// P31-56 — the payload keys, same secret and salt, three role labels. This
	// is the only place the ECDH secret is in scope on the client, so it is the
	// only place they can be derived.
	l3keys, kerr := session.DeriveRoleKeys(session.DefaultKDF(), shared, salt, t)
	if kerr != nil {
		return nil, kerr
	}

	log.Printf("[agent-sec] sealed session negotiated with server %s (kdf=%s, T=%s, payload_seal=%s)",
		ch.ServerID, keys.KDFName(), t.Hex()[:16], PayloadSealV1)
	return &sealedClientSession{
		serverID:   ch.ServerID,
		transcript: t.Hex(),
		kdfName:    keys.KDFName(),
		at:         time.Now().UTC(),
		keys:       keys,
		l3:         &l3Payload{keys: l3keys, in: session.NewL3Ledger(a.cfg.Name, 0)},
	}, nil
}

// openL3Inbound is the client's inbound dispatch: a server-originated frame
// opens under k_s2c_agent with origin=server, or it is refused. The seq comes
// from the frame's own cleartext prefix; the AAD binds it, so a frame that lies
// about its seq cannot also authenticate under it.
//
// A replay or a gap returns an *l3LinkFault: the caller closes the link and
// writes NOTHING diagnostic to the peer.
func (a *Agent) openL3Inbound(rec *l3Payload, agentID string, channelID uint32, frame []byte) ([]byte, error) {
	seq, serr := session.L3FrameSeq(frame)
	if serr != nil {
		return nil, serr
	}
	if cerr := rec.in.Check(session.DirS2C, seq); cerr != nil {
		if session.ClassifyL3(cerr) == session.L3FailLink {
			log.Printf("[l3] FAILING LINK channel %d dir %d origin %d expected-next %d observed %d: %v",
				channelID, session.DirS2C, session.L3OriginServer,
				rec.in.NextExpected(session.DirS2C), seq, cerr)
			return nil, &l3LinkFault{err: cerr, agentID: agentID, channelID: channelID,
				dir: session.DirS2C, origin: session.L3OriginServer, observed: seq}
		}
		return nil, cerr
	}
	plain, oerr := session.OpenL3(rec.keys.ServerKey(), agentID, channelID, seq,
		session.DirS2C, session.L3OriginServer, frame)
	if oerr != nil {
		return nil, oerr
	}
	rec.in.Commit(session.DirS2C, seq)
	return plain, nil
}

// l3LinkFault is the client's copy of the server's typed link fault. Two
// packages, one shape — the alternative is a shared type in a package neither
// side should import for it.
type l3LinkFault struct {
	err       error
	agentID   string
	channelID uint32
	dir       byte
	origin    byte
	observed  uint64
}

func (e *l3LinkFault) Error() string {
	return fmt.Sprintf("l3 link fault for agent %q channel %d: %v", e.agentID, e.channelID, e.err)
}

func (e *l3LinkFault) Unwrap() error { return e.err }

// isL3LinkFault reports whether err requires the socket to close.
func isL3LinkFault(err error) bool {
	var f *l3LinkFault
	return errors.As(err, &f)
}

// fpOfB64 renders a presented base64 key as a fingerprint for the log, or "?".
func fpOfB64(b64 string) string {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return "?"
	}
	return session.Identity{Pub: ed25519.PublicKey(raw)}.Fingerprint()
}

// errSealedNoAnswer means the peer said nothing usable to the offer. It is the
// old-server case: no challenge, no refusal, no frame within secOfferWait.
var errSealedNoAnswer = errors.New("agent-sec: the peer did not answer the sealed offer")

// openHandshakeFrame opens ONE frame read during the sealed handshake window.
//
// The DIRECT path's exchange writes cleartext JSON (server: directSecIO), so the
// raw parse is the ordinary case and stays first, unchanged. A RELAYED channel
// is different: P31-64's transport writes every handshake frame through
// writeSealed, which is fleet-sealed whenever the E2E posture is active. Before
// P31-67 the client handed that ciphertext to json.Unmarshal, called a
// correctly-answered offer unanswered, and dialled plaintext — which an
// E2E-active server then refused with E2E_KEY_REQUIRED. Both sides were right;
// only the reader was blind.
//
// THE WINDOW IS THE HANDSHAKE AND NOTHING ELSE. No L3 record exists yet — the
// handshake is what creates it — so the fleet key is the only key that can
// exist here. Once liveL3() returns a record this function refuses: a frame on
// an L3 session is opened under L3 or refused, never retried under the fleet
// key (P31-65's rule). That retry is the silent downgrade the whole chain
// exists to make structurally impossible.
//
// A frame that is neither JSON nor a fleet-sealed envelope is errSealedNoAnswer
// — the SAME answer this call site gave before the change, so a genuinely
// plaintext peer and a broken frame remain one posture decision, and a failed
// fleet-key open can never become an admission.
func (a *Agent) openHandshakeFrame(data []byte) ([]byte, bool, error) {
	var probe protocol.Envelope
	if json.Unmarshal(data, &probe) == nil {
		return data, false, nil
	}
	if rec, _, _ := a.liveL3(); rec != nil {
		return nil, false, errSealedNoAnswer
	}
	if a.e2eMgr == nil || !a.e2eMgr.IsActive() {
		return nil, false, errSealedNoAnswer
	}
	plain, derr := a.e2eMgr.Decrypt(data)
	if derr != nil {
		return nil, false, errSealedNoAnswer
	}
	return plain, true, nil
}

// openSealed runs the offer for one dial and applies the posture to the result.
//
// It returns (session, nil) when a sealed session is live, (nil, nil) when the
// caller must proceed PLAINTEXT on this socket (dual, offer not attempted — the
// only case, because an attempted-and-unanswered offer closes its socket), and
// an error when the posture says stop.
func (a *Agent) openSealed(conn *websocket.Conn) (*sealedClientSession, error) {
	posture := a.cfg.AgentSec
	if posture != AgentSecDual && posture != AgentSecRequire {
		return nil, nil // off: no offer, no key read, no frame
	}
	st := a.agentSec()
	candURL := a.activeTarget().URL
	st.mu.Lock()
	skip := st.unsupportedFor[candURL]
	st.mu.Unlock()
	if skip {
		if posture == AgentSecRequire {
			// `require` against a peer already measured as unable to seal is the
			// same posture statement as a refusal: there is nothing left to try.
			return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
				Reason: "this process already measured the endpoint as not answering a sealed offer, and the posture is require"}
		}
		return nil, nil
	}

	rec, err := a.offerSealedHandshake(conn)
	if err == nil {
		// live is guarded by a.secMu everywhere else (SecState, liveL3,
		// writeRegistration, clearSealedSession); st.mu guards the per-candidate
		// facts (unsupportedFor, refusals, identity), NOT the live label.
		a.secMu.Lock()
		st.live = rec
		a.secMu.Unlock()
		return rec, nil
	}
	var refusal *SealedRefusal
	if !errors.As(err, &refusal) {
		// No answer: the peer ignores the offer (a v1.20.5 server). Close THIS
		// socket — the old server registered a phantom fallback row from our hello
		// and its own teardown drops it — and remember the fact.
		st.mu.Lock()
		if st.unsupportedFor == nil {
			st.unsupportedFor = map[string]bool{}
		}
		st.unsupportedFor[candURL] = true
		st.mu.Unlock()
		_ = conn.Close()
		if posture == AgentSecRequire {
			return nil, &SealedRefusal{Code: protocol.CodePeerSecRequired,
				Reason: fmt.Sprintf("the endpoint did not answer a sealed offer (a v1.20.5 server ignores %s); the posture is require, so this agent refuses to register plaintext", secFrameHello)}
		}
		log.Printf("[agent-sec] endpoint did not answer the sealed offer — reconnect will dial plaintext (posture=%s)", posture)
		return nil, errFallbackPlaintext
	}
	// A named refusal.
	st.mu.Lock()
	st.refusals++
	st.mu.Unlock()
	_ = conn.Close()
	// P32-09F F3 (§14.4 ruling): a candidate that carries a pin never gets a
	// plaintext session after its sealed handshake was REFUSED. A pin binds
	// the peer's K1; falling back to plaintext on a mismatch would make the
	// pin advisory under `dual`. The silent-peer fallback above stays: a peer
	// that does not answer the offer is the old-server compatibility case.
	if posture == AgentSecRequire || strings.TrimSpace(a.activeTarget().Pin) != "" {
		return nil, refusal
	}
	st.mu.Lock()
	if st.unsupportedFor == nil {
		st.unsupportedFor = map[string]bool{}
	}
	st.unsupportedFor[candURL] = true
	st.mu.Unlock()
	log.Printf("[agent-sec] server REFUSED the sealed handshake: %s — %s; posture=%s, so this agent will reconnect plaintext (the session is NOT sealed and says so)", refusal.Code, refusal.Reason, posture)
	return nil, errFallbackPlaintext
}

// errFallbackPlaintext tells runOutbound to reconnect without offering. Not an
// error the operator must act on: it is `dual` doing exactly what dual means.
var errFallbackPlaintext = errors.New("agent-sec: falling back to a plaintext dial")

// agentInfoEnvelope builds the registration frame. Split out so the sealed path
// can write the SAME bytes raw.
func (a *Agent) agentInfoEnvelope() protocol.Envelope {
	info := protocol.AgentInfo{
		Name:            a.cfg.Name,
		Version:         VersionForInfo(a.cfg),
		OS:              getOS(),
		Arch:            getArch(),
		Mode:            a.cfg.Mode,
		ProtocolVersion: "2",
		Capabilities:    a.advertisedCapabilities(),
		ServerRole:      a.cfg.ServerRole,
	}
	return protocol.Envelope{ID: "agent-info", Type: "agent_info", Result: mustMarshal(info)}
}

// writeRegistration writes agent_info.
//
// P31-65 (P31-62 §2.4, D-L3-62-04): on a session that has LIVE L3 payload keys
// the registration is SEALED like every other agent-originated frame. writeMessage's
// first branch is that path — seq allocated inside the write lock, frame sealed
// under k_c2s, written as one binary message — so this function does not carry a
// second implementation of it.
//
// WHAT THIS REPLACES. Until this unit a sealed session wrote the registration
// RAW (`conn.WriteMessage(websocket.TextMessage, data)`), because the direct
// reader parsed it with a bare json.Unmarshal. Raw is CLEARTEXT on the wire:
// name, version, os, arch, mode, capabilities and protocol_version crossed the
// network unencrypted on a link whose entire purpose is sealing, and it made
// row 1's cell unfalsifiable because the only agent_info in flight was readable
// JSON. The reader moved (server_ws.go: L3 first, raw only when no record
// exists), so the writer moves with it.
//
// NOT SEALED IS UNCHANGED: the same writeMessage call this branch made before,
// which is protocol.WriteMessage on a plaintext dial and the fleet-key seal when
// the E2E posture is active — the legacy client path does not move. A sealed
// session WITHOUT payload keys is a state this build cannot produce (P31-56
// derives them in the same handshake as the label); if it ever appeared, the
// answer is to refuse, not to write cleartext.
func (a *Agent) writeRegistration(conn *websocket.Conn) error {
	env := a.agentInfoEnvelope()
	if rec, _, _ := a.liveL3(); rec != nil {
		return a.writeMessage(conn, env)
	}
	a.secMu.Lock()
	sealed := a.sec != nil && a.sec.live != nil
	a.secMu.Unlock()
	if sealed {
		return fmt.Errorf("agent-sec: a sealed session has no live L3 payload keys — refusing to write the registration in cleartext")
	}
	return a.writeMessage(conn, env)
}

// clearSealedSession drops the live label at teardown: a session whose transport
// is gone is not sealed, and a stale record must never promote the next row's
// label (the same rule the server's AgentSecState applies).
func (a *Agent) clearSealedSession() {
	a.secMu.Lock()
	defer a.secMu.Unlock()
	if a.sec != nil {
		a.sec.live = nil
	}
}

// rawEnvelope re-decodes bytes into an Envelope so writeMessage can take one.
// The hello is built as bytes because its Result is a hand-built JSON object.
func rawEnvelope(b []byte) protocol.Envelope {
	var env protocol.Envelope
	if err := json.Unmarshal(b, &env); err != nil {
		return protocol.Envelope{Type: secFrameHello}
	}
	return env
}
