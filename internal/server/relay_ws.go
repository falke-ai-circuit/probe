package server

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// relayMetadata holds topology information sent by the relay during registration.
type relayMetadata struct {
	ListenAddr string `json:"listen_addr,omitempty"`
	MaxAgents  int    `json:"max_agents,omitempty"`
	Upstream   string `json:"upstream,omitempty"`
	AgentCount int    `json:"agent_count,omitempty"`
	// P17-02 (spec §3): the relay's own version.Semver. Empty = pre-extension
	// relay (honest absence — the field stays ABSENT, omitempty; never
	// ""-stamped, never defaulted to the server's own version).
	Version string `json:"version,omitempty"`
	// P21-04: the forwarding chain this relay's clients arrived through. The
	// receiving server refuses a registration whose chain already names it.
	Chain Chain `json:"chain,omitempty"`
}

// relaySession represents a connected relay and its virtual channels.
//
// P15-12 LOCK ORDER (relay-first), binding on every site that touches both
// relayMu and a session's channelsMu:
//   - never acquire a session's channelsMu while holding relayMu;
//   - never hold channelsMu across a relayMu acquisition.
//
// Sites obey it by snapshot-and-release: take relayMu, copy out what is
// needed (session pointers, ids), release, then read channelsMu per session.
// The captured production hang (528-goroutine dump
// /opt/data/tmp/probe119/P15-11_GOROUTINE.log) was the inverse order:
// cleanupRelaySession held channelsMu while waiting on relayMu while
// relayChannelOwner held relayMu while waiting on channelsMu — 251 readers
// parked for 145 minutes.
type relaySession struct {
	relayID    string
	magic      byte
	conn       *websocket.Conn
	writeMu    sync.Mutex // shared across ALL virtual channels on this relay
	channels   map[uint32]*virtualConn
	channelsMu sync.RWMutex
	metadata   *relayMetadata
	chain      Chain // P21-04: chain carried by this relay's registration
	// P21-07: the fingerprint of the credential this session was admitted
	// with (never the credential), and when the session started. Both are
	// display/identity fields — the session id is what tells an operator
	// whether a relay re-formed or is a different node.
	tokenFP   string
	startedAt string
	// P21-08: the durable per-link counter record for this relay id. It is
	// looked up from the server's store, not created here, so a reconnect
	// inherits the counts of the session it replaced.
	link *linkStat

	// P22-02: the last positive evidence that this peer is alive — session
	// creation, any inbound frame, or a pong. Never stamped by a read from
	// disk or by generating a response (§8.2). downReason is set only when
	// the liveness watchdog is the thing taking the link down, so the record
	// can name pong_timeout instead of a generic close.
	seenMu     sync.Mutex
	lastSeen   time.Time
	downReason string
	done       chan struct{}
	doneOnce   sync.Once
}

// touch stamps positive evidence that the peer is alive.
func (rs *relaySession) touch() {
	rs.seenMu.Lock()
	rs.lastSeen = time.Now().UTC()
	rs.seenMu.Unlock()
}

// seenAt returns the last positive evidence, zero when none was ever stamped.
func (rs *relaySession) seenAt() time.Time {
	rs.seenMu.Lock()
	defer rs.seenMu.Unlock()
	return rs.lastSeen
}

func (rs *relaySession) setDownReason(reason string) {
	rs.seenMu.Lock()
	rs.downReason = reason
	rs.seenMu.Unlock()
}

func (rs *relaySession) reasonForDown() string {
	rs.seenMu.Lock()
	defer rs.seenMu.Unlock()
	if rs.downReason != "" {
		return rs.downReason
	}
	return stateReasonSocketClosed
}

// stop releases the watchdog. Safe on sessions built literally in tests.
func (rs *relaySession) stop() {
	if rs.done == nil {
		return
	}
	rs.doneOnce.Do(func() { close(rs.done) })
}

// virtualConn represents a single agent behind a relay. It implements
// the same write semantics as a direct agent connection, but writes
// framed messages on the relay's shared WebSocket.
type virtualConn struct {
	channelID uint32
	session   *relaySession
	agentID   string
	// P21-04: sink carries this channel's inbound frames further up the
	// uplink when the policy re-forwards a relayed client. nil means the
	// client is served here.
	sink func([]byte)
	// onClose releases whatever the channel owns upstream (a forwarded link,
	// if the policy re-forwarded it). nil when nothing is owned.
	onClose func()
	// P27-02R (spec P27-01 §2.4 rule 2/3): sealed is this channel's wire
	// classification, proved by GCM auth on the payload — decrypt success
	// under an active posture means the agent's frames are sealed. It is
	// written under session.channelsMu beside agentID (P15-12 discipline)
	// and read to stamp the relayed row's e2e.sealed. The mirror is a byte
	// pipe: sealed only describes the bytes, it never re-encrypts them.
	sealed bool
	// P25-22: classified records that a DATA frame has proved the channel's
	// posture. A channel whose identity arrived in channel_open is registered
	// before any data byte is seen, so sealed stays false-and-unmeasured until
	// the first frame authenticates — this flag is how that first frame still
	// stamps the row. Guarded by session.channelsMu like agentID.
	classified bool
}

