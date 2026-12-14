package server

// P31-62 §2.1/§2.2 — COMPOSING A RELAYED CHANNEL'S L3 RECORD KEY.
//
// THE PROBLEM, in one sentence: a relayed channel has two names that are not
// interchangeable, and only one of them can be the AAD.
//
//	name                  relay/<link>/<name>        who can build it
//	------------------    ----------------------    ---------------------------------
//	bare (agent_id)       —                         the AGENT, from cfg.Name
//	composed              the record key            the SERVER, from the link it rode
//
// The agent seals its own frames against L3AAD(cfg.Name, …) — agent.go:419
// hardcodes it, and nothing on the wire tells the agent the id the server
// composes for its channel. So the record must be keyed by the composed id
// (unique per link: two links each carrying a "victim" are two principals) and
// must carry the BARE id as its AAD value. One field for both is the failure
// mode: the server builds L3AAD("relay/<link>/<name>") while the agent built
// L3AAD("<name>"), every relayed frame fails its GCM tag, and the symptom is
// "L3 does not work on relays" with no refusal that names the cause.
//
// WHY COMPOSE AT HANDSHAKE rather than write under the bare name and rename at
// registration (P31-40 Step 6's shape): the offer arrives on a concrete
// *relaySession, so session.relayID is in scope the moment the hello is
// consumed. The composed id is therefore known BEFORE registration, which
// removes the rename window entirely and leaves recordSealedState a no-op.
//
// WHAT THIS FILE DOES NOT DO: it derives nothing, holds no key, reads no bytes.
// The keys it records are the ones negotiateSealedHandshake derived — this is
// the naming decision applied to a completed exchange, nothing more.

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

// RefusalRelayChannelAlreadySealed is the answer a SECOND handshake for an
// already-recorded composed id gets (P31-62 §2.5).
//
// Why refuse instead of overwrite: two channels claiming one name on one link
// are two sessions for one principal. The second install would reset the
// first's keys and ledger, and the first channel's very next frame — sealed
// under the keys IT negotiated — would fail its tag and read as a forgery. The
// first channel keeps its record and its ledger; the second is answered by name
// and its channel released.
//
// The code is its own name, not a FORWARD_* member: those describe admission
// policy decisions, and this one is a crypto-state collision on a channel that
// may already be admitted.
const RefusalRelayChannelAlreadySealed = "RELAY_CHANNEL_ALREADY_SEALED"

// relayedL3ID composes the record key for a relayed channel: relay/<link>/<name>.
//
// It is the SAME composition relay_ws.go:829 performs at registration and
// internal/relay/relay.go:74-76 performs for the relay's own client id, so the
// record, the registry row and the topology view cannot disagree about what a
// channel is called.
func relayedL3ID(relayID, bareName string) string {
	return relayIDPrefix + relayID + "/" + bareName
}

// recordRelayedL3Session installs the L3 record for a relayed channel at the
// point its handshake completed — after sec_finish verified, before the
// registration is read. It is the relayed path's ONLY writer of an L3 record;
// the direct path keeps agent_sec.go:509.
//
// Called with the facts the handshake produced: the link the offer rode, the
// hello it verified, and the role keys derived from the same ECDH secret. The
// returned id is the composed map key, which is also what dropL3Session and the
// relayed teardown must use.
//
// AAD id, channel id: the AAD carries the BARE name the agent sealed against
// (hello.AgentID), and channel_id 0 (§2.3 / M6) — the agent cannot learn its
// relay channel number, and a number the relay supplies is a value the
// adversary chooses, not a binding. What binds the frame is the KEY: one
// channel runs one handshake, so channel A's frames cannot open under channel
// B's record, and the exactly-next ledger covers replay inside a channel.
func (s *Server) recordRelayedL3Session(relayID string, hello secHelloFrame, keys *session.L3RoleKeys, transport Conn) (string, error) {
	if relayID == "" || hello.AgentID == "" || keys == nil {
		return "", fmt.Errorf("relayed L3 record for link %q agent %q: incomplete handshake facts", relayID, hello.AgentID)
	}
	composed := relayedL3ID(relayID, hello.AgentID)
	if !s.recordL3SessionIfAbsent(composed, keys, 0, hello.AgentID, transport) {
		return composed, &ForwardRefusalError{
			Code:    RefusalRelayChannelAlreadySealed,
			AgentID: composed,
			Reason: fmt.Sprintf("link %s already holds an L3 record for %q: a second channel claiming the same name is a second session for one principal, and installing it would reset the first channel's keys and ledger — the first channel keeps them",
				relayID, hello.AgentID),
		}
	}
	return composed, nil
}

