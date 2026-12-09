package server

// P31-56 — THE L3 TERMINUS: this server's half of per-agent payload sealing,
// implemented to the closed P31-12D design.
//
// WHAT THIS FILE REPLACES, and why the replacement is not a refactor. Until now
// the only payload-confidentiality path was internal/crypto/e2e.go, whose key is
// sha256(operator token) — one AES-256 key for the whole fleet, a nil AAD and no
// sequence. A relay holding the token can therefore read every payload it
// forwards and replay any of them anywhere in the fleet. P31-28 measured that;
// this file is the fix the design names.
//
// THE DISPATCH RULE, which is the mechanism that makes a silent downgrade
// structurally impossible (P31-12D §4.2):
//
//	does a sealedL3Session exist for this agent?
//	  yes → the frame is L3. It opens under the agent's own k_c2s, or it is
//	        DROPPED. There is no second attempt under the shared token.
//	  no  → today's posture path, byte-identical (the shared token when E2E is
//	        active, passthrough when it is not).
//
// Key choice is a function of a SESSION RECORD, never of configuration. A fresh
// process, a restored registry row, or a stale --payload-seal flag cannot
// produce L3 cipher that was never negotiated, because the record is only
// written inside a completed handshake in the same package (agent_sec.go) and
// is dropped on teardown and revocation.
//
// THERE IS NO RETRY LADDER. `openL3Payload` returns one error and the caller
// refuses the frame. The absence of a fallback is the property, so it is
// asserted by a cell rather than left as a comment: a fallback would make
// "wrong key" indistinguishable from "cleartext", which P23-14 already treats
// as a defect class.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// payloadSealV0 and payloadSealV1 are the closed set of `payload_seal` values
// P31-12D §7.2 defines, plus the empty string for "nothing was negotiated".
const (
	// PayloadSealNone is the value for a row where no payload posture was
	// negotiated at all: relay/peer rows, pre-handshake rows. It is "" rather
	// than a word because the design fixes the vocabulary and a second
	// spelling of "none" is how a field starts meaning two things.
	PayloadSealNone = ""
	// PayloadSealV0 is the shared operator token — the pre-P31-12D posture.
	PayloadSealV0 = "v0"
	// PayloadSealV1 is the per-agent L3 keys.
	PayloadSealV1 = "v1"
)

// sealedL3Session is one agent's live L3 keys. It sits BESIDE sealedSession
// rather than growing it: the P31-10 cells read sealedSession's exact shape,
// and a session with L3 keys is a strictly larger claim than one without.
type sealedL3Session struct {
	// agentID is the record's MAP KEY and the id every operator surface can
	// look up: the bare name on a direct channel, relay/<link>/<name> on a
	// relayed one. It is also the id the ledger's replay audit names.
	agentID string
	// aadID is the agent_id the AAD MUST carry — a DIFFERENT value from
	// agentID on a relayed channel (P31-62 §2.2). The agent builds its own
	// AAD from cfg.Name (internal/agent/agent.go:419 hardcodes it) and cannot
	// know the composed id this server assigns to its channel, so the record
	// has to carry both: the addressable id for the registry, the ledger and
	// the log, and the bare id for L3AAD/SealL3/OpenL3.
	//
	// One field for both is the failure this pair exists to prevent: the
	// server would build L3AAD("relay/<link>/<name>", …) while the agent
	// built L3AAD("<name>", …), every relayed frame would fail its GCM tag,
	// and the symptom would be "L3 does not work on relays" with no refusal
	// that names the cause. Empty is never stored: it defaults to agentID.
	aadID   string
	at      time.Time
	kdfName string
	keys    *session.L3RoleKeys
	// ledger is this agent's inbound seq state, one per direction. It lives
	// with the keys because both die together: a counter that outlived its
	// keys would be a replay hole, and keys without a counter cannot detect
	// one.
	ledger *session.L3Ledger
	// channelID is the id this session's frames are bound to in the AAD. It is
	// 0 on the direct path (one socket, no multiplexing) AND 0 on a relayed
	// channel (P31-62 §2.3 / M6): the agent cannot learn its relay channel
	// number, and a number supplied by the relay would be adversary-chosen,
	// which is not a binding. What binds a relayed frame is the KEY — one
	// channel runs one handshake, so channel A's frames cannot open under
	// channel B's record, and the exactly-next ledger covers replay inside a
	// channel. Recorded rather than passed at each call site so the AAD cannot
	// be built from a frame's claim.
	channelID uint32
	// outMu serialises allocate-seq → seal → write for the server→agent
	// direction. outSeq is the last seq handed out; frames start at 1.
	outMu  sync.Mutex
	outSeq uint64
	// transport is the ONE thing that makes this record MORE than a map entry:
	// the connection that negotiated it. P31-71 — the floor asks whether an id
	// has a LIVE payload session, and "present in s.sec.l3" answers a different
	// question. The two admission paths ask it with the transport they are about
	// to admit, and a record installed by a transport that is gone (a failed
	// sec_sealed write leaves one: P31-68 B4b) can never match a NEW arrival's
	// handle — so a stale record stops satisfying the floor without anyone
	// having to drop it. Ownership is recorded ONCE, at install, and read
	// through l3SessionLiveFor; there is no second map that could disagree with
	// this one, because the fact lives on the record itself.
	//
	// nil means "installed without a transport" (fixtures, and any future
	// non-transport writer): such a record is never live for an arrival, which
	// is the fail-closed reading of "nobody has shown me the socket".
	transport Conn
}