// WriteJSON writes a JSON value as a framed message on the relay's
// upstream WebSocket. It acquires the relay session's shared write mutex
// to prevent concurrent write corruption.
func (vc *virtualConn) WriteJSON(v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}

	frame := make([]byte, 5+len(data))
	frame[0] = vc.session.magic
	binary.BigEndian.PutUint32(frame[1:5], vc.channelID)
	copy(frame[5:], data)

	vc.session.writeMu.Lock()
	defer vc.session.writeMu.Unlock()
	err = vc.session.conn.WriteMessage(websocket.BinaryMessage, frame)
	// P21-08: count only bytes that actually crossed the socket. A failed
	// write is a link failure, not relayed traffic.
	if err == nil && vc.session.link != nil {
		vc.session.link.addBytesDown(len(data))
	}
	return err
}

// WriteMessage writes a raw message as a framed payload on the relay's
// upstream WebSocket.
func (vc *virtualConn) WriteMessage(msgType int, data []byte) error {
	frame := make([]byte, 5+len(data))
	frame[0] = vc.session.magic
	binary.BigEndian.PutUint32(frame[1:5], vc.channelID)
	copy(frame[5:], data)

	vc.session.writeMu.Lock()
	defer vc.session.writeMu.Unlock()
	err := vc.session.conn.WriteMessage(websocket.BinaryMessage, frame)
	// P21-08: same hook as WriteJSON — bytes are counted where the copy that
	// carries them happened, and only when the write succeeded.
	if err == nil && vc.session.link != nil {
		vc.session.link.addBytesDown(len(data))
	}
	return err
}

// Close closes the virtual connection and removes it from the session.
func (vc *virtualConn) Close() error {
	vc.session.channelsMu.Lock()
	delete(vc.session.channels, vc.channelID)
	vc.session.channelsMu.Unlock()
	return nil
}

// E2E refusal codes this path emits. E2E_KEY_REQUIRED is the code the direct
// path already uses for a TLS-clear-text plaintext hello (docs/SECURITY.md §2).
// A channel payload that is not plaintext AND does not authenticate is a
// different condition, so it carries its own code rather than borrowing that
// one (spec §2.4 rule 2: E2E_KEY_REQUIRED is "never for classified ciphertext").
const (
	refusalE2EKeyRequired   = "E2E_KEY_REQUIRED"
	refusalE2EDecryptFailed = "E2E_DECRYPT_FAILED"
	// P25-20: a binary first frame that is not valid relay framing, on a
	// server whose e2e posture is OFF, is named for what it almost always is.
	refusalE2EPostureMismatch = "E2E_POSTURE_MISMATCH"
)

// postureMismatchDetail is the operator-facing half of the P25-20 diagnostic:
// the probable cause plus the remediation, in one sentence.
const postureMismatchDetail = "e2e posture mismatch — a sealed (e2e-ON) client is dialing a server with e2e OFF, and sealed bytes cannot be distinguished from relay framing without the key; fix: enable e2e on the server (--e2e=true) or disable it on the client (--e2e=false)"

// closeReasonPostureMismatch is the typed close reason (code 1008,
// ClosePolicyViolation) written before the socket goes away. A close frame's
// payload is capped at 125 bytes (gorilla maxControlFramePayloadSize), so this
// text is the short form of postureMismatchDetail — the long form goes to the
// log and to the typed refusal frame below.
const closeReasonPostureMismatch = "E2E posture mismatch: sealed client vs e2e-OFF server; fix: server --e2e=true or client --e2e=false"

// refusePostureMismatch names the probable cause of a rejected binary first
// frame (P25-20). The relay path still accepts exactly what it accepted before
// — this runs ONLY on the three rejections that used to answer 1006 with no
// explanation. Three surfaces, all saying the same thing:
//
//   - a log line prefixed `[server] posture-mismatch:` (the diagnostic an
//     operator reads in the server log, kept alongside the old detail line);
//   - the typed forward_refused control frame on channel 0 (the protocol
//     channel this path already uses for its other refusals), carrying
//     E2E_POSTURE_MISMATCH and the full reason;
//   - a real WebSocket close frame, code 1008, so the dialing client stops
//     reporting nothing but 1006.
func (s *Server) refusePostureMismatch(conn *websocket.Conn, magic byte, cause string) {
	log.Printf("[server] posture-mismatch: %s (%s)", postureMismatchDetail, cause)

	payload, _ := json.Marshal(map[string]string{
		"type":   "forward_refused",
		"code":   refusalE2EPostureMismatch,
		"reason": postureMismatchDetail + " (" + cause + ")",
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(magic, 0, payload)); err != nil {
		log.Printf("[server] posture-mismatch: typed refusal frame not delivered: %v", err)
	}
	// Close handshake: a status code reaches the client, an abrupt Close()
	// does not. Failure here is not fatal — the socket still gets closed.
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.ClosePolicyViolation, closeReasonPostureMismatch),
		time.Now().Add(2*time.Second),
	)
	conn.Close()
}