// ---------------------------------------------------------------------------
// P31-62 §9 STEP 3 — THE TRANSPORT.
//
// The record (P31-63) is a contract with no way to be produced. This half is
// the exchange that produces it on a live relayed channel: the two verbs a
// virtualConn does not have (a fleet-sealed write, a one-slot read), the
// channel's place in the pre-registration sequence (secPhase), and the
// goroutine the read loop must never become.
//
// The exchange itself is NOT re-implemented here: negotiateSealedHandshakeOver
// is the direct path's own body, parameterised by secHandshakeIO. One pin gate,
// one transcript, one derivation. What differs is only where the bytes go and
// where the completed record is written.
// ---------------------------------------------------------------------------

const (
	// secPhaseHandshaking: an offer was read on this channel and the answer is
	// being built. Frames arriving now belong to the exchange, never to the
	// arrival dispatch.
	secPhaseHandshaking = "handshaking"
	// secPhaseSealedPendingRegistration: the finish verified and the L3 record
	// is installed; the registration frame has not arrived yet. Cleared when
	// admission completes.
	secPhaseSealedPendingRegistration = "sealed-pending-registration"
)

var (
	// errRelayHandshakeAborted is the read slot's answer when the channel the
	// exchange belongs to is gone. It is NOT a refusal: nothing is written to
	// the peer, because the peer it would address no longer has a channel.
	errRelayHandshakeAborted = errors.New("relayed handshake aborted: the channel it belonged to was torn down")
	// errRelayHandshakeQuiet is the read slot's answer when the peer offered and
	// then said nothing. secHandshakeTimeout bounds it, the same 10s the direct
	// path arms on its socket.
	errRelayHandshakeQuiet = errors.New("relayed handshake timed out waiting for sec_finish")
)

// secHandshake is ONE exchange attempt on a channel: a one-slot delivery
// channel and a teardown signal. One per offer; never reused.
//
// The slot is depth 1 and delivery is NON-BLOCKING, the same discipline
// internal/relay/mux.go:302-309 uses for a channel's upstream buffer: a
// blocking send here runs on the SESSION READ LOOP, so a peer that floods the
// channel while the exchange is mid-flight would stall every other channel on
// the link instead of losing its own frame.
type secHandshake struct {
	finish chan []byte
	done   chan struct{}
	once   sync.Once
}

func newSecHandshake() *secHandshake {
	return &secHandshake{finish: make(chan []byte, 1), done: make(chan struct{})}
}

// deliver hands one handshake frame to the exchange. False means the slot was
// full and the frame was DROPPED — reported by the caller, never blocked on.
func (h *secHandshake) deliver(p []byte) bool {
	select {
	case h.finish <- p:
		return true
	default:
		return false
	}
}

// stop releases the exchange's reader. Idempotent: every teardown site may call
// it, and the handshake's own exit may too.
func (h *secHandshake) stop() { h.once.Do(func() { close(h.done) }) }

