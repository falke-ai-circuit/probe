package server

// P31-10 — ARMING internal/session: the sealed L2 handshake, behind a posture
// that ships OFF.
//
// internal/session has been DARK since P31-06: transcript-bound Ed25519, the
// pinned-key gate, the channel-bound sealed-hello AEAD and the cross-channel
// replay refusal, all with no production caller and no flag registered. This
// file is the arming act — the first production importer of the package — and
// it is deliberately the ONLY one, so the boundary stays countable
// (TestP3106SessionLibraryHasNoProductionCaller now asserts exactly this file).
//
// POSTURE, and why the default is off:
//
//	off   (DEFAULT) today's behaviour. The offer is not read, no frame is sent,
//	      no key is derived, no file is touched. Byte-identical registration.
//	dual  negotiate the sealed handshake when the peer OFFERS it; fall back to
//	      today's plaintext path when it does not. This is the whole point of
//	      dual: a fleet where one side is old must still connect.
//
// `enforce` is a LATER release and is refused BY NAME here (parseAgentSecPosture)
// rather than quietly mapped to dual: an operator who types an enforcement
// switch must not be given the weaker posture with no complaint. The release
// that first ships a mechanism is not the release that turns it on — the same
// rule P31-23 stated for --route-verify, and the reason P31-22's inert cells are
// still the proof that `off` is off.
//
// WHAT A SEALED SESSION IS, precisely: the peer offered sec_hello, the server
// answered with its own X25519 ephemeral and snonce, the peer signed the
// transcript T (P31-06 §4.2) with the key it presented, and that signature
// verified against the PINNED key for the agent id — never against the
// presented key, which would make the pin decorative. Only then is
// sec_state "sealed". A dual-mode session with no offer stays "plaintext" and
// says so on every surface that reports it; relabelling it would be the
// dishonesty this field exists to prevent.
//
// FAIL CLOSED reuses P31-06 rather than inventing a path: the decision is
// session.PinSet.VerifyPerPeer — ErrNoPin, ErrPinnedKeyMismatch and
// ErrTranscriptSignature all arrive from it — and the answer is the design's
// §11 E6 wire code PEER_ADMITTED_DENIED on the socket that already exists,
// then close. No new error taxonomy.
//
// THE HONEST LIMIT OF THIS UNIT, stated rather than implied: the AGENT side of
// the exchange (K2 seed, the client that offers) is not in this unit. K2 is
// minted per agent at enrollment and no such key material exists in this tree
// yet, so a sealed session is negotiated with any peer that speaks the frames
// below. That is what "the peer offers it" means here; it is not a claim that
// every fielded agent offers today (none does — dual exists so that the ones
// which do connect, and the ones which do not still connect).

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// The flag vocabulary. `enforce` is named here so the refusal can quote it and
// so a reader can see it was considered rather than forgotten.
const (
	AgentSecOff     = "off"
	AgentSecDual    = "dual"
	AgentSecEnforce = "enforce"

	// DefaultAgentSec is the shipped default: the release that introduces the
	// mechanism does not turn it on. Named, not inlined, so a cell asserts it.
	DefaultAgentSec = AgentSecOff
)

const (
	agentSecOffPosture int32 = iota
	agentSecDualPosture
)

// SecState vocabulary for an agent session. Two spellings, closed set: a
// reader never has to guess whether "" means plaintext or unknown.
const (
	AgentSecStatePlaintext = "plaintext"
	AgentSecStateSealed    = "sealed"
)

const (
	// secFrameHello / secFrameChallenge / secFrameFinish are the three frames
	// of §4.1 here. They ride the existing agent socket as envelopes, so no
	// transport change is needed and an old peer that never sends one is
	// untouched.
	secFrameHello     = "sec_hello"
	secFrameChallenge = "sec_challenge"
	secFrameFinish    = "sec_finish"
	secFrameSealed    = "sec_sealed"

	// secHandshakeTimeout bounds the pre-registration exchange. A peer that
	// opens a socket, offers a handshake and then says nothing must not hold
	// an arrival goroutine forever.
	secHandshakeTimeout = 10 * time.Second

	// secValueLen is the fixed width of every 32-byte handshake value
	// (X25519 public key, nonce) — P31-06 §4.2's handshakeValueLen, restated
	// here because this file is the wire's parser and must refuse a short
	// value before the transcript builder does.
	secValueLen = 32
	// secSigLen is Ed25519's signature size.
	secSigLen = 64
)