// relayE2ERefusal types a channel payload that failed GCM auth under an active
// E2E posture (spec P27-01 §2.4 rule 2). Classification is by evidence, never
// by hope: a payload that parses as a plaintext protocol.Envelope is the
// cleartext downgrade the posture forbids (E2E_KEY_REQUIRED — same posture,
// same refusal, no exemption for forwarded agents); anything else is
// ciphertext we cannot open, refused as E2E_DECRYPT_FAILED so a broken key
// never reads as cleartext. Never returns nil: the caller refuses the channel,
// it does not fall through to a plaintext parse.
func relayE2ERefusal(payload []byte, cause error) *ForwardRefusalError {
	var env protocol.Envelope
	if json.Unmarshal(payload, &env) == nil && env.Type != "" {
		return &ForwardRefusalError{
			Code:   refusalE2EKeyRequired,
			Reason: "server requires e2e; relayed agent sent a plaintext frame (E2E_KEY_REQUIRED)",
		}
	}
	return &ForwardRefusalError{
		Code:   refusalE2EDecryptFailed,
		Reason: fmt.Sprintf("relayed channel payload did not authenticate under the e2e key (%v); refused, never parsed as plaintext", cause),
	}
}

// handleRelayConnection processes a WebSocket connection that has been
// identified as a relay (first message was BinaryMessage).
func (s *Server) handleRelayConnection(conn *websocket.Conn, firstData []byte) {
	// P25-20: the posture of THIS server, measured once, appended to every
	// posture-mismatch diagnostic below — the message must not claim "server
	// e2e off" on a server whose posture is on.
	posture := "server e2e=off"
	if s.e2eMgr != nil && s.e2eMgr.IsActive() {
		posture = "server e2e=on"
	}

	// Parse the first frame (relay registration)
	magic, chanID, payload, err := parseRelayFrame(firstData)
	if err != nil {
		log.Printf("[server] relay frame parse error: %v", err)
		// P25-20: a first frame too short to be relay framing is not a relay
		// at all; name the probable cause instead of closing with a bare 1006.
		s.refusePostureMismatch(conn, 0, posture+"; frame was too short to carry relay framing: "+err.Error())
		return
	}

	if chanID != 0 {
		log.Printf("[server] expected relay registration on channel 0, got channel %d", chanID)
		// P25-20: the old line above stays as the secondary detail; this one
		// names the cause and the fix.
		s.refusePostureMismatch(conn, magic, fmt.Sprintf("%s; channel-0 guard read bytes [1:5] as channel %d", posture, chanID))
		return
	}

	var reg struct {
		Type        string          `json:"type"`
		RelayID     string          `json:"relay_id"`
		Token       string          `json:"token"`
		Fingerprint string          `json:"fingerprint,omitempty"`
		Metadata    json.RawMessage `json:"metadata,omitempty"`
	}
	if err := json.Unmarshal(payload, &reg); err != nil {
		log.Printf("[server] relay registration parse error: %v", err)
		s.refusePostureMismatch(conn, magic, posture+"; channel-0 payload is not JSON relay framing: "+err.Error())
		return
	}

	if reg.Type != "relay_register" {
		log.Printf("[server] expected relay_register, got %s", reg.Type)
		s.refusePostureMismatch(conn, magic, fmt.Sprintf("%s; channel-0 JSON is not a relay_register (type=%q)", posture, reg.Type))
		return
	}

	// Parse metadata if present (Phase 4)
	var meta *relayMetadata
	if len(reg.Metadata) > 0 {
		meta = &relayMetadata{}
		if err := json.Unmarshal(reg.Metadata, meta); err != nil {
			log.Printf("[server] relay metadata parse error: %v", err)
			meta = nil // non-fatal
		}
	}

	// Generate relay ID if not provided
	relayID := reg.RelayID
	if relayID == "" {
		relayID = fmt.Sprintf("relay-%d", time.Now().UnixMilli())
	}

	// P21-04: the chain this relay's clients arrived through. Two refusals
	// happen before a session exists, because neither can be repaired later:
	//   - an id that is not in the allowlist is not admitted at all (P7 owns
	//     the allowlist mechanics; this is the call and the distinct error);
	//   - a chain that already names this server is a cycle. Forwarding into
	//     it would loop, so the registration is refused and the socket closed.
	chain := Chain{}
	if meta != nil {
		chain = meta.Chain
	}
	if err := s.relayAllowed(relayID, refFingerprint(reg.Fingerprint)); err != nil {
		log.Printf("[server] relay %s refused: %v", relayID, err)
		s.refuseRelayRegistration(conn, magic, err)
		return
	}
	if chain.Has(s.serverChainID()) || chain.Has(s.forwardLinkID()) {
		err := refLoop(relayID, chain)
		log.Printf("[server] relay %s refused: %v", relayID, err)
		s.refuseRelayRegistration(conn, magic, err)
		return
	}

	// P21-07: bind the presented credential to this relay's identity. The
	// record returned carries the fingerprint only; the credential itself
	// stays out of the session and out of every response.
	ident, ierr := s.bindRelayIdentity(relayID, reg.Token, refFingerprint(reg.Fingerprint))
	if ierr != nil {
		log.Printf("[server] relay %s refused: %v", relayID, ierr)
		s.refuseRelayRegistration(conn, magic, ierr)
		return
	}

	session := &relaySession{
		relayID:   relayID,
		magic:     magic,
		conn:      conn,
		channels:  make(map[uint32]*virtualConn),
		metadata:  meta,
		chain:     chain,
		tokenFP:   ident.TokenFP,
		startedAt: time.Now().UTC().Format(time.RFC3339),
		link:      s.linkStats.forRelay(relayID),
		done:      make(chan struct{}),
	}
	if meta != nil {
		// P21-08: the link is up and this is where the chain read finds it.
		// A successful registration also clears the previous failure.
		session.link.registration(meta.ListenAddr)
	}

	// Store relay session in server's relay registry
	s.relayMu.Lock()
	displaced := s.relays[relayID]
	s.relays[relayID] = session
	s.relayMu.Unlock()

	// P22-02: the peer is a record from the moment its socket is up. A
	// displaced session of the same id is marked replaced so an operator sees
	// the collision instead of a silent swap (F4).
	if displaced != nil && displaced != session {
		displaced.setDownReason(stateReasonDuplicateID)
	}
	session.touch()
	s.peerRegistered(session)
	s.watchRelayLiveness(session)
	defer session.stop()

	log.Printf("[server] relay connected: id=%s, magic=0x%02X", relayID, magic)

	// P21-03: one message down the same socket, at registration success.
	// This is the downstream server's only record of its own peer. If it
	// cannot be written, registration did not succeed — say so and close.
	if err := s.sendPeerHello(session); err != nil {
		log.Printf("[server] relay %s: peer_hello write failed: %v", relayID, err)
		session.link.fail(err)
		s.cleanupRelaySession(session)
		conn.Close()
		return
	}

	// Main loop: read framed messages from relay and dispatch
	session.conn.SetPongHandler(func(string) error {
		// P23-04R2: a WebSocket-level Pong never reaches ReadMessage (the
		// gorilla default PongHandler consumes it), so watchRelayLiveness's
		// evidence rule had no delivery path for pongs on the relay socket —
		// any idle relay was taken down at exactly 2×interval with the false
		// pong_timeout. The pong IS positive evidence (P22-02 docstring);
		// stamp it where it actually arrives. No protocol change: relay
		// application framing (magic|chanID|json) is untouched.
		session.touch()
		return nil
	})
	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			log.Printf("[server] relay %s disconnected: %v", reg.RelayID, err)
			// P21-08: the failure that took the link down is what the chain
			// object names after the hop disappears.
			session.link.fail(err)
			s.cleanupRelaySession(session)
			return
		}
		_ = msgType
		// P22-02: an inbound frame is positive evidence the peer is alive.
		session.touch()

		_, chanID, payload, err := parseRelayFrame(data)
		if err != nil {
			log.Printf("[server] relay %s frame parse error: %v", reg.RelayID, err)
			continue
		}

		if chanID == 0 {
			// Control message
			s.handleRelayControl(session, payload)
			continue
		}

		// P21-08: bytes_relayed inbound is counted here, on the payload the
		// read loop actually hands on — not from a message count.
		session.link.addBytesUp(len(payload))

		// Agent data — find the virtual connection
		session.channelsMu.RLock()
		vc, ok := session.channels[chanID]
		session.channelsMu.RUnlock()

		if !ok {
			log.Printf("[server] relay %s: unknown channel %d", reg.RelayID, chanID)
			continue
		}

		// P21-04: a channel the policy re-forwarded belongs upstream, not to
		// this server. Its frames leave here and return through the link.
		if vc.sink != nil {
			vc.sink(payload)
			continue
		}

		// P23-14 (c) DECRYPT-BEFORE-PARSE: a relayed agent's channel payload
		// is sealed with the same key the direct path decrypts with
		// (server_ws.go). Without this, an E2E-active agent behind a relay
		// never registers ("envelope parse error: invalid character ':'") and
		// the channel closes agent-less. One shared helper, not a second copy
		// of the decrypt logic.
		//
		// P27-02R (spec §2.4): wire keeps the bytes the agent actually sent.
		// The decrypted copy is for THIS server's parse only — the mirror and
		// the re-forward carry `wire`, so the upstream sees the same frame the
		// agent sent (rule 3: no re-encryption, no double encryption).
		wire := payload
		plain, active, derr := s.decryptAgentPayload(payload)
		if derr != nil {
			// FAIL CLOSED (§2.4 rule 2, P23-14 b parity): a channel payload
			// that does not authenticate under an active posture is never
			// parsed as plaintext and never silently dropped. A plaintext
			// envelope is the downgrade the posture forbids on every entry
			// path — E2E_KEY_REQUIRED, the same code the direct path emits.
			// Anything else is its own refusal, so a broken key can never
			// read as cleartext.
			ref := relayE2ERefusal(wire, derr)
			s.refuseRelayChannel(session, chanID, ref)
			log.Printf("[server] relay %s channel %d: refused (%s): %s", reg.RelayID, chanID, ref.Code, ref.Reason)
			// A refused channel keeps nothing (§5.3 rule 5: no ghost row). A
			// channel that never registered just loses its pending slot; a
			// channel whose identity arrived in channel_open (P25-22) was
			// already registered on a control field that could prove nothing
			// about its bytes — this frame is the first evidence, it failed,
			// so the row is torn down with the slot.
			session.channelsMu.Lock()
			registered := vc.agentID != ""
			delete(session.channels, chanID)
			session.channelsMu.Unlock()
			if registered {
				s.dropRelayedChannel(vc)
			}
			continue
		}
		if active {
			payload = plain
		}

		// Parse payload as protocol.Envelope
		var env protocol.Envelope
		if err := json.Unmarshal(payload, &env); err != nil {
			log.Printf("[server] relay %s channel %d: envelope parse error: %v", reg.RelayID, chanID, err)
			continue
		}

		// If this is a new channel with no agentID yet, the first message
		// should be the agent's registration (AgentInfo in Result).
		//
		// P25-22: this is now the FALLBACK convention, not the only one. A
		// producer that states the identity in channel_open (agent_info) has
		// already registered here, so vc.agentID is set and the frame below is
		// ordinary traffic. A producer that sends nothing keeps working exactly
		// as before — third-party relays send channel_open + first frame.
		if vc.agentID == "" {
			var info protocol.AgentInfo
			if env.Result != nil {
				if err := json.Unmarshal(env.Result, &info); err == nil {
					// P21-04/P27-02R: one admission/registration body, shared
					// with the channel_open path so the two cannot drift.
					s.registerRelayedAgent(session, chanID, vc, info, active, true, wire)
					continue
				}
			}
			// Not an agent info message — skip
			log.Printf("[server] relay %s channel %d: expected agent info, got type=%s", reg.RelayID, chanID, env.Type)
			continue
		}

		// P25-22: a channel whose identity came from channel_open is registered
		// before any data byte arrives, so its posture was never proved. The
		// first real frame is where that proof lands (§2.2 stamping stays
		// wire-proved, never inherited from the control message).
		s.stampRelayedClassification(session, vc, active)

		// P25-22: a duplicated agent_info (identity in BOTH places) is
		// idempotent — the channel is already registered under this id, so
		// re-registering from the envelope would mint a second, unprefixed
		// row. Ordinary traffic on a registered channel never re-registers.
		if env.Type == "agent_info" && env.Result != nil {
			log.Printf("[server] relay %s channel %d: duplicate agent_info for %s ignored (already registered)", reg.RelayID, chanID, vc.agentID)
			continue
		}

		s.processAgentMessage(vc.agentID, env)
	}
}