// pending reports whether the exchange is still waiting for a frame.
func (h *secHandshake) pending() bool {
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

// secHandshakeIO is the transport the sealed exchange rides. Two verbs, because
// those are exactly the two the relayed channel cannot supply from its socket:
// the DIRECT path writes a plaintext TextMessage (its agent reads raw) and
// reads with a socket deadline; a relayed channel writes FLEET-SEALED bytes
// (its agent decrypts everything inbound, P31-62 §6.2) and reads from the
// session read loop's slot.
type secHandshakeIO interface {
	// writeEnvelope writes one handshake envelope to the peer.
	writeEnvelope(env protocol.Envelope) error
	// readEnvelope returns the peer's next handshake frame, already opened.
	readEnvelope() ([]byte, error)
}

// secHandshakeRecords names where a completed exchange is installed and how it
// is undone when the exchange cannot be finished.
type secHandshakeRecords struct {
	// sealedKey is the id the L2 session record is keyed by.
	sealedKey string
	// recordL3 installs the payload keys. A non-nil error is fatal to the
	// exchange and is returned to the caller as the refusal reason.
	recordL3 func(hello secHelloFrame, keys *session.L3RoleKeys) error
	// dropL3, when set, removes what recordL3 installed. The relayed path sets
	// it: a record whose ack never reached the peer is keys without a
	// negotiated transport. The direct path leaves it nil, which is exactly
	// today's behaviour (M9 remains P31-62 Step 6's deliverable).
	dropL3 func()
}

func (r secHandshakeRecords) dropL3AfterFailure() {
	if r.dropL3 != nil {
		r.dropL3()
	}
}

// directSecIO is the direct arrival's transport: the bytes the shipped direct
// agent reads, written exactly as before this unit (plaintext TextMessage), and
// one socket read under the handshake deadline.
type directSecIO struct{ conn *websocket.Conn }

func (d directSecIO) writeEnvelope(env protocol.Envelope) error {
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return d.conn.WriteMessage(websocket.TextMessage, data)
}

func (d directSecIO) readEnvelope() ([]byte, error) {
	_ = d.conn.SetReadDeadline(time.Now().Add(secHandshakeTimeout))
	_, data, err := d.conn.ReadMessage()
	_ = d.conn.SetReadDeadline(time.Time{})
	return data, err
}

// writeSealed is the ONE sealed write for a relayed channel: marshal, seal under
// the fleet posture, write on the channel. No call site seals by hand.
//
// Fleet-sealed and not L3-sealed on purpose: the handshake's frames precede the
// record, and the agent's read loop opens every inbound frame under the fleet
// key until sec_sealed gives it the L3 keys (P31-62 §6.2).
func (s *Server) writeSealed(vc *virtualConn, v any) error {
	env, ok := v.(protocol.Envelope)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("marshal sealed frame: %w", err)
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("sealed frame is not an envelope: %w", err)
		}
	}
	msgType, payload, err := s.encryptAgentFrame(env)
	if err != nil {
		return err
	}
	return vc.WriteMessage(msgType, payload)
}

// relayedSecIO is a relayed channel's transport.
type relayedSecIO struct {
	s  *Server
	vc *virtualConn
	h  *secHandshake
}

func (r relayedSecIO) writeEnvelope(env protocol.Envelope) error {
	return r.s.writeSealed(r.vc, env)
}

// readEnvelope blocks the HANDSHAKE GOROUTINE (never the read loop) on the
// one-slot channel, and gives up on the aborted channel or the timeout.
func (r relayedSecIO) readEnvelope() ([]byte, error) {
	timer := time.NewTimer(secHandshakeTimeout)
	defer timer.Stop()
	select {
	case p := <-r.h.finish:
		return p, nil
	case <-r.h.done:
		return nil, errRelayHandshakeAborted
	case <-timer.C:
		return nil, errRelayHandshakeQuiet
	}
}

// deliverFinish hands one payload to this channel's live exchange. It is the
// read loop's verb, so it is non-blocking and reports the drop.
func (vc *virtualConn) deliverFinish(p []byte) bool {
	vc.secMu.Lock()
	h := vc.sec
	vc.secMu.Unlock()
	if h == nil {
		return false
	}
	return h.deliver(p)
}

// abort is the teardown verb for a channel's exchange: the reader is released
// and the phase is cleared, so nothing that outlives the channel keeps a
// goroutine — or the key material it is holding — alive.
func (vc *virtualConn) abort() {
	vc.secMu.Lock()
	h := vc.sec
	vc.sec = nil
	vc.secPhase = ""
	vc.secMu.Unlock()
	if h != nil {
		h.stop()
	}
}

// phase reports the channel's state in the pre-registration exchange.
func (vc *virtualConn) phase() string {
	vc.secMu.Lock()
	defer vc.secMu.Unlock()
	return vc.secPhase
}

// clearPhase returns the channel to the ordinary path (admission completed).
func (vc *virtualConn) clearPhase() {
	vc.secMu.Lock()
	vc.secPhase = ""
	vc.secMu.Unlock()
}

// composedID is the L3 record key this channel's handshake installed.
func (vc *virtualConn) composedID() string {
	vc.secMu.Lock()
	defer vc.secMu.Unlock()
	return vc.secComposed
}