// recordL3Session installs an agent's L3 session. Called ONLY from the
// handshake, inside this package — the keys are unexported on the record and
// there is no exported setter, which is §4.2 mechanism 4: no config loader or
// API path can populate a crypto field.
//
// transport is the connection the handshake ran on. P31-71: it is recorded WITH
// the keys, in the same critical section, so a record is never momentarily
// unowned and there is no second structure that could disagree about which
// transport a session belongs to. The floor reads it through
// l3SessionLiveFor. nil is only for fixtures and for a future writer with no
// transport to name; such a record is never live for an arriving peer.
//
// agentID is the ADDRESSABLE id (the map key, the ledger's audit name and the
// registry id). aadID is the id the AAD must carry, which differs on a relayed
// channel: the agent seals with its bare cfg.Name and this server addresses the
// channel as relay/<link>/<name>. An empty aadID DEFAULTS to agentID, which is
// exactly right for the direct path — that is why the four pre-P31-62 call
// sites pass "" and change no behaviour (Go has no default arguments, so the
// argument is written out; the MEANING is unchanged).
func (s *Server) recordL3Session(agentID string, keys *session.L3RoleKeys, channelID uint32, aadID string, transport Conn) {
	if agentID == "" || keys == nil {
		return
	}
	if aadID == "" {
		aadID = agentID
	}
	led := s.secLedgerOf()
	led.mu.Lock()
	defer led.mu.Unlock()
	if led.l3 == nil {
		led.l3 = make(map[string]*sealedL3Session)
	}
	led.l3[agentID] = &sealedL3Session{
		agentID:   agentID,
		aadID:     aadID,
		at:        time.Now().UTC(),
		kdfName:   keys.KDFName(),
		keys:      keys,
		ledger:    session.NewL3Ledger(agentID, channelID),
		channelID: channelID,
		transport: transport,
	}
}