// registerRelayedAgent is the ONE registration path for a client behind a
// relay (P25-22): the channel_open path and the first-frame fallback both call
// it, so the admission, the identity flip, the re-forward decision, the
// registry row, the conn map, the route and the token TTL cannot drift between
// the two conventions.
//
// info is the agent's AgentInfo — from the channel_open field when the producer
// stated it, from the first data frame otherwise. sealedProved says whether the
// payload that carried info also PROVED the channel's posture by GCM auth: a
// control-field identity proves nothing about the bytes that follow, so the row
// is stamped later by stampRelayedClassification. wire is the bytes to hand a
// further upstream hop as this channel's first frame.
//
// Returns the registered relay-prefixed id, or "" when the client was refused
// (admission, re-forward refusal). forwarded reports that the channel now
// belongs upstream and this server only carries it.
func (s *Server) registerRelayedAgent(
	session *relaySession, chanID uint32, vc *virtualConn,
	info protocol.AgentInfo, active, sealedProved bool, wire []byte,
) (agentID string, forwarded bool) {
	// Apply relay prefix: relay/{relay_id}/{agent_name}
	agentID = info.Name
	if agentID == "" {
		agentID = fmt.Sprintf("relay-%s-ch%d", session.relayID, chanID)
	}
	// Prefix with relay path for topology visibility
	agentID = fmt.Sprintf("relay/%s/%s", session.relayID, agentID)

	// P21-04: a relayed client is subject to the same admission as a direct
	// one. Asserted here, at the point the client would become live, not
	// assumed from the transport.
	if !s.admitInbound(agentID, true) {
		log.Printf("[server] relayed agent %s: rate/concurrency limit refused (link %s)", agentID, session.relayID)
		return "", false
	}

	// P15-12: the pending-channel → registered-channel identity flip is written
	// under the session's channelsMu. Readers (relayChannelOwner, liveRelays,
	// topology, the live peer row) walk the same channel objects under
	// channelsMu.RLock; the unlocked write here is the vc.agentID data race the
	// -race run on the P15-12 concurrency test caught.
	session.channelsMu.Lock()
	vc.agentID = agentID
	if sealedProved {
		// P27-02R (§2.4 rule 2): the channel's classification, written under
		// the same lock as the identity flip.
		vc.sealed = active
		vc.classified = true
	}
	session.channelsMu.Unlock()

	// P21-04: policy decides whether this relayed client is served here or
	// carried further up OUR uplink. relay_all recurses; relay and local stop
	// at this server — that is the whole difference between the two policies.
	if s.forwardPolicyFor(agentID) == PolicyRelayAll {
		link, ferr := s.forwardArrival(agentID, session.chain, func(p []byte) {
			_ = vc.WriteMessage(websocket.TextMessage, p)
		}, wire)
		if ferr != nil {
			s.refuseRelayChannel(session, chanID, ferr)
			log.Printf("[server] relayed agent %s refused: %v", agentID, ferr)
			return "", false
		}
		if link != nil {
			vc.sink = func(p []byte) { _ = link.Send(p) }
			vc.onClose = link.Close
			log.Printf("[server] relayed agent %s re-forwarded upstream via %s", agentID, link.Via)
			return agentID, true
		}
	}
	s.registry.Register(agentID, info.Name, info.Version, info.OS, info.Arch, info.Mode, info.Capabilities)
	if sealedProved {
		// P27-02R (spec §2.2/§2.4): the sealed classification this frame
		// proved, stamped on the relayed row exactly as the direct path stamps
		// it — wire-proved, never self-reported.
		s.registry.MarkE2E(agentID, active)
	}
	s.sessions.CreateSession(agentID)
	// P21-08: per-link counters, hooked where the agent is admitted on this
	// link.
	s.noteRelayedAgent(session, agentID)

	// Register the virtual connection in the server's conn map
	s.mu.Lock()
	s.conns[agentID] = vc
	s.connWriteMu[agentID] = &session.writeMu
	s.mu.Unlock()

	// P21-05: the routing truth for a relayed agent, keyed by the registry id
	// AND the agent's published name (the id an operator can actually
	// address). Written here, at registration, and dropped with the channel.
	s.setRelayRoute(agentID, info.Name, session.relayID, chanID, vc)

	if s.tokenTTL > 0 {
		s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
	}

	log.Printf("[server] relayed agent registered: %s (relay=%s, channel=%d)", agentID, session.relayID, chanID)
	return agentID, false
}