// boundName is the BARE name the completed exchange PROVED on this channel:
// the sec_hello.agent_id the transcript T was built from and the peer's K2
// signature verified over. "" means this channel never completed an exchange,
// so there is no proven name to bind a registration to.
//
// P31-76. This is the one name the channel's key material belongs to. Every
// other spelling — the guard's peek, the record key, the id registration
// composes, the id teardown drops — must derive from it, and the registration
// arm refuses any frame whose declared name is not this one.
func (vc *virtualConn) boundName() string {
	vc.secMu.Lock()
	defer vc.secMu.Unlock()
	return vc.secBound
}

// carryDecision reports the channel's recorded carry disposition. decided=false
// means no site has asked yet — the caller asks once (relayedChannelCarries) and
// every site after it reads the same answer.
func (vc *virtualConn) carryDecision() (decided, carries bool) {
	vc.secMu.Lock()
	defer vc.secMu.Unlock()
	return vc.carrySet, vc.carryAll
}

// carryKey is the id the recorded disposition was decided UNDER. decided=false
// (carrySet false) means no id: empty.
//
// P31-76 records the key beside the answer because "the answer cannot be
// re-derived" and "the answer cannot be re-derived FROM ANOTHER KEY" are
// different claims, and only the second one is the defect. A cell can now assert
// which key the channel's one answer came from instead of inferring it from
// which name the fixture happened to pass.
func (vc *virtualConn) carryKey() string {
	vc.secMu.Lock()
	defer vc.secMu.Unlock()
	return vc.carryDecidedUnder
}

// recordCarryDecision records the channel's carry disposition and the id it was
// decided under. First write wins: the question is answered once per channel so
// a later site cannot reach the opposite conclusion from a different key
// (P31-74 / P31-68 B1), and the key is kept so the provenance is a fact on the
// channel rather than an assumption about the call order (P31-76).
func (vc *virtualConn) recordCarryDecision(carries bool, key string) {
	vc.secMu.Lock()
	if !vc.carrySet {
		vc.carrySet = true
		vc.carryAll = carries
		vc.carryDecidedUnder = key
	}
	vc.secMu.Unlock()
}

// isSecHandshakeFrame reports whether a frame type belongs to the sealed
// exchange rather than to the agent's application protocol. Such a frame is
// NEVER an arrival: admitting one mints an identity out of a signature
// (P31-62 §6.3), which is the phantom this unit's negative control pins.
func isSecHandshakeFrame(t string) bool {
	switch t {
	case secFrameHello, secFrameChallenge, secFrameFinish, secFrameSealed:
		return true
	}
	return false
}

// openHandshakeFrame opens a frame that belongs to an exchange. It is the FLEET
// key ONLY: an L3 record cannot exist yet (it is written after the finish
// verifies), and asking the L3 dispatch here would let a record from another
// channel decide what this one's handshake frame is.
func (s *Server) openHandshakeFrame(payload []byte) ([]byte, error) {
	plain, _, err := s.decryptAgentPayload(payload)
	if err != nil {
		return nil, err
	}
	return plain, nil
}

// handshakeEnvelope reads a payload far enough to answer "is this a handshake
// frame, and which one" — under the fleet key when it is sealed, as-is when it
// is cleartext (an E2E-inactive server's channel is plaintext, and the exchange
// runs there too).
func (s *Server) handshakeEnvelope(payload []byte, frame relayedFrame) (protocol.Envelope, bool) {
	if frame.Cleartext {
		return frame.Env, true
	}
	plain, active, err := s.decryptAgentPayload(payload)
	if err != nil || !active {
		return protocol.Envelope{}, false
	}
	var env protocol.Envelope
	if err := json.Unmarshal(plain, &env); err != nil {
		return protocol.Envelope{}, false
	}
	return env, true
}