// recordL3SessionIfAbsent is recordL3Session with the overwrite REMOVED: it
// installs the record only when the key is free and reports whether it did.
//
// The two callers want different semantics, and that difference is the design
// rather than an accident (P31-62 §2.5):
//
//   - the DIRECT path (agent_sec.go:509) overwrites, because a reconnecting
//     direct agent re-handshakes on a fresh socket and its old keys and ledger
//     MUST be replaced — a surviving ledger would refuse the first honest frame
//     of the new session as a replay;
//   - the RELAYED path refuses a collision, because two channels claiming one
//     composed id on one link are two sessions for one principal, and the
//     second install would reset the first channel's keys and ledger while that
//     channel is still live — its next frame would fail its tag and read as a
//     forgery.
//
// One function with an absence policy, not two writers: the map, the ledger
// constructor and the aadID defaulting stay in one place, so the two paths
// cannot drift on what a record IS while differing on whether it may replace.
func (s *Server) recordL3SessionIfAbsent(agentID string, keys *session.L3RoleKeys, channelID uint32, aadID string, transport Conn) bool {
	if agentID == "" || keys == nil {
		return false
	}
	if aadID == "" {
		aadID = agentID
	}
	led := s.secLedgerOf()
	led.mu.Lock()
	defer led.mu.Unlock()
	if led.l3 == nil {
		led.l3 = make(map[string]*sealedL3Session)
	}
	if _, exists := led.l3[agentID]; exists {
		return false
	}
	led.l3[agentID] = &sealedL3Session{
		agentID:   agentID,
		aadID:     aadID,
		at:        time.Now().UTC(),
		kdfName:   keys.KDFName(),
		keys:      keys,
		ledger:    session.NewL3Ledger(agentID, channelID),
		channelID: channelID,
		transport: transport,
	}
	return true
}

// l3Session returns the record for agentID, or nil. Read under the ledger's
// existing mutex — no new lock, no lock-order question.
//
// PRESENCE, NOT LIVENESS. This is the record's existence question and it is the
// right one for every CRYPTO reader (which key opens this frame). It is NOT the
// question a floor may ask: a record can outlive the transport that negotiated
// it (P31-68 B4b), so an admission gate that reads this function admits a peer
// holding nothing. The gate reads l3SessionLiveFor instead — P31-71.
func (s *Server) l3Session(agentID string) *sealedL3Session {
	if s.sec == nil {
		return nil
	}
	s.sec.mu.RLock()
	defer s.sec.mu.RUnlock()
	return s.sec.l3[agentID]
}

// l3SessionLiveFor is THE liveness predicate: it returns agentID's record only
// when that record was installed by the transport now asking about it.
//
// This is the second half of "does this id have a live payload session". The
// first half is presence, which l3Session answers; presence alone is a posture
// bypass, because a record whose transport is gone (the failed-sec_sealed arm
// leaves one — P31-68 B4b, fixed separately by P31-72) would admit a peer that
// holds no keys at all.
//
// WHY TRANSPORT IDENTITY AND NOT `s.conns`. The conns entry is written at
// REGISTRATION, and the floor runs BEFORE registration on both paths
// (server_ws.go:457, relay_ws.go:959) — so a conns-based test refuses every
// honest peer the moment the fix ships, and the control cell says so. Identity
// of the negotiating transport is available at exactly the moment the record is
// installed (the handshake is holding it), so it is recorded there, once
// (recordL3Session / recordL3SessionIfAbsent), and read here. There is no
// parallel map: the fact lives on the record.
//
// A record with a nil transport (fixtures, or a writer with no socket to name)
// is never live for an arrival: "nobody showed me the socket" fails closed.
func (s *Server) l3SessionLiveFor(agentID string, transport Conn) *sealedL3Session {
	rec := s.l3Session(agentID)
	if rec == nil || transport == nil || rec.transport == nil {
		return nil
	}
	if rec.transport != transport {
		return nil
	}
	return rec
}

// dropL3Session forgets an agent's L3 keys and its ledger. Teardown and
// revocation both call it: a revoked agent whose keys survived is the F3 class
// (the record says terminated, the session keeps running), and a stale record
// would keep a plaintext row labelled v1.
func (s *Server) dropL3Session(agentID string) bool {
	if s.sec == nil {
		return false
	}
	s.sec.mu.Lock()
	defer s.sec.mu.Unlock()
	if _, ok := s.sec.l3[agentID]; !ok {
		return false
	}
	delete(s.sec.l3, agentID)
	return true
}