// stampRelayedClassification records the posture a channel's first DATA frame
// proved (P25-22). A channel registered from channel_open has an identity but
// no measured classification yet; this is where e2e.sealed is stamped, once,
// from wire evidence — the control message never supplies it.
func (s *Server) stampRelayedClassification(session *relaySession, vc *virtualConn, active bool) {
	session.channelsMu.Lock()
	if vc.classified || vc.agentID == "" {
		session.channelsMu.Unlock()
		return
	}
	vc.sealed = active
	vc.classified = true
	agentID := vc.agentID
	session.channelsMu.Unlock()
	s.registry.MarkE2E(agentID, active)
}

// dropRelayedChannel tears down everything a registered relay channel owns on
// THIS server: the conn map entries, the route, the link's per-agent counters,
// the registry row, the session and the token expiry. It is the single teardown
// (P25-22 extracted it from channel_close so a channel refused after
// registration cannot leave a ghost row behind).
func (s *Server) dropRelayedChannel(vc *virtualConn) {
	agentID := vc.agentID
	if agentID == "" {
		return
	}
	s.mu.Lock()
	delete(s.conns, agentID)
	delete(s.connWriteMu, agentID)
	s.mu.Unlock()
	// P21-05: the socket is gone, so the route must be too. A stale route may
	// never answer for a closed channel.
	s.dropRelayRoute(agentID)
	vc.session.link.agentGone(agentID)
	s.registry.Unregister(agentID)
	s.sessions.RemoveSession(agentID)
	s.ClearTokenExpiry(agentID)
	if vc.onClose != nil {
		vc.onClose()
	}
}