// dispatchRelayedHandshake is §6.3's step 1 plus its pre-deny ordering, in one
// place. It reports whether the frame was CONSUMED, so the read loop can
// `continue` without re-deriving the decision.
//
//	handshaking            -> open with the fleet key, deliver to the read slot;
//	                          never to the arrival dispatch.
//	"" and an offer        -> start the exchange. This is placed BEFORE the
//	                          blind-admission refusal: a hello is a handshake
//	                          frame, not an arrival with an identity to clear,
//	                          and refusing it while a deny list is in force is
//	                          how every sealed handshake on an F3 server dies.
//	"" and any other sec_* -> DROP. A signature frame is not a registration;
//	                          admitting it builds a registry row for an agent
//	                          that does not exist.
func (s *Server) dispatchRelayedHandshake(sess *relaySession, vc *virtualConn, payload []byte, frame relayedFrame) bool {
	phase := vc.phase()
	if phase == secPhaseSealedPendingRegistration {
		// The registration is the next frame and it is an ARRIVAL. Unchanged
		// order from here.
		return false
	}
	if phase == secPhaseHandshaking {
		plain, err := s.openHandshakeFrame(payload)
		if err != nil {
			log.Printf("[relay %s channel %d] handshake frame did not open under the fleet key — dropped: %v",
				sess.relayID, vc.channelID, err)
			return true
		}
		if !vc.deliverFinish(plain) {
			log.Printf("[relay %s channel %d] handshake read slot full — frame dropped (one offer, one finish)",
				sess.relayID, vc.channelID)
		}
		return true
	}
	if vc.agentID != "" || !s.agentSecAdmitsSealing() {
		return false
	}
	env, ok := s.handshakeEnvelope(payload, frame)
	if !ok {
		return false
	}
	if hello, offered := sealedOffer(env); offered {
		s.beginRelayedHandshake(sess, vc, hello)
		return true
	}
	if isSecHandshakeFrame(env.Type) {
		log.Printf("[relay %s channel %d] %s arrived with no exchange in progress — dropped, never admitted (a handshake frame is not a registration)",
			sess.relayID, vc.channelID, env.Type)
		return true
	}
	return false
}

// beginRelayedHandshake installs the channel's phase and starts the exchange.
// Called on the read loop, so it must not block: the offer's bytes are already
// consumed and the goroutine owns everything after this point.
func (s *Server) beginRelayedHandshake(sess *relaySession, vc *virtualConn, hello secHelloFrame) {
	h := newSecHandshake()
	vc.secMu.Lock()
	vc.secPhase = secPhaseHandshaking
	vc.sec = h
	vc.secMu.Unlock()
	log.Printf("[relay %s channel %d] sec_hello read (%s via minter %s) — handshake on its own goroutine",
		sess.relayID, vc.channelID, hello.AgentID, hello.MinterID)
	go s.runRelayedHandshake(sess, vc, hello, h)
}