// dropL3SessionOwnedBy is dropL3Session under the P28-14 ownership rule: it
// forgets agentID's record only when that record's NEGOTIATING TRANSPORT is
// `owner`.
//
// The transport is the record's own identity token — P31-71 recorded it at
// install time for exactly this kind of question ("is this record backed by the
// arrival asking about it?") — so a teardown can tell its OWN keys from a live
// replacement's without inventing a second map or a second lock.
//
// P31-78 needed this because a channel that completed an exchange and never
// registered has no conns entry to be "owned" by: the P28-14 test used at the
// conns/connWriteMu maps cannot answer for it. Testing and deleting in ONE
// critical section is the property the conns-side `owned` capture gets from
// s.mu, and a check-then-drop a few lines apart would be a window in which a
// replacement installs a record this teardown then deletes.
func (s *Server) dropL3SessionOwnedBy(agentID string, owner Conn) bool {
	if s.sec == nil || agentID == "" || owner == nil {
		return false
	}
	s.sec.mu.Lock()
	defer s.sec.mu.Unlock()
	rec, ok := s.sec.l3[agentID]
	if !ok || rec.transport == nil || rec.transport != owner {
		return false
	}
	delete(s.sec.l3, agentID)
	return true
}

// AgentPayloadSeal reports what THIS agent's payloads are sealed with, in the
// closed vocabulary. It mirrors AgentSecState's liveness rule exactly: a record
// whose transport is gone is not a live posture, so a stale entry never
// promotes a row.
//
// "" means nothing was negotiated. "v0" means the shared operator token is what
// a reading relay would need. "v1" means the per-agent L3 keys, which the relay
// does not hold. The distinction is the whole point: v0 on a row is now a
// visible per-agent security debt instead of an invisible fleet-wide one.
func (s *Server) AgentPayloadSeal(agentID string) string {
	if rec := s.l3Session(agentID); rec != nil {
		s.mu.RLock()
		_, live := s.conns[agentID]
		s.mu.RUnlock()
		if live {
			return PayloadSealV1
		}
		return PayloadSealNone
	}
	// No L3 record: the payload posture is whatever the shared-token path is
	// doing, which is only a posture for an agent that is actually connected.
	s.mu.RLock()
	_, live := s.conns[agentID]
	s.mu.RUnlock()
	if !live {
		return PayloadSealNone
	}
	if s.e2eMgr != nil && s.e2eMgr.IsActive() {
		return PayloadSealV0
	}
	return PayloadSealNone
}

// l3RefusalLog is declared in refusal_log.go beside the other bounded classes;
// this file only carries the class name through to it.

// decryptAgentPayloadL3 is the terminus dispatch: L3 first when a record
// exists, the shared-token posture otherwise.
//
// returnL3 reports whether the returned plaintext came from L3, so a caller can
// distinguish "opened under per-agent keys" from "opened under the fleet token"
// without re-deriving the decision.
func (s *Server) decryptAgentPayloadL3(agentID string, data []byte) (plain []byte, l3 bool, err error) {
	rec := s.l3Session(agentID)
	if rec == nil {
		p, _, derr := s.decryptAgentPayload(data)
		return p, false, derr
	}

	seq, serr := session.L3FrameSeq(data)
	if serr != nil {
		l3Refusals.refused(l3RefusalClass, agentID)
		return nil, true, serr
	}
	// Check WITHOUT committing: a frame that fails to open must not burn its
	// seq, or a forged frame at n+1 would wedge the channel by consuming n+1.
	if cerr := rec.ledger.Check(session.DirC2S, seq); cerr != nil {
		// ONLY AN AUTHENTIC FRAME MAY FAIL THE LINK.
		//
		// A seq fault means "injector or desync", and the design's answer is to
		// close. But the seq is read from the frame's own cleartext prefix, so
		// an attacker can claim ANY seq — and if a claim were enough to close a
		// link, the cheapest attack on this server would be one garbage frame
		// per link. So the frame must first PROVE it is the traffic we are
		// talking about: if it opens under the session key at the seq it
		// declared, it is authentic and genuinely out of order, and the link
		// fails. If it does not open, it is a forgery and only the frame dies.
		//
		// This does not weaken replay protection: a replayed frame IS authentic
		// (it opened once), so it still fails the link. It only stops a party
		// with no key from taking the link down.
		if _, probe := session.OpenL3(rec.keys.AgentKey(), rec.aadID, rec.channelID, seq,
			session.DirC2S, session.L3OriginAgent, data); probe != nil {
			l3Refusals.refused(l3RefusalClass, agentID)
			return nil, true, probe
		}
		if session.ClassifyL3(cerr) == session.L3FailLink {
			// A reuse or a gap in AUTHENTIC traffic is an injector or a desynced
			// pair. The LINK dies, and the local audit names every field —
			// nothing diagnostic goes to the peer, which is mid-attack.
			log.Printf("[l3] FAILING LINK for agent %q channel %d dir %d origin %d expected-next %d observed %d: %v",
				agentID, rec.channelID, session.DirC2S, session.L3OriginAgent,
				rec.ledger.NextExpected(session.DirC2S), seq, cerr)
			return nil, true, &l3LinkFault{err: cerr, agentID: agentID, channelID: rec.channelID,
				dir: session.DirC2S, origin: session.L3OriginAgent,
				expected: rec.ledger.NextExpected(session.DirC2S), observed: seq}
		}
		l3Refusals.refused(l3RefusalClass, agentID)
		return nil, true, cerr
	}

	body, oerr := session.OpenL3(rec.keys.AgentKey(), rec.aadID, rec.channelID, seq, session.DirC2S, session.L3OriginAgent, data)
	if oerr != nil {
		// NO FALLBACK. One attempt, one answer. A frame sealed under the
		// shared token while a v1 record exists lands here and is dropped.
		l3Refusals.refused(l3RefusalClass, agentID)
		return nil, true, oerr
	}
	rec.ledger.Commit(session.DirC2S, seq)
	return body, true, nil
}