// agentInfoFromControl decodes the channel_open "agent_info" field. The field
// carries the agent's AgentInfo ENVELOPE (P25-22: the forwarder marshals the
// first frame it already holds), so the envelope's Result is the AgentInfo. A
// producer that puts a bare AgentInfo in the field is accepted too — the
// decode is tried both ways and never guessed: unreadable means unreadable.
func agentInfoFromControl(raw json.RawMessage) (protocol.AgentInfo, bool) {
	var info protocol.AgentInfo

	var env protocol.Envelope
	if err := json.Unmarshal(raw, &env); err == nil && env.Result != nil {
		if err := json.Unmarshal(env.Result, &info); err == nil {
			return info, true
		}
		return protocol.AgentInfo{}, false
	}

	// Bare AgentInfo (no envelope wrapper).
	if err := json.Unmarshal(raw, &info); err == nil && info.Name != "" {
		return info, true
	}
	return protocol.AgentInfo{}, false
}

// handleRelayControl processes control messages (channel_open, channel_close).
func (s *Server) handleRelayControl(session *relaySession, payload []byte) {
	var ctrl struct {
		Type      string          `json:"type"`
		ChannelID uint32          `json:"channel_id"`
		RelayID   string          `json:"relay_id"`
		AgentInfo json.RawMessage `json:"agent_info"`
	}
	if err := json.Unmarshal(payload, &ctrl); err != nil {
		log.Printf("[server] relay control parse error: %v", err)
		return
	}

	switch ctrl.Type {
	case "channel_open":
		// P21-04: max_agents is enforced PER LINK, against the limit the
		// relay declared (falling back to the relay default of 100). The
		// refusal names the limit and carries its own code, so the relay can
		// tell "this link is full" from "this relay is not allowed".
		limit := DefaultLinkMaxAgents
		if session.metadata != nil && session.metadata.MaxAgents > 0 {
			limit = session.metadata.MaxAgents
		}
		session.channelsMu.RLock()
		open := len(session.channels)
		session.channelsMu.RUnlock()
		if open >= limit {
			err := refLinkMaxAgents(session.relayID, limit)
			s.refuseRelayChannel(session, ctrl.ChannelID, err)
			log.Printf("[server] link %s channel %d refused: %v", session.relayID, ctrl.ChannelID, err)
			return
		}
		// A new agent connected behind the relay.
		//
		// P25-22: the channel slot is created either way. If the producer
		// stated the agent's identity on the wire (ctrl.AgentInfo, the field
		// ControlMessage has always carried for channel_open), the channel is
		// registered HERE and its first data frame is ordinary traffic. If the
		// producer sent nothing, the slot stays pending and the main loop's
		// first-frame path registers it — the old convention, unchanged.
		vc := &virtualConn{
			channelID: ctrl.ChannelID,
			session:   session,
			agentID:   "", // set below, or by the first frame when the open carried no identity
		}
		session.channelsMu.Lock()
		session.channels[ctrl.ChannelID] = vc
		session.channelsMu.Unlock()

		if len(ctrl.AgentInfo) > 0 {
			// P25-22: the field is ControlMessage.AgentInfo — "the agent's
			// AgentInfo envelope" — and the producers that fill it (the
			// uplink forwarder, the relay's channel_open) put the ENVELOPE
			// there, not a bare body. A bare body is accepted too, because a
			// third-party producer may send it. Decoding only one shape is
			// the silent failure this seam hides: a wrong shape parses
			// cleanly into a zero AgentInfo and registers a made-up id.
			info, ok := agentInfoFromControl(ctrl.AgentInfo)
			if !ok {
				// Identity was stated but unreadable: refuse the channel rather
				// than fall through to a first-frame guess — a producer that
				// speaks this field must speak it correctly.
				ref := &ForwardRefusalError{
					Code:   RefusalPolicyDenied,
					Reason: "channel_open agent_info carries no decodable AgentInfo",
				}
				s.refuseRelayChannel(session, ctrl.ChannelID, ref)
				log.Printf("[server] relay %s channel %d refused: %v", session.relayID, ctrl.ChannelID, ref)
				session.channelsMu.Lock()
				delete(session.channels, ctrl.ChannelID)
				session.channelsMu.Unlock()
				return
			}
			// The control field is not a data frame, so no posture was proved
			// by it: active=false, sealedProved=false. The classification is
			// stamped when the channel's first real frame authenticates.
			agentID, forwarded := s.registerRelayedAgent(session, ctrl.ChannelID, vc, info, false, false, ctrl.AgentInfo)
			if agentID == "" {
				// Admission refused: no ghost slot may survive the refusal.
				session.channelsMu.Lock()
				delete(session.channels, ctrl.ChannelID)
				session.channelsMu.Unlock()
				return
			}
			if forwarded {
				log.Printf("[server] relay %s: channel %d opened (agent %s, identity from channel_open, re-forwarded)", session.relayID, ctrl.ChannelID, agentID)
			} else {
				log.Printf("[server] relay %s: channel %d opened (agent %s, identity from channel_open)", session.relayID, ctrl.ChannelID, agentID)
			}
			return
		}

		log.Printf("[server] relay %s: channel %d opened", session.relayID, ctrl.ChannelID)

	case "channel_close":
		session.channelsMu.Lock()
		vc, ok := session.channels[ctrl.ChannelID]
		if ok {
			delete(session.channels, ctrl.ChannelID)
		}
		session.channelsMu.Unlock()
		if vc != nil && vc.agentID != "" {
			s.dropRelayedChannel(vc)
			log.Printf("[server] relay %s: channel %d closed (agent %s)", session.relayID, ctrl.ChannelID, vc.agentID)
		} else {
			log.Printf("[server] relay %s: channel %d closed (no agent registered)", session.relayID, ctrl.ChannelID)
		}

	case "heartbeat":
		// Relay keepalive — nothing to do
	}
}