// runRelayedHandshake is the exchange for ONE relayed channel.
//
// It runs on its own goroutine because the read it needs is the read loop's:
// inline, a peer that offers and goes quiet would hold the whole link for
// secHandshakeTimeout (P31-62 §6.2).
func (s *Server) runRelayedHandshake(sess *relaySession, vc *virtualConn, hello secHelloFrame, h *secHandshake) {
	composed := relayedL3ID(sess.relayID, hello.AgentID)
	recs := secHandshakeRecords{
		sealedKey: composed,
		recordL3: func(hf secHelloFrame, keys *session.L3RoleKeys) error {
			_, err := s.recordRelayedL3Session(sess.relayID, hf, keys, vc)
			if err == nil {
				// P31-166 — PUBLISH THE PHASE WHEN THE RECORD LANDS, NOT WHEN
				// THE EXCHANGE RETURNS. "sealed-pending-registration" means the
				// finish verified and the L3 record is installed, and that is
				// exactly the state here. Leaving it unpublished until
				// negotiateSealedHandshakeOver returns left a window in which
				// the record existed and the phase still said "handshaking":
				// the peer, whose sec_sealed ack is written at the END of that
				// function, could send its registration inside the window and
				// dispatchRelayedHandshake — seeing "handshaking" — tried to
				// open it under the fleet key, failed, and DROPPED it. The
				// peer was then never admitted while the record it negotiated
				// stayed installed; TestP3180_ShapeDoorDropsRecord measures
				// the drop (its registration never reaches the shape arm).
				vc.secMu.Lock()
				vc.secComposed = composed
				vc.secBound = hf.AgentID
				vc.secPhase = secPhaseSealedPendingRegistration
				vc.secMu.Unlock()
			}
			return err
		},
		dropL3: func() { s.dropL3Session(composed) },
	}

	_, err := s.negotiateSealedHandshakeOver(
		relayedSecIO{s: s, vc: vc, h: h},
		hello, hello.AgentID, recs,
	)

	// P31-87, citations corrected by P31-89 — WHAT IS MEASURED HERE, NOT WHAT
	// WAS ASSUMED.
	//
	// The property rests on the un-gated, token-guarded drop below. That is the
	// MECHANISM, read from the code. What the mutants measure is how far its
	// removal is OBSERVABLE, and that turns out to depend entirely on the
	// protocol, so every figure below carries its pin and its protocol and every
	// loaded figure carries its control beside it.
	//
	// M-D — this drop replaced by `if false` — at 8f60907:
	//
	//   -count=1, quiet, the focused 38-cell set   -> 38 of 38 PASS
	//   -count=8, quiet, the racing cell alone     -> 7 of 8 runs PASS
	//     same-arm control, unmutated, same protocol -> 8 of 8 PASS, and zero
	//     ORPHANED RECORD / LOCKOUT / VIABLE-STATE INVARIANT BROKEN
	//
	// So the mutation is invisible when the machine is idle: it costs about one
	// run in eight of the single cell that races, and nothing at all in one pass
	// of the set. Under load (6 busy loops, that cell alone, -count=8) it gave 1
	// of 8 and 2 of 8 PASS. Those figures are only readable against a control,
	// and the control is NOT the same instrument:
	//
	//   the UNMUTATED code also fails on this protocol — 7, 7, 6, 7 of 8 over
	//   four independent reps at this head — but every red it draws is NO
	//   REGISTERED ROW, the registration-timing flake. The assertion this cell
	//   exists to make — ORPHANED RECORD / LOCKOUT / VIABLE-STATE INVARIANT
	//   BROKEN — fires in 0 of the control's 32 loaded runs and in 28 of the
	//   mutant's 32. The parent's own 5-of-8 draw decomposes the same way: all
	//   three of its reds are NO REGISTERED ROW.
	//
	// Removing the drop leaves a record no channel names. That IS the mutation's
	// effect, so the invariant break IS attributable to the mutation. What is
	// NOT attributable, and must not be compared across the two arms, is the
	// PASS COUNT: 5 of 8 was one draw of a flaky meter, not the control's value.
	//
	// DURABLE LESSON, and seven units were spent learning it on this chain: for
	// a load-sensitive cell the PASS COUNT is the wrong instrument. The identity
	// of the failing assertion is the right one. A count compared without its
	// protocol and without its assertion is the defect this comment exists to
	// remove, and it was committed here in the shape of an explanation.
	//
	// The mutant does also separate by pass count at 0031a1f, where the control
	// passes 7 of 8 and three runs of the mutant gave 0, 1 and 1 of 8.
	//
	// The base pin also shows why no count is quoted from the quiet protocol
	// either: -count=1 quiet over its 37-cell set gave 37 of 37 PASS in one run
	// and 36 PASS with 1 FAIL (TestP3184_DowngradeRaceDropsRecord) in the next.
	// Same pin, same command, two answers. A count that moves with nothing
	// changed is not a property of the code.
	//
	// M-A — `live := true`, the liveness reach removed — at 8f60907, -count=1,
	// quiet, over that same 38-cell set: 38 of 38 PASS, identical to the
	// unmutated control run of the set. M-E — `live := false` — same pin and
	// protocol: 17 FAIL of 38.
	//
	// Where the old numbers came from, because they were wrong in a way worth
	// keeping: the old citation gave 16 FAIL with 21 as its denominator, over a
	// 37-CELL run whose other 21 cells PASSED
	// (mut_M_E_live_forced_false.log at 0031a1f: RUN=37, PASS=21, FAIL=16,
	// 37 distinct run names). So 16 FAIL was true, 21 was a PASS count, and it
	// is 37 that is the 0031a1f set size (that run's six-pattern -run pattern).
	// Twenty-one is not a set size for this protocol at all — the false claim
	// survived review because 21 sits beside 37, which IS true, and played no
	// part in the wrong one. The set at this pin is 38.
	//
	// M-A is the correction this comment exists for. The earlier text said the
	// residual race was "closed by BRACKETING the funnel" and narrated two
	// orders. Read the teardown sites: the ones that can meet a mid-exchange
	// channel all reach vc.abort() — channel_close, link loss, the refusal
	// funnel — and the revoke sweep skips a channel with no name, which is
	// exactly a channel mid-exchange. Two of those sites delete the map entry
	// FIRST and abort after (channel_close at relay_ws.go:1610 then :1618; the
	// funnel deletes, then aborts under the same channelsMu hold), so the order
	// is not "abort always wins the sample". What that means is stated exactly:
	//
	//   in the ordinary order the abort lands before this sample, `aborted` is
	//   true, the block below is skipped, and the drop runs on the abort path;
	//   in the delete-before-abort window the sample can still read pending,
	//   `live` can then be false — and the same token-guarded drop runs anyway,
	//   by the same guard on the same id and the same owner.
	//
	// So the drop is reached on both orders and the outcome is identical, and
	// nothing distinguishes the two paths by behaviour. M-D does not contradict
	// that — an unobservable difference between two paths is exactly a mutation
	// that costs a fraction of one racing run and nothing in a quiet pass.
	//
	// `if live { return }` is therefore NOT the closure; it is the opposite
	// guard, and it is load-bearing in its own direction: M-E (`live := false`)
	// reds 17 of the 38-cell set at 8f60907 under -count=1 quiet, because a
	// completed exchange must not drop the record it has just installed. Its
	// false branch — clearing secComposed, secBound and
	// secPhase, then logging "channel released mid-exchange" — was deleted here
	// rather than restated. In its only reachable window the entry has ALREADY
	// left the map, so clearing fields on a channel nothing can name changes no
	// observable state, and the fall-through drop that followed is the same
	// token-guarded drop either way. A branch with no failure mode, promoted by
	// a comment as the closure mechanism, is the same defect as the guard.
	//
	// What this does NOT claim: the window between recordL3's install and the
	// drop below is still observable (p3184OrphanRecords samples it) and the
	// drop is asynchronous with respect to the refusal that caused it. The
	// invariant is terminal, not instantaneous.
	aborted := !h.pending()
	vc.secMu.Lock()
	vc.sec = nil
	if err == nil && !aborted {
		vc.secComposed = composed
		vc.secBound = hello.AgentID
		vc.secPhase = secPhaseSealedPendingRegistration
	} else {
		vc.secPhase = ""
	}
	vc.secMu.Unlock()

	if err == nil && !aborted {
		// The read is kept, and only for THIS direction. M-E (`live := false`)
		// reds 17 of the 38 cells at 8f60907, -count=1 quiet: a completed
		// exchange on the channel that is still the session's entry must return
		// without dropping the record it installed.
		// The opposite direction — the channel released mid-exchange — was a
		// branch that cleared secComposed and logged; no reachable teardown
		// produces it, so it is gone rather than kept and commented around.
		sess.channelsMu.RLock()
		live := sess.channels[vc.channelID] == vc
		sess.channelsMu.RUnlock()
		if live {
			log.Printf("[relay %s channel %d] sealed session negotiated for %s — L3 record installed, awaiting registration",
				sess.relayID, vc.channelID, composed)
			return
		}
	}
	// The one drop. On every reachable order the exchange arrives here because
	// `aborted` is true (see the comment above), and `composed` names nothing
	// any channel answers for. Under the record's own ownership token, so a
	// replacement's record under the same composed id is left alone —
	// TestP3187_AbortDropLeavesReplacementRecord is the cell that holds it.
	if s.dropL3SessionOwnedBy(composed, vc) {
		s.dropSealedSession(composed)
	}
	if aborted {
		log.Printf("[relay %s channel %d] handshake aborted with the channel (%v)", sess.relayID, vc.channelID, err)
		return
	}

	code := RefusalAgentSecPinMismatch
	var fr *ForwardRefusalError
	if errors.As(err, &fr) {
		code = fr.Code
	}
	s.noteSealHandshake(classifySealRefusal(err))
	log.Printf("[relay %s channel %d] sealed handshake REFUSED: %s (%v)", sess.relayID, vc.channelID, code, err)
	s.refuseRelayChannel(sess, vc.channelID, &ForwardRefusalError{
		Code:    code,
		AgentID: composed,
		Reason:  fmt.Sprintf("sealed handshake on relay %s channel %d: %v", sess.relayID, vc.channelID, err),
	})
}