// l3LinkFault is the typed reason a link must close. It is separate from a
// plain frame rejection because the callers treat the two differently and only
// one of them is allowed to touch the socket.
//
// It carries all five audit fields — agent, channel, dir, expected, observed —
// and renders them in Error(), so an operator reading the log line and a cell
// asserting on the error read the SAME facts. The expected value is captured at
// fault time rather than re-read later: by the time anything formats this, the
// ledger may have moved.
type l3LinkFault struct {
	err       error
	agentID   string
	channelID uint32
	dir       byte
	origin    byte
	expected  uint64
	observed  uint64
}

func (e *l3LinkFault) Error() string {
	return fmt.Sprintf("l3 link fault: agent %q channel %d dir %d origin %d expected-next %d observed %d: %v",
		e.agentID, e.channelID, e.dir, e.origin, e.expected, e.observed, e.err)
}

func (e *l3LinkFault) Unwrap() error { return e.err }

// isL3LinkFault reports whether err requires the socket to close.
func isL3LinkFault(err error) bool {
	var f *l3LinkFault
	return errors.As(err, &f)
}

// sendAgentFrame is the ONE agent-ward write, and it exists for the atomicity
// P31-12D §3.3 names as the most likely way to ship a unit that passes its
// tests and dies under load:
//
//	allocate seq → seal → write, under ONE lock per hop.
//
// Splitting those three across a mutex boundary lets two goroutines take
// sequential seqs and then write them out of order, which the peer's
// exactly-next ledger correctly reads as a gap and kills the link over. So the
// lock here is not protecting a counter; it is protecting the ORDER OF BYTES ON
// THE SOCKET, which is the property the ledger checks.
//
// The posture path is unchanged and unreordered (it has no seq): when no L3
// record exists this is byte-identical to writeEncryptedJSON.
// P31-131F: the KEY DECISION is not made here any more. It is sealAgentWard's
// (agent_ward.go), on the peer's FACTS. This function's body used to open
// `rec := s.l3Session(agentID)` — "some record exists for this id" — and seal
// under it, which is a second resolver of the question agent_ward.go:225
// answers. It is the wrong question for the peer standing on this socket
// whenever the record's negotiating transport is not this one (the
// update-promotion window, server_ws.go:65, and any record residue): the peer
// opens L3 FIRST with no fleet fallback (agent.go openInboundFrame, pinned by
// TestP3167_NoFleetFallbackAfterRecord), so a frame sealed under a record it
// does not own is a tag failure that kills the link. l3SessionLiveFor is the
// question, and l3OwnerOf maps the *directConn wrapper this path is handed back
// onto the raw socket the record stores.
//
// proven: true is a measurement, not an opinion: with the posture active,
// reaching any call site of this function requires the arrival's first frame to
// have opened under the posture key — a plaintext TEXT hello is refused before
// the record question is ever asked (server_ws.go:250-262). With the posture
// inactive the fact is never consulted.
//
// The posture path is unchanged and unreordered (it has no seq): when no L3
// record is live for this peer this is byte-identical to writeEncryptedJSON.
func (s *Server) sendAgentFrame(agentID string, conn Conn, env protocol.Envelope) error {
	// The deliver closure carries the two transport properties this path owns,
	// and the writer calls it exactly once, inside rec.outMu on the L3 arm, so
	// "allocate seq → seal → write under ONE lock per hop" is sealAgentFrameFor's
	// and is not re-expressed here.
	_, err := s.sealAgentWard(
		directPeer{agentID: agentID, transport: conn, proven: true},
		env,
		func(msgType int, payload []byte) error {
			if msgType == websocket.TextMessage {
				// E2E inactive: plain JSON envelope, written through WriteJSON
				// so transport shims and test conns keep their reply hooks
				// firing (P28-20's regression note).
				return conn.WriteJSON(env)
			}
			// P31-56: the binary path goes through writeAgentFrameLocked, NOT
			// a bare conn.WriteMessage. That helper is where writeMuProbe
			// fires, and TestP2820 asserts every agent-ward binary write names
			// the mutex guarding its socket — a write that skips it is an
			// unreported unlocked writer as far as the probe (and so the cell)
			// can tell.
			return s.writeAgentFrameLocked(agentID, conn, msgType, payload)
		},
	)
	return err
}