// cleanupRelaySession removes all agents from a disconnected relay.
//
// P15-12: relay-first order — snapshot the channels under channelsMu, release
// the session lock, then take relayMu. The pre-fix shape held channelsMu
// (deferred Unlock) across both relayMu acquisitions below, closing the ABBA
// cycle against relayChannelOwner and parking 251 health readers for 145
// minutes. The snapshot is taken once; the sweep works on the copy.
func (s *Server) cleanupRelaySession(session *relaySession) {
	// P22-02: the record is written BEFORE the session leaves the map. The
	// session is deleted here; the peer is not — a killed relay flips to
	// state=down with its last_seen intact instead of vanishing (§6.3).
	session.channelsMu.Lock()
	sweep := make([]*virtualConn, 0, len(session.channels))
	for chanID, vc := range session.channels {
		if vc.agentID != "" {
			sweep = append(sweep, vc)
		}
		delete(session.channels, chanID)
	}
	session.channelsMu.Unlock()
	swept := len(session.channels)

	for _, vc := range sweep {
		s.mu.Lock()
		delete(s.conns, vc.agentID)
		delete(s.connWriteMu, vc.agentID)
		s.mu.Unlock()
		// P21-05: a link that dies takes every route it carried with it.
		// The map is swept here, before the sockets' owners can be asked.
		s.dropRelayRoute(vc.agentID)
		session.link.agentGone(vc.agentID)
		s.registry.Unregister(vc.agentID)
		s.sessions.RemoveSession(vc.agentID)
		s.ClearTokenExpiry(vc.agentID)
	}

	s.relayMu.Lock()
	current := s.relays[session.relayID] == session
	s.relayMu.Unlock()
	if current {
		s.peerLost(session, session.reasonForDown())
		s.relayMu.Lock()
		delete(s.relays, session.relayID)
		s.relayMu.Unlock()
	} else {
		// A newer socket took this id; its record is the truth now.
		log.Printf("[server] relay %s: displaced session closed, inventory record untouched", session.relayID)
	}
	session.stop()

	log.Printf("[server] relay %s: cleaned up %d channels", session.relayID, swept)
}