// RefusalAgentSecPinMismatch is P31-03 §11 E6's code. Defined here as the alias
// of the protocol constant (the agent classifies on the same string), never a
// second literal.
const RefusalAgentSecPinMismatch = protocol.CodePeerAdmittedDenied

// sealedSession is one negotiated session's keys and label. It carries no
// credential: the fingerprint and the KDF name are what a log line or an audit
// row may quote.
type sealedSession struct {
	agentID string
	kdfName string
	at      time.Time
	keys    *session.Keys
}

// secLedger is the session-side state the arrangement needs: the pin table
// (D14, operator-pinned) and the negotiated sessions. One mutex, no lock
// ordering to get wrong against s.mu — nothing here is acquired while s.mu is
// held, and nothing here takes s.mu.
type secLedger struct {
	mu     sync.RWMutex
	pins   *session.PinSet
	sealed map[string]*sealedSession
	// P31-14A: where each pin CAME FROM — "operator" (SetAgentSecPin, the D14
	// act) or "enrolled" (adopted from the K2 binding recorded at enrolment).
	// It lives here, not in session.PinSet: PinSet is a library type with a
	// darkness guard, and server-side provenance bookkeeping has no business in
	// a package that exists to be provably unreachable. Written under this
	// ledger's existing mutex — no new lock, no lock-order question.
	//
	// A hostile client cannot grow this map: a refused handshake writes no
	// origin (it is counted, not recorded), so connection rate cannot add keys.
	// The bound is |operator pins| + |enrolment bindings|, both operator-created
	// files on disk.
	pinOrigin map[string]string
	// P31-56 — the L3 payload-sealing sessions, keyed by the id this server
	// ADMITTED. A separate map from `sealed` on purpose: `sealed` is the L2
	// handshake record (P31-10 cells read its exact shape) and L3 keys are a
	// strictly larger claim. Both are guarded by this ledger's existing mutex,
	// so there is no new lock and no lock-order question; entries die with the
	// transport (dropL3Session) exactly as the L2 records do.
	l3 map[string]*sealedL3Session
}

// secLedgerOf returns the server's ledger, creating it on first use. Lazy on
// purpose: `off` must not allocate, read a file or touch a key.
func (s *Server) secLedgerOf() *secLedger {
	s.secOnce.Do(func() {
		s.sec = &secLedger{
			pins:   session.NewPinSet(),
			sealed: make(map[string]*sealedSession),
		}
	})
	return s.sec
}

// parseAgentSecPosture maps the flag vocabulary to the stored value. An unknown
// value is an ERROR, never a silent fallback — and `enforce` gets its own
// message because it IS a valid future value that this release does not ship.
func parseAgentSecPosture(v string) (int32, error) {
	switch lower := strings.ToLower(strings.TrimSpace(v)); lower {
	case "", AgentSecOff:
		return agentSecOffPosture, nil
	case AgentSecDual:
		return agentSecDualPosture, nil
	case AgentSecEnforce:
		return agentSecOffPosture, fmt.Errorf(
			"agent-sec: %q is not available in this release (want %s or %s); enforcement is a later unit and is refused by name rather than downgraded to %s",
			v, AgentSecOff, AgentSecDual, AgentSecDual)
	}
	return agentSecOffPosture, fmt.Errorf("agent-sec: %q is not a posture (want %s or %s)", v, AgentSecOff, AgentSecDual)
}

// agentSecName renders the stored posture for logs and the topology surface.
func agentSecName(p int32) string {
	if p == agentSecDualPosture {
		return AgentSecDual
	}
	return AgentSecOff
}

// SetAgentSec installs the posture. Validated here, not in the entrypoint, so
// every entrypoint and any future API path share one rule.
func (s *Server) SetAgentSec(v string) error {
	p, err := parseAgentSecPosture(v)
	if err != nil {
		return err
	}
	s.agentSec.Store(p)
	return nil
}