// sealAgentFrameFor is the ONE agent-ward KEY DECISION, expressed as a deliver
// callback instead of a socket, so a caller that must carry the bytes somewhere
// other than a direct write (the relay leg's forward_refused control frame)
// asks the same author instead of re-deciding.
//
// P31-122S (F1, the relay-leg wrong-key seal). The relay leg used to author the
// agent's copy with encryptAgentFrame — the FLEET key, unconditionally — while
// admitting the channel on `composedID() != ""`. That is the wrong key for
// exactly the peer the composed id describes: a peer with a live L3 record
// opens L3 FIRST and has no fleet fallback (agent.go openInboundFrame, pinned
// by TestP3167_NoFleetFallbackAfterRecord). Measured at 5766688: the
// fleet-sealed refusal reached such an agent, its L3FrameSeq read the AEAD
// header as a sequence number, the ledger rejected it, and the agent tore the
// link down before selecting a key — the refusal was the thing that killed the
// connection. `rec != nil` therefore means SEAL UNDER THE RECORD, and there is
// no path here that falls back to the fleet key for a record-holding peer.
//
// The lock discipline is sendAgentFrame's and is why this is a callback rather
// than a byte-returning helper: allocate-seq → seal → deliver happens under
// rec.outMu, because the property the ledger checks is the ORDER OF BYTES on
// the socket. A caller that sealed here and delivered later could hand a later
// seq the earlier slot.
//
// rec == nil is the fleet arm — a peer with no record, which the posture seals
// or writes plaintext exactly as before. plain is the caller's already-marshalled
// envelope (sendAgentFrame marshals before deciding); nil marshals it here.
func (s *Server) sealAgentFrameFor(rec *sealedL3Session, deliver func(msgType int, payload []byte) error, env protocol.Envelope, plain []byte) error {
	if rec == nil {
		mt, payload, err := s.encryptAgentFrame(env)
		if err != nil {
			return err
		}
		return deliver(mt, payload)
	}
	if plain == nil {
		var err error
		if plain, err = json.Marshal(env); err != nil {
			return err
		}
	}
	rec.outMu.Lock()
	defer rec.outMu.Unlock()
	rec.outSeq++
	sealed, err := session.SealL3(rec.keys.ServerKey(), rec.aadID, rec.channelID, rec.outSeq,
		session.DirS2C, session.L3OriginServer, plain)
	if err != nil {
		return err
	}
	// Delivered while the lock is still held: see the doc comment.
	return deliver(websocket.BinaryMessage, sealed)
}