// watchRelayLiveness keeps the peer's state honest while the socket is open.
//
// Ping/pong, not silence: an idle relay with no agents sends no traffic, and a
// "no frames for 2× interval" rule would mark it down while it is healthy
// (§8.3, D7). A pong is answered by the peer's WebSocket stack with no
// application involvement, so the measurement costs the peer nothing.
//
// Any inbound frame counts as the same evidence (session.touch in the read
// loop), which only ever makes the rule more forgiving. On timeout the link is
// closed with pong_timeout recorded, so the down record names what happened
// rather than a generic close.
func (s *Server) watchRelayLiveness(session *relaySession) {
	interval := s.pingProbeInterval
	if interval <= 0 {
		interval = pingProbeInterval
	}
	timeout := 2 * interval
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-session.done:
				return
			case <-ticker.C:
				if age := time.Since(session.seenAt()); age > timeout {
					session.setDownReason(stateReasonPongTimeout)
					log.Printf("[server] relay %s: no pong within %s (%s since last evidence) — taking the link down", session.relayID, timeout, age.Round(time.Second))
					_ = session.conn.Close()
					return
				}
				if err := session.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(interval)); err != nil {
					_ = session.conn.Close()
					return
				}
			}
		}
	}()
}

// sendPeerHello pushes this server's identity down the uplink on the
// registration socket, on control channel 0. Exactly one frame, once, at
// registration success — not a poll and not a second connection (spec P2).
func (s *Server) sendPeerHello(session *relaySession) error {
	payload, err := json.Marshal(struct {
		Type string        `json:"type"`
		Peer *peerIdentity `json:"peer"`
	}{
		Type: "peer_hello",
		Peer: s.peerIdentitySnapshot(),
	})
	if err != nil {
		return fmt.Errorf("marshal peer_hello: %w", err)
	}

	frame := make([]byte, 5+len(payload))
	frame[0] = session.magic
	binary.BigEndian.PutUint32(frame[1:5], 0) // control channel
	copy(frame[5:], payload)

	session.writeMu.Lock()
	defer session.writeMu.Unlock()
	if err := session.conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		return fmt.Errorf("write peer_hello: %w", err)
	}
	return nil
}

// parseRelayFrame parses a relay framing header.
func parseRelayFrame(data []byte) (byte, uint32, []byte, error) {
	if len(data) < 5 {
		return 0, 0, nil, fmt.Errorf("frame too short: %d bytes", len(data))
	}
	magic := data[0]
	chanID := binary.BigEndian.Uint32(data[1:5])
	payload := data[5:]
	return magic, chanID, payload, nil
}

// processAgentMessage handles a protocol.Envelope from a relayed agent.
// This is the same logic as handleMessages but works for relayed agents.
func (s *Server) processAgentMessage(agentID string, env protocol.Envelope) {
	// If this is the first message from a relayed agent (AgentInfo),
	// register it like a direct connection.
	if env.Type == "agent_info" || (env.Result != nil && agentID == "") {
		var info protocol.AgentInfo
		if err := json.Unmarshal(env.Result, &info); err == nil {
			agentID = info.Name
			if agentID == "" {
				agentID = fmt.Sprintf("relay-agent-%d", time.Now().UnixMilli())
			}
			s.registry.Register(agentID, info.Name, info.Version, info.OS, info.Arch, info.Mode, info.Capabilities)
			s.sessions.CreateSession(agentID)
			log.Printf("[server] relayed agent registered: %s", agentID)
			return
		}
	}

	if agentID == "" {
		log.Printf("[server] relayed message with no agent ID, type=%s", env.Type)
		return
	}

	// Process the message the same way as handleMessages
	switch env.Type {
	case protocol.TypePing:
		// Need to send pong back through the relay — find the virtual conn
		// This is handled by the relay's dispatchFromServer
		pong := protocol.NewPong(env.ID)
		// Find the relayed agent's virtual connection
		s.mu.RLock()
		conn := s.conns[agentID]
		s.mu.RUnlock()
		if vc, ok := conn.(*virtualConn); ok {
			// P23-13: seal the pong like every other agent-ward write — an
			// E2E-active agent decrypts everything inbound; handing it a
			// plaintext TEXT pong would leave the relayed leg the only one
			// where the posture is one-sided. Same seal as the direct leg's
			// pong (server_ws.go). Inactive posture: plain JSON via WriteJSON.
			if mt, payload, e2 := s.encryptAgentFrame(pong); e2 == nil {
				if mt == websocket.TextMessage {
					vc.WriteJSON(pong)
				} else {
					vc.WriteMessage(mt, payload)
				}
			}
		}
		s.registry.Heartbeat(agentID)

	case protocol.TypePong:
		// P12-03: a pong may be the answer to the server's liveness probe.
		s.pongToPending(env)
		s.registry.RecordPong(agentID)

	default:
		// Check if this is a response to a pending request
		s.pendingMu.Lock()
		if ch, ok := s.pendingReqs[env.ID]; ok {
			delete(s.pendingReqs, env.ID)
			s.pendingMu.Unlock()
			ch <- env
			return
		}
		s.pendingMu.Unlock()

		// P22-07: tunnel data from a relayed agent is delivered here with the
		// same dispatch the direct path uses (server_ws.go). Without this the
		// marker never reached the waiting conn and a create over a relay
		// refused its own first-byte proof — the direct/relayed data-plane
		// parity this file's switch otherwise provides.
		if env.Type == protocol.TypeTunnelData {
			s.handleTunnelDataFromAgent(env)
			return
		}

		// Store in session context
		s.sessions.AddMemory(agentID, "last_msg_type", env.Type)
		s.sessions.AddMemory(agentID, fmt.Sprintf("msg_%d", time.Now().UnixMilli()), string(mustMarshalRaw(env)))
	}
}