// AgentSecPosture reports the posture as the flag vocabulary.
func (s *Server) AgentSecPosture() string { return agentSecName(s.agentSec.Load()) }

// agentSecAdmitsSealing reports whether an OFFERED handshake may be negotiated.
// False under `off` — which is also why `off` performs no read of the offer.
func (s *Server) agentSecAdmitsSealing() bool { return s.agentSec.Load() == agentSecDualPosture }

// SetAgentSecPin records the key an agent must present. This is the D14
// operator act (pinning happens at peer-create; P31-06 refuses trust-on-first-
// use), exposed here so the pin table has a production writer and a test can
// mount a pin without a file.
func (s *Server) SetAgentSecPin(agentID string, pub []byte) error {
	led := s.secLedgerOf()
	if err := led.pins.Pin(agentID, pub); err != nil {
		return err
	}
	// P31-14A step 4: the D14 operator act is the ONLY writer that produces
	// "operator". An operator pin also OVERWRITES an earlier adopted origin,
	// which is the truth: the pin in force is now the operator's, and an
	// operator disagreeing with the enrolment record is a decision this
	// ledger records rather than argues with.
	led.notePinOrigin(agentID, PinSourceOperator)
	return nil
}

// AgentSecState reports what the link for agentID actually carried:
// "sealed" only while a negotiated session record is live, "plaintext"
// otherwise. Never a prediction, never a posture.
func (s *Server) AgentSecState(agentID string) string {
	led := s.secLedgerOf()
	led.mu.RLock()
	_, sealed := led.sealed[agentID]
	led.mu.RUnlock()
	if !sealed {
		return AgentSecStatePlaintext
	}
	// A record whose transport is gone is not a sealed session; the record is
	// dropped at revocation and at teardown, but a stale entry must never
	// promote a plaintext row on its own.
	s.mu.RLock()
	_, live := s.conns[agentID]
	s.mu.RUnlock()
	if !live {
		return AgentSecStatePlaintext
	}
	return AgentSecStateSealed
}

// recordSealedState moves a negotiated session's record onto the id this
// server ADMITTED. The offer is keyed by the peer's declaration; registration
// is keyed by the id the server built. They were required to be equal before
// this is called, so this is a RENAME, not a second record — leaving the old
// key behind would make one handshake look like two sessions, and the stale key
// would keep AgentSecState answering "sealed" for an id nothing serves.
// It returns false when no record was found, which the caller treats as a
// protocol fault rather than a plaintext session.
func (s *Server) recordSealedState(agentID string) bool {
	led := s.secLedgerOf()
	led.mu.Lock()
	defer led.mu.Unlock()
	rec, ok := led.sealed[agentID]
	if !ok {
		return false
	}
	rec.agentID = agentID
	return true
}

// dropSealedSession forgets the negotiated keys for agentID and reports whether
// one was there. Called by revocation and by the arrival teardown; without it a
// revocation would leave the keys and the label behind (the F3 class: the
// record says terminated, the session keeps running).
func (s *Server) dropSealedSession(agentID string) bool {
	if s.sec == nil {
		return false
	}
	led := s.sec
	led.mu.Lock()
	defer led.mu.Unlock()
	if _, ok := led.sealed[agentID]; !ok {
		return false
	}
	delete(led.sealed, agentID)
	return true
}

// secValue decodes a fixed-width base64 handshake value.
func secValue(name, b64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not base64", session.ErrTranscriptField, name)
	}
	if len(raw) != secValueLen {
		return nil, fmt.Errorf("%w: %s is %d bytes, want %d",
			session.ErrTranscriptField, name, len(raw), secValueLen)
	}
	return raw, nil
}

// secHelloFrame is the peer's offer (§4.1 step 1). agent_pub is the key the
// peer PRESENTS; it is checked against the pin, never used as the trust root.
type secHelloFrame struct {
	Type     string `json:"type"`
	V        int    `json:"v"`
	MinterID string `json:"minter_id"`
	AgentID  string `json:"agent_id"`
	EphA     string `json:"eph_a"`
	CNonce   string `json:"cnonce"`
	AgentPub string `json:"agent_pub"`
	TS       int64  `json:"ts,omitempty"`
}

// secFinishFrame is the peer's signature over T (§4.1 step 3).
type secFinishFrame struct {
	Type string `json:"type"`
	SigA string `json:"sig_a"`
}

// sealedOffer reports whether a decoded envelope is a sealed-hello offer, and
// the parsed offer. Reading it is the ONLY thing `off` never does.
func sealedOffer(env protocol.Envelope) (secHelloFrame, bool) {
	if env.Type != secFrameHello || env.Result == nil {
		return secHelloFrame{}, false
	}
	var hello secHelloFrame
	if err := json.Unmarshal(env.Result, &hello); err != nil {
		return secHelloFrame{}, false
	}
	if hello.Type == "" {
		hello.Type = secFrameHello
	}
	return hello, true
}

// negotiateSealedHandshake runs §4.1 steps 2-4 for a peer that offered.
//
// It is the whole consumer, and every failure is closed: a malformed offer, a
// missing pin, a pin mismatch, a bad signature or a peer that goes quiet all
// end in one named refusal on the existing socket and a close. On success the
// session keys are recorded under the agent id and the caller proceeds to
// registration — a sealed session is still an ordinary registration, it merely
// carried a transcript first.
func (s *Server) negotiateSealedHandshake(conn *websocket.Conn, hello secHelloFrame, envelopeAgent string) (*sealedSession, error) {
	return s.negotiateSealedHandshakeOver(directSecIO{conn: conn}, hello, envelopeAgent,
		s.directHandshakeRecords(conn, hello))
}

// directHandshakeRecords is where a DIRECT arrival's exchange installs its
// records and how it undoes them. Extracted from the call site above so there
// is ONE definition of the direct arm's record/drop pair, and so a cell can
// drive the production value instead of a hand-built copy of it — a copy is
// exactly how the two halves of a leak drift apart.
//
// P31-72 (P31-68 B4b): the drop is passed, not omitted. The exchange records
// the payload keys BEFORE it writes sec_sealed, so a failed ack write used to
// leave the record installed with nothing behind it: the peer never learned
// the session was sealed and will seal nothing with those keys, while the row
// reads v1 and a later arrival under this id inherits a ledger it never
// earned. The relayed twin has dropped its record on the same arms since
// P31-64 (relay_sec.go, runRelayedHandshake); this is that behaviour on the
// direct transport, which is where M9 measured the leak.
//
// THE ID IS THE ONE recordL3 JUST USED. `recorded` is assigned inside
// recordL3, so the drop cannot name a different spelling than the install —
// the composed/bare confusion this chain keeps producing is a two-string
// problem, and one variable is how it stops being one.
func (s *Server) directHandshakeRecords(conn Conn, hello secHelloFrame) secHandshakeRecords {
	var recorded string
	return secHandshakeRecords{
		sealedKey: hello.AgentID,
		recordL3: func(h secHelloFrame, keys *session.L3RoleKeys) error {
			recorded = h.AgentID
			s.recordL3Session(recorded, keys, 0, "", conn)
			return nil
		},
		dropL3: func() {
			if recorded != "" {
				s.dropL3Session(recorded)
			}
		},
	}
}

// negotiateSealedHandshakeOver is the exchange itself, over any transport that
// can write one envelope and read one. P31-64 extracted it from the direct
// path's body so a relayed channel runs the SAME exchange: the pin gate, the
// transcript, the derivation and the K1 signature are one implementation, and
// a second copy would be the place the two halves drift apart.
//
// The only thing the caller decides is WHERE the completed session is recorded
// (secHandshakeRecords): the direct path keys it by the peer's own name, a
// relayed channel by the composed id relay/<link>/<name>, because that is the
// id its frame dispatch will be asked about.
func (s *Server) negotiateSealedHandshakeOver(io secHandshakeIO, hello secHelloFrame, envelopeAgent string, recs secHandshakeRecords) (*sealedSession, error) {
	ephA, err := secValue("eph_a", hello.EphA)
	if err != nil {
		return nil, err
	}
	cnonce, err := secValue("cnonce", hello.CNonce)
	if err != nil {
		return nil, err
	}
	presented, err := secValue("agent_pub", hello.AgentPub)
	if err != nil {
		return nil, err
	}
	if hello.MinterID == "" || hello.AgentID == "" {
		return nil, fmt.Errorf("%w: sec_hello names no minter or agent", session.ErrTranscriptField)
	}
	if envelopeAgent != "" && envelopeAgent != hello.AgentID {
		return nil, fmt.Errorf("%w: sec_hello.agent_id %q disagrees with the frame's agent %q",
			session.ErrTranscriptField, hello.AgentID, envelopeAgent)
	}

	// §4.1 step 2: the server's own ephemeral and nonce are generated PER
	// ATTEMPT. A replayed sec_hello therefore cannot produce a sec_finish
	// that verifies — T differs (§11 E3).
	curve := ecdh.X25519()
	ephSKey, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate server ephemeral: %w", err)
	}
	ephS := ephSKey.PublicKey().Bytes()
	snonce := make([]byte, secValueLen)
	if _, err := rand.Read(snonce); err != nil {
		return nil, fmt.Errorf("generate server nonce: %w", err)
	}

	serverID := s.peerIdentitySnapshot().ID
	challenge := protocol.Envelope{
		Type: secFrameChallenge,
		Result: json.RawMessage(mustMarshalRaw(map[string]interface{}{
			"type":      secFrameChallenge,
			"v":         1,
			"server_id": serverID,
			"eph_s":     base64.StdEncoding.EncodeToString(ephS),
			"snonce":    base64.StdEncoding.EncodeToString(snonce),
		})),
	}
	if err := io.writeEnvelope(challenge); err != nil {
		return nil, fmt.Errorf("write sec_challenge: %w", err)
	}

	// §4.1 step 3: one frame, one signature, under a deadline.
	data, err := io.readEnvelope()
	if err != nil {
		return nil, fmt.Errorf("read sec_finish: %w", err)
	}
	var finishEnv protocol.Envelope
	if err := json.Unmarshal(data, &finishEnv); err != nil || finishEnv.Type != secFrameFinish || finishEnv.Result == nil {
		return nil, fmt.Errorf("%w: expected one %s frame", session.ErrTranscriptUnbuilt, secFrameFinish)
	}
	var finish secFinishFrame
	if err := json.Unmarshal(finishEnv.Result, &finish); err != nil {
		return nil, fmt.Errorf("%w: sec_finish is not decodable", session.ErrTranscriptSignature)
	}
	sigA, err := base64.StdEncoding.DecodeString(finish.SigA)
	if err != nil || len(sigA) != secSigLen {
		return nil, fmt.Errorf("%w: sig_a is not a %d-byte signature", session.ErrTranscriptSignature, secSigLen)
	}

	t, err := session.BuildTranscript(session.TranscriptInput{
		MinterID: hello.MinterID,
		AgentID:  hello.AgentID,
		ServerID: serverID,
		EphA:     ephA,
		EphS:     ephS,
		CNonce:   cnonce,
		SNonce:   snonce,
	})
	if err != nil {
		return nil, err
	}

	// The pin gate BEFORE the signature: P31-06's VerifyPerPeer checks the
	// presented key against the pin byte for byte and verifies with the PINNED
	// key. A peer that presents a fresh key fails at ErrPinnedKeyMismatch and
	// never reaches a verify with its own material.
	//
	// P31-13 makes that gate reachable on FIRST CONTACT without an operator act.
	// Until this unit the pin table had exactly one production writer
	// (SetAgentSecPin, the D14 operator act), so an agent that enrolled
	// yesterday and dialled today was still refused with ErrNoPin unless someone
	// had typed its fingerprint into the pin table — which is trust-on-first-use
	// wearing a different hat: the first entity to reach the table wins.
	//
	// The enrolment record supplies the missing half. When the agent has NO
	// operator pin, the K2 it presented AT ENROLMENT is adopted as the pin, and
	// only that: a name with no enrollment record still fails ErrNoPin (unchanged
	// — this is not a TOFU fallback), and an operator pin always wins over the
	// record (an operator disagreeing with the registry is a decision, and this
	// call site is not the place to overrule it). The binding was written before
	// this agent's first sealed dial by a different surface (POST /api/v1/enroll),
	// so the key adopted here is not the key this handshake handed us.
	led := s.secLedgerOf()
	if _, lookupErr := led.pins.Lookup(hello.AgentID); lookupErr != nil && s.k2bindings != nil {
		if enrolled, ok := s.k2bindings.Lookup(hello.AgentID); ok {
			if perr := led.pins.Pin(hello.AgentID, enrolled); perr != nil {
				return nil, fmt.Errorf("adopt enrolled K2 for %s: %w", hello.AgentID, perr)
			}
			// P31-14A step 4: this is the "enrolled" origin — a pin that
			// exists because the agent's K2 was recorded at ENROLMENT, before
			// this dial. It is the distinction an operator needs when reading a
			// refusal, and the row is the only place it can live: the wire
			// answers one code for both causes, deliberately.
			led.notePinOrigin(hello.AgentID, PinSourceEnrolled)
			if fp, fok := s.k2bindings.FingerprintOf(hello.AgentID); fok {
				log.Printf("[k2-enroll] adopted ENROLLED K2 as the pin for %s (fp=%s): the binding was recorded at enrollment, before this dial",
					hello.AgentID, fp[:16])
			}
		}
	}
	if err := led.pins.VerifyPerPeer(hello.AgentID, presented, t, sigA); err != nil {
		return nil, err
	}

	// Keys: X25519 over the two ephemerals, salted with both nonces, separated
	// by T. A transcript that differs anywhere produces different keys.
	peerPub, err := curve.NewPublicKey(ephA)
	if err != nil {
		return nil, fmt.Errorf("%w: eph_a is not an X25519 public key", session.ErrTranscriptField)
	}
	shared, err := ephSKey.ECDH(peerPub)
	if err != nil {
		return nil, fmt.Errorf("ecdh: %w", err)
	}
	salt := append(append([]byte{}, cnonce...), snonce...)
	keys, err := session.DeriveKeys(session.DefaultKDF(), shared, salt, t)
	if err != nil {
		return nil, err
	}
	// P31-56 — the L3 payload keys, from the SAME shared secret and salt, under
	// three role labels. Derived here because this is the only place the ECDH
	// secret is in scope; recorded beside the L2 record. Channel 0: a direct
	// arrival has one socket and no multiplexing, so the AAD's channel field is
	// a constant the agent can reproduce.
	l3keys, err := session.DeriveRoleKeys(session.DefaultKDF(), shared, salt, t)
	if err != nil {
		return nil, err
	}

	rec := &sealedSession{agentID: recs.sealedKey, kdfName: keys.KDFName(), at: time.Now().UTC(), keys: keys}
	led.mu.Lock()
	led.sealed[recs.sealedKey] = rec
	led.mu.Unlock()

	// P31-56: the payload session, recorded on the same completed handshake and
	// dropped by every failure path below — a record that outlived a refused
	// ack would seal payloads the peer never negotiated keys for.
	//
	// P31-62: aadID is "" here BECAUSE this is the direct path — the agent and
	// the server both know the id as cfg.Name / hello.AgentID, so the empty
	// argument defaults to agentID and the AAD is built from the same string the
	// agent built it from. On a relayed channel the two differ and the record
	// carries both; see relay_sec.go.
	//
	// P31-64: the WRITER is the caller's (recs.recordL3), because a relayed
	// channel records under the composed id and must REFUSE a collision instead
	// of overwriting the live record it would reset. A refusal here is fatal to
	// this exchange: the session record is dropped and the caller answers by name.
	if err := recs.recordL3(hello, l3keys); err != nil {
		s.dropSealedSession(recs.sealedKey)
		return nil, err
	}

	// P31-14A step 3: a COMPLETED negotiation is counted here — after the
	// record is written and BEFORE the ack, so a peer that drops mid-ack still
	// counts. The negotiation did complete; reporting otherwise would make the
	// tally understate the one thing it is good for.
	s.noteNegotiatedSeal()

	// §4.1 step 4, the server's half of the exchange: it signs the same T with
	// K1 and states the label. The peer verifies it against the K1 it pinned.
	// If K1 cannot be loaded the handshake is refused rather than completed
	// one-sidedly — a session where only one party proved itself is not the
	// session this flag promises.
	k1, err := s.serverK1Identity()
	if err != nil {
		s.dropSealedSession(recs.sealedKey)
		recs.dropL3AfterFailure()
		return nil, fmt.Errorf("server identity for sec_sealed: %w", err)
	}
	sigS, err := k1.Sign(t)
	if err != nil {
		s.dropSealedSession(recs.sealedKey)
		recs.dropL3AfterFailure()
		return nil, fmt.Errorf("sign transcript with K1: %w", err)
	}
	ack := protocol.Envelope{
		Type: secFrameSealed,
		Result: json.RawMessage(mustMarshalRaw(map[string]interface{}{
			"type":       secFrameSealed,
			"v":          1,
			"server_id":  serverID,
			"server_pub": base64.StdEncoding.EncodeToString(k1.Pub),
			"sig_s":      base64.StdEncoding.EncodeToString(sigS),
			"transcript": t.Hex(),
			"kdf":        keys.KDFName(),
			"sec_state":  AgentSecStateSealed,
		})),
	}
	if err := io.writeEnvelope(ack); err != nil {
		s.dropSealedSession(recs.sealedKey)
		recs.dropL3AfterFailure()
		return nil, fmt.Errorf("write sec_sealed: %w", err)
	}

	log.Printf("[agent-sec] sealed session negotiated with %s (kdf=%s, T=%s)", hello.AgentID, keys.KDFName(), t.Hex()[:16])
	return rec, nil
}

// serverK1Identity loads (or mints once) the server's K1 for signing. The store
// directory is the one the identity document lives in, so the key lands beside
// servers.json — P31-07's §3 path, reached through the existing store rule
// (serversPath) rather than a second knob.
func (s *Server) serverK1Identity() (session.Identity, error) {
	dir := filepath.Dir(s.serversPath())
	return session.LoadOrCreateIdentity(dir, s.peerIdentitySnapshot().ID)
}

// refuseSealedHandshake answers a refused handshake on the socket that already
// exists, with the design's E6 code, and closes. One writer: the same
// refusalEnvelopePayload every other named refusal on this path uses.
//
// P31-14A step 3: this is a METHOD, not the free function it was. The counter
// has to be incremented where the refusal happens, and a function with no
// receiver cannot reach the server's state — the two ways to solve that without
// a receiver are a package-level var (P28-01's throttle globals show that cost)
// or string-matching the reason in a leaf (which puts a policy decision where it
// cannot be tested without a socket). One signature change, three call sites,
// and the classifier is co-located with the refusal it counts, so the two
// cannot drift.
func (s *Server) refuseSealedHandshake(conn *websocket.Conn, err error) {
	if conn == nil {
		return
	}
	// Classify with errors.Is against session's own taxonomy, then DISCARD the
	// error text. A count is safe; a stored or returned reason is a leak
	// (P31-14A §6.1-N4/N6: today's reason string carries both full
	// fingerprints). Nothing below reads `reason` except the existing log line.
	s.noteSealHandshake(classifySealRefusal(err))
	reason := err.Error()
	log.Printf("[agent-sec] sealed handshake REFUSED: %s", reason)
	conn.WriteMessage(websocket.TextMessage, refusalEnvelopePayload(RefusalAgentSecPinMismatch, reason))
	conn.Close()
}

// classifySealRefusal maps a refused handshake's error onto the closed bucket
// set. errors.Is, never string matching: the taxonomy is session's
// (identity.go:34-40), and a wrapped error must classify by cause.
//
// The four buckets answer four different operator questions. `other` collects
// everything whose operator action is identical (malformed frame, absent
// sec_finish, silent peer, transport fault) — splitting those would be five
// names for one remedy.
func classifySealRefusal(err error) sealRefusalKind {
	switch {
	case err == nil:
		return sealRefusalOther
	case errors.Is(err, session.ErrNoPin):
		return sealRefusalNoPin
	case errors.Is(err, session.ErrPinnedKeyMismatch):
		return sealRefusalPinMismatch
	case errors.Is(err, session.ErrTranscriptSignature):
		return sealRefusalTranscript
	default:
		return sealRefusalOther
	}
}
