package server

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"strings"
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
	// P30-01: the peer's declaration of its own identity, so a machine that
	// reaches this server twice (as a peer and as a forwarder link) can be
	// folded into one node — but only on this explicit claim, never on a
	// naming or timing coincidence. ServerID names the server it IS; HostID
	// names the machine it runs on. Both empty = no claim = no merge.
	//
	// The advertisement itself does NOT live here: it arrives later, on the
	// read loop, and is kept on the session under its own lock
	// (relaySession.advertised).
	ServerID string `json:"server_id,omitempty"`
	// P41-13: canonical display name of the server, separate from the
	// registration id. Display alias only — never the identity key.
	ServerName string `json:"server_name,omitempty"`
	// P39-01: the peer relay claims it IS a probe server (it serves its own
	// listener). Absence is "no claim" — the node stays type `relay`.
	ServerRole bool   `json:"server_role,omitempty"`
	HostID     string `json:"host_id,omitempty"`
	// P30-10: the listener this registration BELONGS TO — not one it serves.
	// A forwarder link owns no downstream port, so it cannot use ListenAddr
	// above to say where it runs without claiming a listener of its own;
	// this field carries the port without making that claim, and mergeProof
	// consults it only to break an ambiguity between same-host candidates.
	// Empty = a producer too old to declare one.
	OwnerListen string `json:"owner_listen,omitempty"`
	// P30-01 B: what this relay has directly connected, stamped at
	// registration (internal/relay adoptUpstream reads advertisedSnapshot).
	// A relay sends it here rather than as a separate control frame, so the
	// upstream learns the peer's own clients at the same moment it learns the
	// link is up — including clients the peer keeps LOCAL, which never open a
	// channel here and are otherwise invisible.
	//
	// nil = the peer sent no advertisement at all (a pre-P30-01 relay); an
	// empty non-nil slice = a peer that advertises and claims zero. Those are
	// different answers and the topology distinguishes them via `advertises`.
	Advertised []AdvertisedChild `json:"advertised_children,omitempty"`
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
	//
	// P31-42: tokenFP is ALSO the principal a revocation frame arriving on
	// this link is attributed to (revokeArrival.assertedBy). It comes from
	// bindRelayIdentity, which reads the Bearer credential the socket
	// presented — so it is evidence of possession, not a claim. It is written
	// once here and never rewritten: the read loop that applies frames holds
	// it read-only, which is why it needs no lock of its own.
	tokenFP   string
	startedAt string
	// P30-01: what this peer last advertised about its own directly
	// connected agents, and a lock of its own. metadata is written by the
	// registration goroutine before the read loop starts, but an
	// advertised_children frame arrives LATER, on the read loop — so it
	// cannot borrow metadata's implicit single-writer ordering. advMu makes
	// the topology read race-free against that frame.
	advMu      sync.RWMutex
	advertised []AdvertisedChild
	advSeen    bool
	advHostID  string
	// P21-08: the durable per-link counter record for this relay id. It is
	// looked up from the server's store, not created here, so a reconnect
	// inherits the counts of the session it replaced.
	link *linkStat

	// P31-12 — what this link's L1 admission actually produced. secState is the
	// ONLY source for the peer surface's SecState field (writers below read it
	// rather than re-deriving from the posture): "plaintext" when no §5.1
	// exchange ran, "sealed" when it completed. secPeerID names the id the
	// handshake authenticated — compared against the registration's declared id
	// so a link cannot negotiate as one peer and register as another.
	// secTranscript is T₁, kept for the audit row only; it is a digest, not key
	// material. Written once before the read loop starts, read-only thereafter.
	secState   string
	secPeerID  string
	secTranscr string

	// P22-02: the last positive evidence that this peer is alive — session
	// creation, any inbound frame, or a pong. Never stamped by a read from
	// disk or by generating a response (§8.2). downReason is set only when
	// the liveness watchdog is the thing taking the link down, so the record
	// can name pong_timeout instead of a generic close.
	seenMu     sync.Mutex
	lastSeen   time.Time
	downReason string
	// P31-168G: down is set the moment the read loop starts tearing this link
	// down, BEFORE the down record is published. The two used to disagree for
	// the length of a store write: the record said "down" while the session
	// still sat in s.relays, and uplinkCollisionFor — which walks s.relays —
	// read that corpse as a live uplink and refused the host's redial with a
	// terminal FORWARD_DUPLICATE_HOST_UPLINK. Same flag, same lock as
	// downReason: it is liveness, not identity.
	down     bool
	done     chan struct{}
	doneOnce sync.Once

	// P31-170: closed when the registration handler has finished its startup
	// writes — peer_hello and the link-up deny-list sync — and is about to
	// enter the read loop. Tests that drive the link over real sockets wait
	// on this before acting: the session is in s.relays before those writes,
	// so waiting on the map alone let a revocation win the race with the
	// link's own convergence sync and the peer legitimately received BOTH
	// frames, which is what made TestP3144_CycleQuiescesWithOneApplyPerNode
	// read 5 receives instead of 4. Nil on literal test sessions; settled
	// treats nil as settled.
	startupDone chan struct{}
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

// markDown says this link's socket is gone. The read loop calls it at the head
// of its teardown, before the down record is written, so no reader can see the
// record say "down" while s.relays still offers this session as a live uplink.
// Idempotent.
func (rs *relaySession) markDown() {
	rs.seenMu.Lock()
	rs.down = true
	rs.seenMu.Unlock()
}

// isDown reports whether this link has started tearing down. It answers the
// liveness question that s.relays' presence used to answer by itself.
func (rs *relaySession) isDown() bool {
	rs.seenMu.Lock()
	defer rs.seenMu.Unlock()
	return rs.down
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
	// P31-32: bareName is the name the SERVER recorded for this channel at
	// admission — the advertised name as the relayed client declared it, or
	// the server-built fallback when it declared none. It exists so every later
	// identity question (is this peer revoked? which session does a revoke
	// terminate?) is answered from a value the client cannot re-spell after the
	// fact. Re-deriving it from agentID is possible — that is what
	// canonicalAgentID does — but only the recorded copy is proof.
	//
	// P31-23A: on a BLIND channel this is "" by construction — the hop never
	// read a name, so it records none. blind=true names that state explicitly
	// so the data loop never tries to decrypt a frame it is carrying.
	bareName string
	// P31-23A: blind marks a channel this hop carries without reading. Its
	// frames leave through sink; no local key is ever consulted for it, and it
	// holds no agent facts. False for a channel this hop terminates, which is
	// still served through the legacy fleet-key leg.
	blind bool
	// P21-04: sink carries this channel's inbound frames further up the
	// uplink when the policy re-forwards a relayed client. nil means the
	// client is served here.
	sink func([]byte)
	// onClose releases whatever the channel owns upstream (a forwarded link,
	// if the policy re-forwarded it). nil when nothing is owned.
	onClose func()
	// P31-22: the route header the peer declared on channel_open, as the
	// server recorded it. Display only — see route_claim.go: no identity,
	// admission, deny, routing or registry decision reads this field.
	// nil = no claim (the pre-P31-22 wire, or a channel with no readable
	// agent name to claim).
	routeClaim *recordedRouteClaim

	// P31-64 — THE HANDSHAKE'S TRANSPORT STATE (P31-62 §6.3).
	//
	// secPhase is the channel's state in the pre-registration exchange:
	// "" (no exchange), handshaking (the offer was read, the answer is being
	// built), sealed-pending-registration (the finish verified and the L3
	// record is installed; the registration has not arrived yet). sec is the
	// one live exchange's read slot.
	//
	// Guarded by secMu, NOT by channelsMu: agentID is a fact about identity
	// (written under channelsMu because topology readers walk it), while the
	// phase is written by the handshake's own goroutine and read by the
	// session read loop. Sharing one lock between them would put a
	// topology-wide reader lock in the handshake's path.
	secMu    sync.Mutex
	secPhase string
	sec      *secHandshake
	// secComposed is the L3 record key this channel's handshake installed —
	// relay/<link>/<name>. The endpoint dispatch asks for it BEFORE the
	// registration frame has named the agent, which is exactly why §2.1
	// composes the key at handshake time instead of renaming at registration.
	// Written once, on the handshake goroutine, before the phase becomes
	// sealed-pending-registration; read-only afterwards.
	secComposed string
	// secBound is the BARE name the completed exchange bound on this channel:
	// the sec_hello.agent_id the transcript T was built from, the peer's K2
	// signature verified over, and the pin was looked up under (P31-76).
	//
	// It is the one name this channel's key material belongs to. Registration
	// must declare the SAME name or the channel is refused (relay_ws.go,
	// registration arm), which is what makes secComposed, vc.agentID and the
	// name the L3 record is filed under a single string rather than three
	// derivations that happen to agree. Written on the handshake goroutine
	// with secComposed, before the phase flips; read-only afterwards.
	secBound string

	// P31-74 — THE CARRY DISPOSITION, DECIDED ONCE (P31-68 B1).
	//
	// carrySet records that the question "does this hop CARRY this channel?"
	// has been answered for this channel; carryAll is that answer. They exist
	// because the question used to be asked at two sites under two different
	// ids — the channel principal before a name arrived, the composed
	// relay/<link>/<name> at registration — and a per-agent relay_all row made
	// those two answers disagree. A hop negotiated the sealed handshake for a
	// channel it then forwarded: it held the payload keys of a channel it
	// carried.
	//
	// The first answer is the channel's answer for its whole life: an endpoint
	// for the first frame cannot become a carrier at registration, and a
	// carrier cannot become an endpoint. Guarded by secMu — written by the read
	// loop and by the handshake goroutine, read by the read loop's later sites.
	carrySet bool
	carryAll bool
	// carryDecidedUnder is the id the answer above was resolved from — the
	// composed relay/<link>/<name> when an exchange had proven the name, the
	// same composed id when only a claim named the channel, and "" when the
	// principal answered and nothing was recorded (P31-76). It is kept so
	// "decided, once" and "decided, once, from THE name" are separable claims.
	carryDecidedUnder string

	// P31-122: this channel has carried at least one frame that did NOT parse as
	// cleartext — i.e. the client behind it demonstrably seals. The refusal path
	// needs that fact because the evidence of key possession differs by
	// transport: a direct peer proves it by opening a frame, a relayed one
	// proves it by ARRIVING sealed, and a hop holding no key for the channel
	// cannot learn it any other way (P31-23A). Guarded by secMu like the phase,
	// written by the read loop. Never cleared: a channel that sealed once is a
	// channel whose client holds the key.
	sawSealed bool
}

// sealedTraffic reports whether this channel has carried sealed bytes.
func (vc *virtualConn) sealedTraffic() bool {
	vc.secMu.Lock()
	defer vc.secMu.Unlock()
	return vc.sawSealed
}

// noteSealedTraffic records that this channel carried a sealed frame.
func (vc *virtualConn) noteSealedTraffic() {
	vc.secMu.Lock()
	vc.sawSealed = true
	vc.secMu.Unlock()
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

// handleRelayConnection processes a WebSocket connection that has been
// identified as a relay (first message was BinaryMessage).
//
// presented is the credential the socket was ADMITTED with — the Bearer header
// value, captured before the upgrade. It is passed in rather than read from the
// registration body on purpose (P31-21 / F5): the body copy of the credential
// was removed from every producer because the header already authenticates the
// same socket, and a receiver that still sourced identity from the body would
// keep the removed field load-bearing.
func (s *Server) handleRelayConnection(conn *websocket.Conn, firstData []byte, presented string) {
	// P31-12 — the L1 sealed handshake is CONSUMED here, before anything else
	// reads the socket, and it is the first thing to happen because §5.1 says
	// so: the exchange runs before relay_register and relay_register then
	// travels on the link the exchange established.
	//
	// What this does NOT change: under the shipped default
	// (--uplink-sec=allow-plaintext) a v1.20.5 peer sends no offer, so
	// l1AdmitListener returns the SAME bytes untouched, no key is derived, no
	// file is read, and the registration below proceeds byte-identically. That
	// equality is a cell (TestP3112_AllowPlaintextIsByteIdentical), not a
	// promise in this comment.
	l1, l1ok := s.l1AdmitListener(conn, firstData, presented)
	if !l1ok {
		return // refused and closed with a named code
	}
	firstData = l1.firstData
	l1Sealed, l1PeerID, l1Transcript := l1.sealed, l1.peerID, l1.transcript

	// Parse the first frame (relay registration)
	magic, chanID, payload, err := parseRelayFrame(firstData)
	if err != nil {
		log.Printf("[server] relay frame parse error: %v", err)
		conn.Close()
		return
	}

	if chanID != 0 {
		log.Printf("[server] expected relay registration on channel 0, got channel %d", chanID)
		conn.Close()
		return
	}

	var reg struct {
		Type        string          `json:"type"`
		RelayID     string          `json:"relay_id"`
		Fingerprint string          `json:"fingerprint,omitempty"`
		Metadata    json.RawMessage `json:"metadata,omitempty"`
		// P31-21 (F5): an older relay still puts its credential here. The key
		// stays decodable so a mixed-version peer registers normally, but the
		// value is DELIBERATELY NOT READ — not for identity, not for a check,
		// not for a log. The credential in force is the one the socket was
		// admitted with (the Bearer header, passed in as `presented`).
		//
		// Accepting-and-ignoring is the whole backward-compat requirement: an
		// upgrade that started refusing old registrations would take the fleet
		// down at cutover, and a field that was always a copy of the header
		// carries no admission decision to lose.
		Token string `json:"token"`
	}
	if err := json.Unmarshal(payload, &reg); err != nil {
		log.Printf("[server] relay registration parse error: %v", err)
		conn.Close()
		return
	}

	if reg.Type != "relay_register" {
		log.Printf("[server] expected relay_register, got %s", reg.Type)
		conn.Close()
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

	// P30-17: ONE server-to-server uplink per host. A second registration that
	// claims a host already holding a live uplink is refused with its own code
	// and the winner's name, never listed beside its twin. Placed after the
	// allowlist gate so a relay that is not allowed at all is not told about
	// another host's listeners, and before bindRelayIdentity so a refused
	// registration binds no credential.
	if derr := s.refuseDuplicateHostUplink(relayID, meta); derr != nil {
		duplicateUplinkRefusals.refused(duplicateUplinkClass, relayID, strings.TrimSpace(meta.HostID))
		log.Printf("[server] relay %s refused: %v", relayID, derr)
		s.auditPeer(relayID, "relay.refused", derr.Error(), map[string]any{"code": RefusalDuplicateHostUplink})
		s.refuseRelayRegistration(conn, magic, derr)
		return
	}

	// P21-07: bind the credential this socket was ADMITTED with to this
	// relay's identity. P31-21 (F5) changed only the SOURCE: it is the Bearer
	// header (authHeader, captured before the upgrade) rather than the
	// registration body, which no longer carries a credential. The record
	// returned carries the fingerprint only; the credential itself stays out
	// of the session and out of every response.
	//
	// An empty `presented` is the honest reading of two different peers: a
	// server with auth disabled (nothing to present) and a relay whose header
	// this build did not capture. bindRelayIdentity already states the policy
	// for that case — a shared-scope record accepts the absence, a per-node
	// one refuses — so the removal does not weaken that rule, it only stops
	// feeding it a copy.
	ident, ierr := s.bindRelayIdentity(relayID, presented, refFingerprint(reg.Fingerprint))
	if ierr != nil {
		log.Printf("[server] relay %s refused: %v", relayID, ierr)
		s.refuseRelayRegistration(conn, magic, ierr)
		return
	}

	// P31-12: what the link CARRIED, decided by the admission above and
	// recorded on the session so every surface that reports a peer answers from
	// one value. A link the handshake did not run on is plaintext — including a
	// link where this server offered nothing because its posture is
	// allow-plaintext. Never inferred from the posture: a `require` server
	// talking to a peer that failed would never reach here at all.
	secState := peerSecStatePlaintext
	if l1Sealed {
		secState = peerSecStateSealed
	}

	session := &relaySession{
		relayID:    relayID,
		magic:      magic,
		conn:       conn,
		channels:   make(map[uint32]*virtualConn),
		metadata:   meta,
		chain:      chain,
		tokenFP:    ident.TokenFP,
		startedAt:  time.Now().UTC().Format(time.RFC3339),
		link:       s.linkStats.forRelay(relayID),
		done:       make(chan struct{}),
		startupDone: make(chan struct{}),
		secState:   secState,
		secPeerID:  l1PeerID,
		secTranscr: l1Transcript,
	}
	if meta != nil {
		// P21-08: the link is up and this is where the chain read finds it.
		// A successful registration also clears the previous failure.
		session.link.registration(meta.ListenAddr)
		// P30-01 B: adopt the peer's client claim made at registration. Only
		// a non-nil slice is a claim — a relay too old to send the field
		// leaves advSeen false, which topology renders as `advertises`
		// ABSENT rather than false, so "too old" never reads as "has none".
		//
		// P30-06 F5: this is the ONLY live path for an advertisement, and it
		// had no cap. A peer claiming 5000 children rendered 5000 nodes in an
		// operator's browser. The cap is applied here, before the claim is
		// recorded, so nothing downstream ever sees an unbounded set.
		if meta.Advertised != nil {
			session.setAdvertisement(capAdvertisement(relayID, meta.Advertised), meta.HostID)
		}
	}

	// P31-25B: ONE relay id, ONE principal — and when it is not, the split is
	// NAMED instead of silent. The arrival path used to assign
	// `s.relays[relayID] = session` unconditionally: nothing asked whether the
	// arriving session had any claim to the id it displaced, so possession of
	// the shared fleet credential was enough.
	//
	// The comparison is the identity the handshake actually carries — the
	// peer's DECLARED server_id — and decide+install happen under ONE relayMu
	// hold, so no registration can slip between the check and the write.
	//
	// WHY THIS ADMITS RATHER THAN REFUSES: "same relay_id + different
	// server_id + shared credential" is exactly the shape P31-08's
	// TestP3108_TwoPeersOnOneLinkBothSurvive pins as accepted (two different
	// peers reusing one client-supplied link id, both records kept). Refusing
	// here re-opens that unit; measured, that cell goes red with a refusal in
	// place. So floor 1 takes its audit-row branch and floors 2-4 do the
	// structural work: the displaced socket is told, cannot mint, and its row
	// can never read down+socket_open.
	displaced, differentPrincipal := s.admitRelaySession(session)

	// P22-02: the peer is a record from the moment its socket is up. A
	// displaced session of the same id is marked replaced so an operator sees
	// the collision instead of a silent swap (F4).
	//
	// P31-25B floor 1+3: announceSupersession writes the both-principals audit
	// row when the arrival crossed principals, and in every case NAMES the end
	// of the displaced socket. Before this a displaced socket received no close
	// frame, no refusal and no log — it kept serving its own channels while its
	// durable row read state=down with state_reason=socket_open.
	s.announceSupersession(displaced, session, differentPrincipal)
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

	// P31-11: the link is up, so the deny list converges NOW. This is the half
	// that closes the disconnected-peer gap: a revocation written while this
	// peer was away is in the local set and travels in this sync, with no
	// outbox to keep in step with it. Written before the read loop starts, on
	// the same socket and the same write mutex peer_hello used, so no data
	// frame can be interleaved into the sequence.
	s.sendDenyListSync(session)
	// P31-170: the startup writes are done; a test rig may now treat the link
	// as ready (see relaySession.startupDone).
	if session.startupDone != nil {
		close(session.startupDone)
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

		// P31-23A — BLIND HOP: this server consults NO key for a relayed
		// channel and derives NO identity from the bytes inside it.
		//
		// What was here until this unit: decryptAgentPayload(payload) — the
		// fleet-global E2E key — then a plaintext Envelope parse and an
		// AgentInfo parse, and every consumer below was fed from that ONE
		// decode. That worked only while one key opened the entire fleet. With
		// per-agent sessions the hop holds nothing that opens the channel, so
		// the decode cannot be supplied; and an id read out of the relayed
		// payload is a name the RELAY chose, not an identity it cannot mint
		// (P31-01 §E4, P31-03 §6.1).
		//
		// So the read is now structural, and it is the only read:
		//
		//	readRelayedFrame  parses CLEARTEXT JSON — parsing is not decrypting,
		//	                  and the shipped posture (e2e off) is cleartext, so
		//	                  every refusal and every consumer below keeps the
		//	                  inputs it had;
		//	!Cleartext        the bytes are sealed and this hop has no key. They
		//	                  are forwarded as OPAQUE bytes or refused by name —
		//	                  never parsed, never guessed at.
		//
		// The pre-decode bytes were already what a re-forwarded channel carried
		// (payloadRaw, P28-09 site c); what changes is that they are now the
		// ONLY bytes this hop has for a sealed channel.
		payloadRaw := payload
		frame := readRelayedFrame(payload)
		// P31-122: a frame that did not parse as cleartext is this channel's
		// proof that its client seals — recorded before every refusal arm below
		// so the refusal that may follow knows the agent can open a sealed
		// answer. Recording is not deciding: nothing here admits, denies or
		// routes on the fact.
		if !frame.Cleartext {
			vc.noteSealedTraffic()
		}

		// P31-23A — the posture rule the decrypt used to provide for free. With
		// the E2E posture ACTIVE, a frame that is readable as cleartext is the
		// silent downgrade the direct path already refuses (P23-14 b): before
		// this unit the decrypt of a plaintext frame failed and produced this
		// exact answer. Removing the decrypt must not remove the rule with it.
		if frame.Cleartext && s.e2eMgr != nil && s.e2eMgr.IsActive() {
			// P31-82 — DOOR 1 OF THE ORPHAN SET: THE DOWNGRADE REFUSAL DROPPED
			// NOTHING. The drop is INSIDE this arm and must stay inside it: the
			// block is a refusal's teardown, not a per-frame housekeeping step,
			// and an unconditional copy above the condition would drop a live
			// channel's record on its first sealed frame.
			//
			// This arm runs BEFORE the handshake dispatch and before every
			// admission point, so it sees channels of BOTH kinds: an unregistered
			// one that completed the exchange (composedID() set, agentID "") and
			// an admitted one. For either, the refusal below tears the channel
			// down through releaseRefusedRelayChannel, whose owned block clears
			// route/link/registry/session/token and — deliberately, see its
			// comment — no payload record. Nothing else dropped it either, so one
			// readable frame left the exchange's record installed under a key no
			// live channel answers for, and recordRelayedL3Session refuses a
			// collision for the life of the process: the proven name was answered
			// RELAY_CHANNEL_ALREADY_SEALED on every later handshake on this link.
			// Measured at f1391d4 by TestP3182_CleartextDowngradeDropsRecord.
			//
			// Same idiom as the four doors before it — the record's own ownership
			// token, never a bare key — so a live replacement that already owns
			// this id keeps its keys. The gate is the COMPOSED ID and not
			// agentID == "": a registered channel owns its record under the same
			// composed id and orphans it exactly the same way here.
			// P31-128 §3 (U2): the record is dropped INSIDE refuseRelayChannel,
			// AFTER the refusal is authored. This block used to run first, which
			// is why the refusal for a sealed channel could not be sealed under
			// the record it was answering — the keys were already gone.
			s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
				Code:    "E2E_KEY_REQUIRED",
				AgentID: blindChannelPrincipal(session.relayID, chanID),
				Reason: fmt.Sprintf("relay %s channel %d: plaintext frame on an E2E-active server — refusing the silent downgrade (E2E_KEY_REQUIRED)",
					session.relayID, chanID),
			})
			log.Printf("[server] relay %s channel %d REFUSED: E2E_KEY_REQUIRED (plaintext frame, posture active)", session.relayID, chanID)
			continue
		}

		// P31-64 — THE HANDSHAKE TRANSPORT'S DISPATCH (P31-62 §6.3).
		//
		// It runs BEFORE the blind-admission refusal below, and that ordering is
		// deliberate and load-bearing: a sealed hello arrives on an unnamed
		// channel, and while a deny list is in force the blind branch refuses
		// every un-nameable arrival — which is every sealed handshake on an F3
		// server. A hello is a HANDSHAKE frame, not an arrival with an identity
		// to clear; the deny question is asked where it belongs, at the
		// registration frame, against the name that registration declares.
		//
		// While the channel is handshaking this branch also keeps its frames out
		// of the L3 dispatch entirely: they are fleet-sealed, they precede the
		// record, and offering one to the arrival dispatch is what builds a
		// registry row out of a signature frame.
		//
		// P31-69 — THE DISPOSITION IS DECIDED BEFORE ANY OF THAT (P31-68 B1).
		//
		// Until this unit the dispatch above ran for EVERY frame, and the carry
		// decision lived below it inside the unnamed-sealed branch. A hop whose
		// policy says it CARRIES a channel therefore answered a sec_hello on
		// that channel, completed the exchange and installed an L3 record — it
		// ended up holding the payload keys of the very channel it forwards.
		// The disposition is the operator's declaration of this hop's role and
		// it is knowable from server-side facts alone (link id + channel
		// number), so it is asked FIRST: a carried channel's handshake frames
		// never reach the exchange, and take the opaque carry path instead.
		//
		// The ENDPOINT arm is untouched: `!carry` runs the dispatch exactly as
		// before, byte for byte. And nothing here relaxes the blind-admission
		// refusal below — a carried channel that arrives sealed while a deny
		// list is in force now falls THROUGH to it, which is the same answer
		// p3123a's deny cell requires and the only answer a hop that cannot
		// name the peer may give.
		// P31-74 — ONE QUESTION, ASKED ONCE, UNDER THE STRONGEST KEY AVAILABLE
		// (P31-68 B1, the canary gate).
		//
		// P31-69 asked this question here under the CHANNEL PRINCIPAL
		// (relay/<link>/ch<n>) while the registration path asked it under the
		// COMPOSED id (relay/<link>/<name>). One operator row, two answers: a
		// per-agent relay_all row on the name left this guard answering `local`,
		// so the exchange below ran and installed the payload keys of a channel
		// this hop then carried.
		//
		// The name is now read from the frame itself before the question is
		// asked — from the offer when the frame is one (the transcript binds
		// sec_hello.agent_id to the registration's name) and from a readable
		// AgentInfo otherwise. That is a peek, not a negotiation: no pin, no
		// state, no record. The answer is recorded on the channel, so the
		// branch below and the registration forward branch read it instead of
		// re-deriving it from their own key.
		carryName := relayedFrameAgentName(frame)
		if hello, offered := s.relayedOfferFor(payload, frame); offered {
			carryName = hello.AgentID
		}
		if s.relayedChannelCarries(session, vc, chanID, carryName) {
			// A carried channel owns no exchange. If one is in flight — the
			// policy was flipped to carry mid-handshake — release it with the
			// ABORT answer, which writes nothing to a peer that has a live
			// channel, and let this frame take the carry path with every other
			// opaque frame on the channel.
			if vc.phase() != "" {
				vc.abort()
			}
		} else if s.dispatchRelayedHandshake(session, vc, payload, frame) {
			continue
		}

		if !frame.Cleartext && vc.agentID == "" {
			// ADMISSION POINT 1 — the deny question's home, and it is asked
			// with the NAME THE FRAME YIELDS (P31-125).
			//
			// Until this unit the answer here was "DENIED — this hop cannot
			// name the peer". That was true of the hop's own parse
			// (readRelayedFrame consults no key) and FALSE of this server: the
			// endpoint arm below opens exactly these frames, with the fleet key
			// as the v0 floor for a peer that negotiated nothing, and the name
			// it recovers is the name registration composes. The canary on
			// v1.20.9 measured the cost of asking the wrong question: with ONE
			// unrelated revocation on the list, every sealed relayed client was
			// refused FORWARD_AGENT_REVOKED while v1.20.6 admitted the same
			// client in the same posture.
			//
			// So the open happens FIRST, once, and the deny question is asked
			// with its answer: denyDecision(composed, name) — the ONE deny
			// authority — refuses only when the name is actually on the list,
			// and the refusal it produces names the agent and the matched name.
			//
			// WHAT DOES NOT CHANGE, and must not:
			//   - an arrival whose open yields no name is still refused blind
			//     (blindAdmissionRefusal below): relayedOpenNoKey /
			//     relayedOpenNotEnvelope / relayedOpenFault, or a frame that
			//     decodes into an AgentInfo declaring nothing. That is the
			//     honest fail-closed case and it is not loosened;
			//   - a CARRIED channel is never opened here. A hop that forwards
			//     bytes holds no key for them (P31-23A, P31-51), so it cannot
			//     name the peer and the blind answer stands — the same answer
			//     p3123a's deny cell requires;
			//   - E2E_KEY_REQUIRED for a plaintext registration is decided above
			//     this branch and is untouched;
			//   - an agent that IS on the deny list is still refused, now by
			//     name instead of for being un-nameable.
			//
			// ONE FRAME, ONE OPEN — the L3 ledger's own rule. The open below IS
			// the open the endpoint arm would make; that arm reads this result
			// rather than decrypting the same payload twice, because a second
			// open would re-commit a seq the first one already committed and
			// fault the channel.
			principal := blindChannelPrincipal(session.relayID, chanID)

			// DISPOSITION — READ, NOT RE-DERIVED (P31-74 / P31-68 B1).
			//
			// This site used to ask the SAME question a second time, under a
			// DIFFERENT key: `forwardPolicyFor(agentID)` with the composed
			// relay/<link>/<name>, while the guard above asked it with the
			// channel principal. An operator's per-agent relay_all row made
			// the guard answer `local` (so the hop negotiated and installed
			// the payload keys) and this site answer `relay_all` (so the hop
			// carried the channel). One channel, two roles, both at once.
			//
			// There is now one answer per channel, recorded the first time it
			// is asked. carryName is the name this frame declares, and it is
			// the same id registration composes, so asking here would return
			// the same value — but asking is what allowed the two answers to
			// diverge, so this site reads instead. A channel that has not been
			// asked yet (a cleartext frame that names nothing) is asked here,
			// once, under the name it carries.
			carry := s.relayedChannelCarries(session, vc, chanID, carryName)

			// P31-125 — the single open, hoisted above the deny question. A
			// carried channel keeps its blindness: no key is consulted for
			// bytes this hop forwards.
			var opened relayedFrame
			openedVerdict := relayedOpenNoKey
			var openedErr error
			if !carry {
				opened, openedVerdict, openedErr = s.openRelayedEndpointFrame(payload, vc.composedID(), principal)
			}

			if s.revocationsInForce() {
				// WHICH NAME THE DENY QUESTION IS ASKED WITH. relayedFrameAgentName
				// reports "" unless the frame is a readable AgentInfo, which is
				// exactly the "no name to clear" case below.
				name := ""
				if openedVerdict == relayedOpenOK {
					name = relayedFrameAgentName(opened)
				}
				composed := vc.composedID()
				if name != "" && composed == "" {
					// No exchange ran, so no record key exists yet: the id this
					// admission will build IS this composition, and asking under
					// it keeps the answer scoped to THIS link. A bare "" would be
					// the direct transport's spelling and would consult another
					// link's composed entries (the cross-link widening
					// agent_identities.go:29-39 forbids).
					composed = relayedL3ID(session.relayID, name)
				}

				// P31-80 — THE LIVE NAMELESS DOOR, AND THE DENY DOOR BESIDE IT.
				// P31-79 §E named
				// relay_ws.go:988 as the second of the two pre-binding
				// refusal sites, but measurement shows :988 is UNREACHABLE
				// for a negotiated channel: a sealed registration whose open
				// yields no name is refused HERE first, so the shape branch
				// below never sees it. The orphan P31-79 measured in Q12/Q13
				// is this site's: the exchange installed a record, this
				// refusal releases the channel, and nothing dropped the
				// record — so the honest peer's next handshake on this link
				// answers RELAY_CHANNEL_ALREADY_SEALED for the process life.
				//
				// THE DROP IS A REFUSAL'S TEARDOWN, SO IT LIVES INSIDE THE
				// ARM THAT REFUSES (P31-126). It used to sit ONCE,
				// unconditionally, above the name branch — and so ran on the
				// CLEAN-name path too, which refuses nothing: the peer was
				// admitted with the L3 record its own exchange had just
				// installed already deleted. Every later L3 frame on that
				// channel then failed to open ("undecryptable frame at the
				// endpoint — dropped"), and under --payload-seal=require the
				// floor refused the honest peer PEER_ADMITTED_DENIED for
				// "did not negotiate payload_seal v1" one statement after
				// this block deleted the record that says it did. Same rule
				// the downgrade arm at the top of this loop already states:
				// an unconditional copy above the condition would drop a
				// live channel's record.
				//
				// THE SAME IDIOM as the binding arm, and the same ownership
				// token: a channel that never negotiated has no composed id
				// and this is a no-op; a channel that did drops only its own
				// record.
				if name != "" {
					// THE FRAME YIELDED A NAME, so the deny question is
					// answerable and only its answer may refuse. A clean name
					// falls through to the admission below with the SAME
					// opened frame — this is the canary's cell B: a deny list
					// naming someone else must not refuse an innocent peer.
					// NOTHING BELONGS ABOVE THIS `if`, on either side of it:
					// the record survives to serve the admission when the
					// answer is clean.
					if s.denyDecision(composed, name) {
						// P31-128 §3 (U2): drop happens in refuseRelayChannel,
						// after authoring — see the note there.
						s.refuseRelayChannel(session, chanID, revokeRefusal(composed, name))
						log.Printf("[server] relayed agent %s REFUSED: revoked at admission (link %s channel %d, matched bare name %q)",
							composed, session.relayID, chanID, name)
						continue
					}
				} else {
					// NO NAME FROM THE OPEN: relayedOpenNoKey /
					// relayedOpenNotEnvelope / relayedOpenFault, an AgentInfo
					// declaring nothing, or a carried channel this hop holds
					// no key for. Unchanged, and deliberately not loosened:
					// an un-nameable arrival is still refused blind
					// (P31-33/P31-35, p3123a's deny cell, gate action 2).
					//
					// P31-126 — THE SECOND REFUSAL ARM, AND ITS OWN DROP. The
					// teardown belongs to the refusal, so this arm carries a
					// copy rather than inheriting one hoisted above the branch:
					// the blind refusal is exactly the case P31-80 measured,
					// and a refusal that released the channel without dropping
					// the record would answer RELAY_CHANNEL_ALREADY_SEALED on
					// every later handshake for this name, for the process
					// life.
					// P31-128 §3 (U2): the record is dropped inside
					// refuseRelayChannel, after the refusal is authored.
					s.refuseRelayChannel(session, chanID, blindAdmissionRefusal(session.relayID, chanID))
					log.Printf("[server] relayed channel relay/%s/ch%d REFUSED: %s (sealed, no readable name, and a deny list is in force — an un-nameable arrival cannot be cleared)",
						session.relayID, chanID, RefusalAgentRevoked)
					continue
				}
			}

			if !carry {
				// ---- ENDPOINT: this server terminates the channel ----------
				// P31-61 — the SAME dispatch the direct arrival path runs
				// (server_ws.go:685) is asked here: an L3 record wins, an
				// unauthenticated L3 frame is dropped and never parsed, a seq
				// fault fails the CHANNEL, and the fleet-key open survives
				// only as the v0 floor for a peer that negotiated nothing.
				// P31-64: the composed id is asked FIRST when this channel completed
				// a handshake. It is the key the exchange installed, and the frame
				// that carries the registration is sealed under it — the principal
				// (relay/<link>/ch<n>) can never own that record, so asking only the
				// principal would fall back to the fleet token and refuse the very
				// registration the exchange just negotiated.
				//
				// P31-125 — THIS IS THE SAME OPEN, READ NOT REPEATED. The
				// dispatch ran once above (the deny question needs its answer);
				// opening the payload a second time would re-commit a seq the
				// first open already committed and fault a healthy channel.
				f, verdict, derr := opened, openedVerdict, openedErr

				switch verdict {
				case relayedOpenFault:
					// The ledger is unrecoverable: every later honest frame
					// would be refused too, so the channel is dead while still
					// counting bytes. Torn down exactly as channel_close tears
					// one down, and NOTHING diagnostic goes to the peer — the
					// five audit fields are the local line only.
					log.Printf("[server] relay %s channel %d: L3 seq fault at this ENDPOINT — channel torn down (%v)",
						session.relayID, chanID, derr)
					// P31-82 — DOOR 2, THE PRE-REGISTRATION SEQ FAULT. The twin at
					// the `!frame.Cleartext` dispatch carries the same block; they
					// are two branches, not one line, and a fix in one leaves the
					// other a door. The ledger says this channel is unrecoverable,
					// so the channel dies here — and the record the exchange
					// installed used to survive the channel that owned it, keeping
					// the proven name reserved on this link for the process life.
					if filed := vc.composedID(); filed != "" {
						if s.dropL3SessionOwnedBy(filed, vc) {
							s.dropSealedSession(filed)
							log.Printf("[server] relay %s channel %d: seq fault — dropped the composed record %q of the channel it tore down", session.relayID, chanID, filed)
						}
					}
					s.releaseRefusedRelayChannel(session, chanID)
					continue
				case relayedOpenL3Drop:
					// A frame that did not authenticate is not a frame.
					log.Printf("[server] relay %s channel %d: L3 frame did not authenticate — dropped, never parsed (%v)",
						session.relayID, chanID, derr)
					// P31-78 (fix 3, P31-77's Q5) — AN UNOPENABLE REGISTRATION
					// LOSES THE CHANNEL, AND THE RECORD WITH IT.
					//
					// This is the third door into the lockout, and the only one
					// that emits nothing at all. A registration sealed under the
					// right keys but a DIFFERENT AAD never opens; with no name to
					// compare, the binding arm cannot fire, so no refusal is
					// written and — before this unit — the record the exchange
					// installed stayed behind. Measured at d903ab8 (identically
					// at 47689cc): framesOnChan=0, codes=[], record installed,
					// and every later handshake for that name on this link was
					// answered RELAY_CHANNEL_ALREADY_SEALED for the process life.
					// A peer did not even need the name split; garbage after a
					// valid exchange was enough.
					//
					// DECISION: DROP, and release the channel with it. The keys
					// are NOT deliberately kept. A record whose only possible
					// consumer is a registration frame that cannot be read is not
					// a session — it is a reservation on the name, and the name
					// outlives the reservation.
					//
					// WHY THE INJECTION OBJECTION DOES NOT MOVE THIS. A frame
					// that fails to open at this site could in principle be
					// forged by the relay rather than sent by the peer, and
					// dropping the record would then cost an honest peer its
					// handshake. The relay holds that power already and without
					// any forgery: it can send channel_close (see the teardown
					// site above, which now drops the same record), it can stop
					// forwarding, it can open a second channel under the same
					// name. What the relay cannot do is escape the seq ledger —
					// the ledger is not committed by a frame that fails to open
					// (decryptAgentPayloadL3 checks WITHOUT committing), so a
					// forged frame burns nothing and the honest registration at
					// seq 1 still opens on a channel whose record survives. The
					// cost of the alternative is unbounded (one name, one link,
					// for the life of the process, per forged frame); the cost
					// of this one is one re-handshake.
					//
					// NOTHING DIAGNOSTIC GOES TO THE PEER: P31-61's rule for an
					// unauthenticated frame, and the peer that receives a refusal
					// for a frame it did not send learns nothing useful.
					if filed := vc.composedID(); vc.agentID == "" && filed != "" {
						if s.dropL3SessionOwnedBy(filed, vc) {
							s.dropSealedSession(filed)
							log.Printf("[server] relay %s channel %d: unopenable pre-registration frame — dropped the record it can never admit (%q)", session.relayID, chanID, filed)
						}
						s.releaseRefusedRelayChannel(session, chanID)
					}
					continue
				case relayedOpenNoKey:
					// No key here at all: a channel this server cannot read and
					// will not carry is refused by name, never served blind.
					reason := "no key material for this channel"
					if derr != nil {
						reason = derr.Error()
					}
					s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
						Code:    "E2E_KEY_REQUIRED",
						AgentID: principal,
						Reason: fmt.Sprintf("relay %s channel %d carries a sealed payload and this endpoint holds no key for it (%s): "+
							"a channel that can be neither read nor carried is refused, never served blind",
							session.relayID, chanID, reason),
					})
					log.Printf("[server] relay %s channel %d REFUSED: E2E_KEY_REQUIRED (sealed, endpoint holds no key)", session.relayID, chanID)
					continue
				case relayedOpenNotEnvelope:
					// P31-82 — DOOR 3: the frame OPENED under the record's own keys
					// at the next seq (so it authenticated and the ledger
					// committed) and its plaintext is not an envelope. The refusal
					// below releases the channel; nothing dropped the record the
					// exchange had just installed, so the proven name stayed
					// reserved and every later handshake answered
					// RELAY_CHANNEL_ALREADY_SEALED for the life of the process.
					// Fourteen bytes the relay can mint, no key, no forgery.
					// Measured at f1391d4 by TestP3182_NotEnvelopeDropsRecord.
					// P31-128 §3 (U2): the record is dropped inside
					// refuseRelayChannel, after the refusal is authored.
					s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
						Code:    "E2E_KEY_REQUIRED",
						AgentID: principal,
						Reason:  fmt.Sprintf("relay %s channel %d: decrypted frame is not an envelope", session.relayID, chanID),
					})
					continue
				}
				frame = f
				log.Printf("[server] relay %s channel %d: sealed payload opened at this ENDPOINT (per-agent L3 record when one exists, fleet key as the v0 floor; no forwarding on this channel)", session.relayID, chanID)
				// Fall through: the cleartext admission below runs on the
				// plaintext, with every refusal and consumer it always had.
			} else {
				// ---- CARRY: this hop forwards the channel and stays blind ----
				// Same admission accounting as the named path: a blind channel
				// is still a client this link admitted.
				if !s.admitInbound(principal, true) {
					log.Printf("[server] relayed channel %s: rate/concurrency limit refused (link %s)", principal, session.relayID)
					continue
				}

				link, ferr := s.forwardArrival(principal, session.chain, func(p []byte) {
					_ = vc.WriteMessage(websocket.TextMessage, p)
				}, payloadRaw)
				if ferr != nil {
					// P31-128 §3 (U2): authoring happens inside
					// refuseRelayChannel, before it drops the record.
					s.refuseRelayChannel(session, chanID, ferr)
					log.Printf("[server] relayed channel %s refused: %v", principal, ferr)
					continue
				}
				if link == nil {
					s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
						Code:    "E2E_KEY_REQUIRED",
						AgentID: principal,
						Reason: fmt.Sprintf("relay %s channel %d carries a sealed payload: this hop holds no key for it and no live uplink carries it",
							session.relayID, chanID),
					})
					log.Printf("[server] relay %s channel %d REFUSED: E2E_KEY_REQUIRED (sealed, no live uplink)", session.relayID, chanID)
					continue
				}

				// P31-23A acceptance 5 — what the hop holds for a blind channel:
				// the principal (link id + channel number, both server-side
				// facts), the sink that carries its bytes upstream, and NOTHING
				// about the agent. No name, no version/os/arch/mode/caps, no mint
				// registry record — a record here would mint a name-keyed
				// identity from bytes this hop cannot read.
				session.channelsMu.Lock()
				vc.agentID = principal
				vc.bareName = ""
				vc.blind = true
				session.channelsMu.Unlock()
				vc.sink = func(p []byte) { _ = link.Send(p) }
				vc.onClose = link.Close
				s.setRelayRoute(principal, "", session.relayID, chanID, vc)
				s.noteRelayedAgent(session, principal)
				log.Printf("[server] relay %s channel %d admitted BLIND as %s (sealed payload forwarded as %d opaque bytes via %s; no local identity held)",
					session.relayID, chanID, principal, len(payloadRaw), link.Via)
				continue
			}
		} else if !frame.Cleartext {
			// A live channel carrying bytes this hop cannot read.
			if vc.blind {
				// A CARRIED channel: its frames left through vc.sink above.
				// Reaching here means no sink is installed, so there is
				// nothing this hop can do with them — say so.
				log.Printf("[server] relay %s channel %d: sealed frame on a carried channel with no sink — dropped", session.relayID, chanID)
				continue
			}
			// An ENDPOINT channel (admitted through the terminate path). P31-61:
			// it asks the SAME dispatch the termination branch and the direct
			// arrival path ask. The CARRY path never reaches this code (a blind
			// channel returns above), and a failed open is still a drop with a
			// cause, never a pass-through.
			f, verdict, derr := s.openRelayedEndpointFrame(payload, vc.agentID, blindChannelPrincipal(session.relayID, chanID))
			switch verdict {
			case relayedOpenFault:
				// The ledger is unrecoverable: the channel dies, exactly as
				// channel_close tears one down, and the peer is told nothing.
				log.Printf("[server] relay %s channel %d: L3 seq fault at this ENDPOINT — channel torn down (%v)",
					session.relayID, chanID, derr)
				// P31-82 — DOOR 2, THE SECOND DISPATCH SITE (a REGISTERED channel).
				// releaseRefusedRelayChannel clears the route, the link's live set,
				// the registry row, the session and the token for a channel that
				// owns its conns entry — and no payload record, deliberately. So a
				// registered channel's seq fault also stranded its keys, and the
				// name it registered could never be taken on this link again.
				if filed := vc.composedID(); filed != "" {
					if s.dropL3SessionOwnedBy(filed, vc) {
						s.dropSealedSession(filed)
						log.Printf("[server] relay %s channel %d: seq fault — dropped the composed record %q of the channel it tore down", session.relayID, chanID, filed)
					}
				}
				s.releaseRefusedRelayChannel(session, chanID)
				continue
			case relayedOpenL3Drop:
				log.Printf("[server] relay %s channel %d: L3 frame did not authenticate — dropped, never parsed (%v)",
					session.relayID, chanID, derr)
				continue
			case relayedOpenNoKey:
				log.Printf("[server] relay %s channel %d: undecryptable frame at the endpoint — dropped (%v)", session.relayID, chanID, derr)
				continue
			case relayedOpenNotEnvelope:
				log.Printf("[server] relay %s channel %d: decrypted frame is not an envelope — dropped", session.relayID, chanID)
				continue
			}
			frame = f
		}

		env := frame.Env

		// If this is a new channel with no agentID yet, the first message
		// should be the agent's registration (AgentInfo in Result).
		if vc.agentID == "" {
			if frame.Named {
				info := frame.Info
					// P31-32: the advertised name must be a NAME before it can
					// be an identity. A relayed client that spells "relay/" or
					// any '/' into it is composing an id the server alone
					// composes, which is exactly how the 8b01c2e bypass landed:
					// the deny list held "offender", the client sent
					// "relay/y/offender", and one hop of canonicalisation
					// returned the name the operator never revoked. Refused by
					// name here, before anything is built from it.
					// P31-33 (action 2): an EMPTY name is not an identity when a
					// deny list is in force. The minted fallback below is
					// relay-<link>-ch<n>, unique per channel, so it can never be
					// spelled on a bare-name deny list — meaning a revoked agent
					// that simply omits `name` reconnects into the one identity
					// the operator cannot revoke. The client chooses that empty
					// string; the argument at revoke_enforcement.go:69-74 ("the
					// client did not choose it") is about the MINTED id, and it
					// does not survive the observation that the client chose the
					// absence. Refused with the shape code, before anything is
					// built from it, and only while a revocation exists: on a
					// server that has revoked nobody there is nothing to evade,
					// so pre-upgrade nameless clients keep working unchanged
					// (TestP3133_NamelessAgentAdmittedWhenNoDenyList).
					if info.Name == "" && s.revocationsInForce() {
						// P31-82 — DEAD BY CONSTRUCTION, AND NOW SAID SO.
						//
						// P31-80 correctly measured that the LIVE nameless door is
						// ADMISSION POINT 1 (the sealed blind-admission refusal
						// above) and left this branch as a band. It then explained
						// the band with a mechanism that cannot occur: it claimed
						// the gate is reachable only by a READABLE frame and
						// concluded "no exchange ran, so composedID() is empty".
						// The conclusion is right; the stated route is not. A
						// readable (cleartext) frame on a composed channel is
						// refused ABOVE, by the downgrade arm at the top of this
						// loop, on every E2E-active server — the only shipped
						// posture — and under `--e2e=false` no sealed exchange
						// completes while a deny list is in force (admission point
						// 1 refuses the hello), so no composed id can exist
						// either. Both branches measured by P31-81 §B1 and
						// re-derived from this file at f1391d4.
						//
						// So this arm is UNREACHABLE under both shipped postures
						// and the drop below is a band no execution can fire. It is
						// kept, under the record's own token, for ONE reason: a
						// future edit that lets a readable frame reach a composed
						// channel would otherwise reopen the lockout here silently,
						// and the band costs one nil check on a path that already
						// returned an error. It is NOT part of the door set and no
						// cell can turn it RED — a control for it would be the
						// fifth no-failure-mode control in this chain. Every door
						// this unit closes has a cell that fails without its fix.
						// P31-128 §3 (U2): the record is dropped inside
						// refuseRelayChannel, after the refusal is authored.
						reason := "relayed client declared no name — a server-minted id cannot be on the deny list; set a name on this client"
						s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
							Code:    RefusalAgentNameShape,
							AgentID: fmt.Sprintf("relay/%s/ch%d", session.relayID, chanID),
							Reason:  fmt.Sprintf("relayed on link %s channel %d: %s", session.relayID, chanID, reason),
						})
						log.Printf("[server] relayed agent on link %s channel %d REFUSED: %s (nameless, deny list in force)",
							session.relayID, chanID, RefusalAgentNameShape)
						continue
					}
					if reason, bad := relayShapeRefusal(info.Name); bad {
						// P31-80 — DOOR FIFTH, the same defect as the
						// nameless branch above and the one P31-79 §E
						// MEASURED: the registration opened cleanly (right
						// keys, right AAD) and is refused here for NAME SHAPE,
						// upstream of the binding comparison at :1037, so this
						// `continue` left the exchange's record installed and
						// the honest peer's later handshake answered
						// RELAY_CHANNEL_ALREADY_SEALED for the process life.
						// Same idiom as the binding arm; same ownership token,
						// because it is the only over-drop guard here.
						// P31-128 §3 (U2): the record is dropped inside
						// refuseRelayChannel, after the refusal is authored.
						s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
							Code:    RefusalAgentNameShape,
							AgentID: fmt.Sprintf("relay/%s/ch%d", session.relayID, chanID),
							Reason:  fmt.Sprintf("relayed on link %s channel %d: %s", session.relayID, chanID, reason),
						})
						log.Printf("[server] relayed agent on link %s channel %d REFUSED: %s (%s)",
							session.relayID, chanID, RefusalAgentNameShape, reason)
						continue
					}
					// P31-76 — THE REGISTRATION MUST DECLARE THE NAME THE EXCHANGE
					// PROVED (P31-75's key/identity split).
					//
					// A sealed exchange binds exactly one name: sec_hello.agent_id.
					// That value built the transcript T, the peer's K2 signature
					// was verified over it, the pin was looked up under it, and the
					// L3 record was filed under relay/<link>/<that name>. The
					// registration frame is sealed under THOSE keys and arrives
					// carrying its own name, and nothing used to compare them: a
					// peer offered as X, registered declaring Y, was admitted as
					// relay/<link>/Y with no refusal anywhere, while the payload
					// keys stayed filed under X. Every operator decision keyed by
					// name — the carry row, the deny question, the floor — was then
					// asked about an id whose keys belonged to a different name.
					//
					// THE COMPARISON IS HERE AND NOT IN THE EXCHANGE because the
					// second name does not exist until this frame: negotiateSealedHandshakeOver
					// runs when the OFFER is consumed, and a relayed offer is the
					// only source of a name at that moment. Asserting the binding
					// there would compare a value with itself. (The direct path
					// makes the same comparison at server_ws.go:370, for the same
					// reason — registration is where the two names meet.)
					//
					// A RECORD WAS INSTALLED BY THE EXCHANGE, so the refusal DROPS
					// it before answering: recordRelayedL3Session refuses a
					// collision for the life of the process, so a record left
					// behind here would lock the proven name out of this link
					// permanently. "Refused" must mean no keys, not orphaned keys.
					if proven := vc.boundName(); proven != "" && proven != info.Name {
						// P31-78 (fix 4) — ONE DERIVATION. This used to compose
						// relayedL3ID(session.relayID, proven) a THIRD time, a
						// second spelling of the key the exchange already
						// installed. vc.composedID() IS that key: relay_sec.go
						// runRelayedHandshake writes secComposed and secBound in
						// one critical section, so a non-empty proven name
						// implies a non-empty composed id. Composing it again
						// here was the duplicate-question class this unit exists
						// to end, reintroduced in miniature.
						// P31-128 §3 (U2): the record is dropped inside
						// refuseRelayChannel, after the refusal is authored.
						filed := vc.composedID()
						s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
							Code:    RefusalAgentSecPinMismatch,
							AgentID: filed,
							Reason: fmt.Sprintf("relay %s channel %d: the sealed exchange proved %q (sec_hello.agent_id, signed) but this registration declares %q — "+
								"a session's keys are bound to the name that negotiated them, and the record it installed has been dropped",
								session.relayID, chanID, proven, info.Name),
						})
						log.Printf("[server] relay %s channel %d REFUSED: %s (registration declares %q, the exchange proved %q — no record kept)",
							session.relayID, chanID, RefusalAgentSecPinMismatch, info.Name, proven)
						continue
					}
					// Apply relay prefix: relay/{relay_id}/{agent_name}
					// bare is the server's record of the name this channel was
					// admitted under; agentID is the id the topology shows.
					//
					// P31-76: `bare` is now the PROVEN name whenever an exchange
					// completed — the comparison above makes info.Name equal to it
					// — so this line composes the same id the record was filed
					// under (vc.composedID) rather than a second derivation that
					// merely happens to agree.
					bare := info.Name
					agentID := bare
					if agentID == "" {
						agentID = fmt.Sprintf("relay-%s-ch%d", session.relayID, chanID)
						bare = agentID
					}
					// Prefix with relay path for topology visibility
					agentID = fmt.Sprintf("relay/%s/%s", session.relayID, agentID)
					// P31-76 — THE NAMES ARE ONE, ASSERTED RATHER THAN ASSUMED.
					// The registry id, the record key and the name teardown drops
					// must be a single string on a negotiated channel. If a future
					// edit reintroduces a second derivation, this line is where it
					// becomes visible instead of becoming a split key.
					if filed := vc.composedID(); filed != "" && filed != agentID {
						log.Printf("[server] relay %s channel %d: BINDING INVARIANT BROKEN — record filed under %q but this admission composes %q",
							session.relayID, chanID, filed, agentID)
						// P31-78 (fix 1) — DROP BEFORE REFUSING, exactly as the
						// binding arm does 35 lines above. This arm is the
						// BACKSTOP: it only fires when the front comparison was
						// disarmed or a future edit reintroduced a second
						// derivation, and its own failure mode used to be the
						// defect it backstops — a refusal that left the record
						// installed, so the proven name was locked out of this
						// link with RELAY_CHANNEL_ALREADY_SEALED for the life of
						// the process. Measured: P31-77's mutant M3 (front arm
						// off, assertion retained) left record(X)=true and the
						// lockout. A safety net whose failure mode is the hole it
						// covers is not a net; "refused" must mean no keys.
						// P31-128 §3 (U2): the record is dropped inside
						// refuseRelayChannel, after the refusal is authored.
						s.refuseRelayChannel(session, chanID, &ForwardRefusalError{
							Code:    RefusalAgentSecPinMismatch,
							AgentID: filed,
							Reason: fmt.Sprintf("relay %s channel %d: sealed session filed under %q but registration composes %q — refusing rather than admitting an id whose keys belong to another name",
								session.relayID, chanID, filed, agentID),
						})
						continue
					}
					// P31-23: the claim P31-22 recorded is COMPARED here against
					// the id this server just built, under the operator's
					// posture (route_verify.go). Placed after the deny question
					// — a revoked client is still refused by its own name under
					// every posture — and BEFORE admitInbound, so a refused
					// channel costs no admission slot, mints no identity, writes
					// no route and installs no conn: it is answered by name and
					// never becomes live. Under the shipped default (off) this
					// returns without reading the claim at all.
					if ferr := s.applyRouteVerify(session, chanID, vc, agentID); ferr != nil {
						// P31-82 — DOOR 4: THE ROUTE-VERIFY REFUSAL DROPPED
						// NOTHING, UNDER EVERY `enforce` POSTURE.
						//
						// The claim is written by the RELAY on channel_open, before
						// any exchange, so a mismatching claim needs no cooperation
						// from the agent: negotiate, register, and this arm refuses
						// a channel that is holding the record the exchange
						// installed. The refusal below released the channel and left
						// the record — RELAY_CHANNEL_ALREADY_SEALED for every later
						// handshake for that name on this link, for the life of the
						// process. Measured at f1391d4 by
						// TestP3182_RouteVerifyDropsRecord.
						//
						// THE DROP IS NOT INSIDE applyRouteVerify and must not move
						// there: that function is bookkeeping plus a verdict, and
						// under `warn` it returns nil after recording a mismatch — a
						// drop there would tear down a channel the posture says to
						// ADMIT. The drop belongs to the branch that acts on the
						// verdict, so it holds under `enforce` set by any route: the
						// CLI flag, the API, or a test.
						//
						// vc.agentID is still "" here (it is written after
						// admitInbound), so the composed id is the channel's only
						// name and the ownership token is what keeps a replacement's
						// record out of this channel's teardown.
						// P31-128 §3 (U2): the record is dropped inside
						// refuseRelayChannel, after the refusal is authored.
						s.refuseRelayChannel(session, chanID, ferr)
						log.Printf("[server] relayed agent %s REFUSED: %s (route verify=%s, link %s channel %d)",
							agentID, RefusalAgentRouteIDMismatch, s.RouteVerifyPosture(), session.relayID, chanID)
						continue
					}
					// P31-F3 + P31-32: the deny list is an identity check and
					// identity does not depend on the transport. It holds BARE
					// names while this id is `relay/<link>/<name>`, so the
					// question is asked with the BARE name recorded above —
					// never with a name parsed back out of the advertised
					// string. Checked BEFORE admission: the channel is answered
					// with a named refusal and never becomes live, so a revoked
					// agent cannot hold a session for even one frame.
					if bare, revoked := s.agentDenyForChannel(agentID, bare, session.relayID); revoked {
						s.refuseRelayChannel(session, chanID, revokeRefusal(agentID, bare))
						log.Printf("[server] relayed agent %s REFUSED: revoked (link %s channel %d, matched bare name %q)",
							agentID, session.relayID, chanID, bare)
						continue
					}
					// P31-70 (P31-68 B2) — the payload-seal FLOOR on the RELAYED
					// path. This is the SECOND caller of the one predicate the
					// direct arrival path calls at server_ws.go:457; no second
					// predicate exists, because "one predicate with one caller" is
					// the defect this unit closes.
					//
					// Same place, same semantics as the direct call site: after the
					// deny question (a revoked peer is refused by its own name under
					// every posture) and BEFORE admitInbound and registration, so a
					// refused channel costs no admission slot, mints no identity,
					// writes no route and creates NO registry row. "Refused" and
					// "admitted at v0" therefore cannot look the same.
					//
					// THE ID IS THE COMPOSED ONE, agentID = relay/<link>/<name>.
					// That is the key recordRelayedL3Session installs (relay_sec.go,
					// relayedL3ID — the same composition this line just performed)
					// and the id the registration is written under, so the question
					// asked here is exactly the direct path's — "does this peer hold
					// a LIVE v1 payload session" — against the record this channel's
					// handshake actually installed. The bare name is not a key on
					// this transport (p3162's cell asserts l3Session(bare) is nil),
					// so asking with it would refuse every relayed peer; the channel
					// principal relay/<link>/ch<n> is a key no handshake ever writes,
					// so asking with it would bind nothing.
					// P31-71: the transport asking is the CHANNEL (vc), the same
					// handle the handshake recorded on the record — so the floor
					// asks presence AND liveness with the one predicate both
					// admission paths read. Passing anything else here (the
					// composed id, the bare name, the session) would answer a
					// different question and refuse the peer that just negotiated.
					if ferr := s.payloadSealFloorRefusal(agentID, vc); ferr != nil {
						log.Printf("[agent-sec] payload seal REFUSED: relayed agent %s under posture %s (link %s channel %d) — %v",
							agentID, s.PayloadSealPosture(), session.relayID, chanID, ferr)
						s.refuseRelayChannel(session, chanID, ferr)
						continue
					}
					// P21-04: a relayed client is subject to the same
					// admission as a direct one. Asserted here, at the point
					// the client would become live, not assumed from the
					// transport.
					if !s.admitInbound(agentID, true) {
						log.Printf("[server] relayed agent %s: rate/concurrency limit refused (link %s)", agentID, session.relayID)
						continue
					}
					// P15-12: the pending-channel → registered-channel
					// identity flip is written under the session's
					// channelsMu. Readers (relayChannelOwner, liveRelays,
					// topology, the live peer row) walk the same channel
					// objects under channelsMu.RLock; the unlocked write
					// here is the vc.agentID data race the -race run on
					// the P15-12 concurrency test caught.
					//
					// P31-32: bareName is recorded in the same critical
					// section as agentID — one admission decision, one
					// write. A later deny or revoke question reads it back
					// instead of re-parsing the composed id, so the two
					// fields can never disagree about what was admitted.
					session.channelsMu.Lock()
					vc.agentID = agentID
					vc.bareName = bare
					session.channelsMu.Unlock()
					// P31-64: the exchange is over the moment the channel is
					// addressable. A phase that outlived its admission would make
					// the next frame look like a handshake frame.
					vc.clearPhase()

					// P31-09: the registry now holds the id this server just
					// built for this agent, so a revocation written against the
					// BARE name can find this composed spelling and a revocation
					// written against the composed id can deny the agent when it
					// returns bare. Recorded AFTER the deny check (a refused
					// arrival is not an identity this server minted) and before
					// registration, so the identity exists the moment the
					// channel becomes addressable. A persist failure is logged
					// and keeps the in-memory record: bookkeeping never refuses
					// an admission this unit is not allowed to change.
					if err := s.identities.Record(bare, agentID); err != nil {
						log.Printf("[server] relayed agent %s: mint registry record failed: %v", agentID, err)
					}
					// P21-04: policy decides whether this relayed client is
					// served here or carried further up OUR uplink. relay_all
					// recurses; relay and local stop at this server — that is
					// the whole difference between the two policies.
					//
					// P31-74: the question is NOT asked again here. It was
					// asked once, at the guard, under this same name — and
					// asking it a second time with the composed id is exactly
					// how a per-agent relay_all row produced two answers for
					// one channel (the guard read `local`, this line read
					// `relay_all`, and the hop carried a channel whose payload
					// keys it had just negotiated). This site reads the
					// channel's recorded disposition; a channel that somehow
					// reaches here undecided is asked with the name it was
					// admitted under, which composes the same id the old line
					// resolved.
					if s.relayedChannelCarries(session, vc, chanID, bare) {
						link, ferr := s.forwardArrival(agentID, session.chain, func(p []byte) {
							_ = vc.WriteMessage(websocket.TextMessage, p)
						}, payloadRaw)
						if ferr != nil {
							s.refuseRelayChannel(session, chanID, ferr)
							log.Printf("[server] relayed agent %s refused: %v", agentID, ferr)
							continue
						}
						if link != nil {
							vc.sink = func(p []byte) { _ = link.Send(p) }
							vc.onClose = link.Close
							log.Printf("[server] relayed agent %s re-forwarded upstream via %s", agentID, link.Via)
							continue
						}
					}
					// P31-168: THE CONN IS INSTALLED BEFORE THE ID IS PUBLISHED.
					// Registry presence is what every waiter in this package reads as
					// "this agent is addressable", and the first thing it does with that
					// is resolve s.conns[agentID]. The install used to come after
					// Register, so a waiter woken by the registry could resolve a nil
					// conn (measured at 57486a3 under -race -count=5:
					// p2313_onehop_alive_test.go:122 "conn is not a virtualConn (<nil>)").
					// The displacement rules below are unchanged.
					// Register the virtual connection in the server's conn map.
					// P28-14: the relay lane takes the conns entry (the newer
					// admission wins, matching the duplicate-relay_id
					// displacement declared at registration), but it never
					// replaces a write mutex it does not own. If the entry
					// belongs to a live DIRECT socket, replacing it hands that
					// socket's pong path (writeAgentFrameLocked) and
					// writeToAgentLocked a foreign mutex.
					//
					// P28-16: ownership is a fact about the mutex entry, not
					// about the conns map. `prev == nil` does NOT mean this lane
					// owns the entry: a direct arrival arms its mutex before
					// forwardArrival (server_ws.go:321) and only registers after
					// it returns (:366, :389), so while that arrival is parked
					// the conns entry is nil and the mutex entry is populated and
					// owned by that arrival's deliver closure. Installing here
					// would leave the arrival's own registration publishing a
					// foreign mutex over a live socket. Install only when the
					// entry is empty (nothing to displace) or the conns entry
					// being displaced is another virtualConn from this lane.
					s.mu.Lock()
					prev := s.conns[agentID]
					s.conns[agentID] = vc
					_, displacedVirtual := prev.(*virtualConn)
					if s.connWriteMu[agentID] == nil || displacedVirtual {
						s.connWriteMu[agentID] = &session.writeMu
					}
					s.mu.Unlock()
					s.registry.Register(agentID, info.Name, info.Version, info.OS, info.Arch, info.Mode, info.Capabilities, info.ServerRole)
					s.sessions.CreateSession(agentID)
					// P21-08: per-link counters, hooked where the agent is
					// admitted on this link.
					s.noteRelayedAgent(session, agentID)


					// P21-05: the routing truth for a relayed agent, keyed by
					// the registry id AND the agent's published name (the id an
					// operator can actually address). Written here, at
					// registration, and dropped with the channel.
					s.setRelayRoute(agentID, info.Name, session.relayID, chanID, vc)

					if s.tokenTTL > 0 {
						s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
					}

					log.Printf("[server] relayed agent registered: %s (relay=%s, channel=%d)", agentID, session.relayID, chanID)
					// P31-22: the claim is read here and logged beside the
					// id the server itself built. logRouteClaim returns
					// nothing and no caller branches on it — the claim cannot
					// change this admission because there is no expression
					// here that could consume it.
					s.logRouteClaim(session, chanID, vc, agentID)
					continue
				}
			// Not an agent info message — skip
			log.Printf("[server] relay %s channel %d: expected agent info, got type=%s", reg.RelayID, chanID, env.Type)
			continue
		}

		s.processAgentMessage(session, chanID, vc.agentID, env)
	}
}

// handleRelayControl processes control messages (channel_open, channel_close).
func (s *Server) handleRelayControl(session *relaySession, payload []byte) {
	var ctrl struct {
		Type      string          `json:"type"`
		ChannelID uint32          `json:"channel_id"`
		RelayID   string          `json:"relay_id"`
		AgentInfo json.RawMessage `json:"agent_info"`
		// P31-22: the route header, decoded from the same channel_open frame
		// the peer already sends. Decoded here and ONLY recorded — it is not
		// consulted by the max_agents guard above it, by the refusal paths
		// below it, or by anything on the admission path (relay_ws.go:520-700).
		Route *RouteClaim `json:"route,omitempty"`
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
		// P31-25B floor 4: a superseded session may not mint another channel into
		// the namespace its relay id now names. Two live sockets on one link used
		// to compose the SAME `relay/<link>/<name>` id for two different agents —
		// the namespace was minted twice and the concurrency limit on one link
		// counted only one of them. The named close (p3125b_principal.go) takes the
		// old socket down, but teardown runs on its own goroutine and a frame can
		// already be in flight; this is the structural half, checked at the moment
		// a channel would become live. It reads the same map the registration path
		// writes under one relayMu hold, so no arrival can slip between.
		if !s.relaySessionHoldsLink(session) {
			s.refuseRelayChannel(session, ctrl.ChannelID, &ForwardRefusalError{
				Code:    RefusalRelaySuperseded,
				AgentID: fmt.Sprintf("relay/%s/ch%d", session.relayID, ctrl.ChannelID),
				Reason: fmt.Sprintf("link %s is held by a newer registration; this superseded session may not open channel %d",
					session.relayID, ctrl.ChannelID),
			})
			log.Printf("[server] relay %s channel %d REFUSED: %s (superseded session)", session.relayID, ctrl.ChannelID, RefusalRelaySuperseded)
			return
		}
		// A new agent connected behind the relay.
		// The agent's first message (AgentInfo) will come as the first
		// data frame on this channel. For now, create a placeholder
		// and wait for the agent's registration message.
		// Actually — the relay sends channel_open BEFORE the agent sends
		// its AgentInfo. The agent's first message will arrive as a
		// framed payload on this channel. We need to intercept it to
		// get the agent ID.
		// For now, create a pending virtual conn and handle the first
		// message specially in the main loop.
		vc := &virtualConn{
			channelID: ctrl.ChannelID,
			session:   session,
			agentID:   "", // will be set when we get the agent's first message
		}
		// P31-22: record the peer's route claim beside the channel. This is
		// the whole of the header's effect at the receiver: a stored value
		// and (below, at admission) one log line. The max_agents guard above
		// ran before this line; nothing below reads it.
		//
		// Ordering: this frame is read on the session's read loop, which
		// handleRelayConnection only reaches after bindRelayIdentity
		// (relay_ws.go:347) admitted the credential. So the claim is
		// received AFTER the bind — never before it, and no check was moved
		// to make it readable sooner (P31-04 B4 stays unapplied).
		recordRouteClaim(session, vc, ctrl.Route)
		if ctrl.Route != nil && (ctrl.Route.AgentID != "" || ctrl.Route.MinterID != "") {
			log.Printf("[server] relay %s: channel %d opened with route claim agent_id=%q minter_id=%q v=%d (recorded, not consulted)",
				session.relayID, ctrl.ChannelID, ctrl.Route.AgentID, ctrl.Route.MinterID, ctrl.Route.V)
		}
		session.channelsMu.Lock()
		session.channels[ctrl.ChannelID] = vc
		session.channelsMu.Unlock()
		log.Printf("[server] relay %s: channel %d opened", session.relayID, ctrl.ChannelID)

	case "advertised_children":
		// P30-01 B: the peer reports the agents directly connected to
		// ITSELF. This is the only way a client the peer keeps local
		// (policy `local`) becomes visible upstream at all — such a client
		// never opens a channel here, so without this frame the operator
		// sees a server with no clients and concludes it advertises
		// nothing.
		//
		// Tolerated absence is the point of the empty case, not an error: a
		// peer that advertises zero children is a valid claim and must
		// render as children: [] rather than fail the endpoint (acceptance
		// C). A peer too old to send this frame never reaches here at all,
		// and topology reports `advertises` absent for it.
		var adv struct {
			Type     string            `json:"type"`
			ServerID string            `json:"server_id"`
			HostID   string            `json:"host_id"`
			Children []AdvertisedChild `json:"children"`
		}
		if err := json.Unmarshal(payload, &adv); err != nil {
			log.Printf("[server] relay %s: advertised_children parse error: %v", session.relayID, err)
			return
		}
		if len(adv.Children) > maxAdvertisedChildren {
			log.Printf("[server] relay %s: advertised_children refused: %d entries exceeds limit %d",
				session.relayID, len(adv.Children), maxAdvertisedChildren)
			return
		}
		session.setAdvertisement(adv.Children, adv.HostID)
		log.Printf("[server] relay %s: advertised %d directly connected agents",
			session.relayID, len(adv.Children))

	case "channel_close":
		session.channelsMu.Lock()
		vc, ok := session.channels[ctrl.ChannelID]
		if ok {
			delete(session.channels, ctrl.ChannelID)
		}
		session.channelsMu.Unlock()
		// P31-64: a channel that dies mid-exchange takes its handshake with it.
		// The exchange's reader must be released from EVERY teardown site, or the
		// goroutine outlives the channel holding the keys it derived.
		if vc != nil {
			vc.abort()
		}
		// P31-78 (fix 2, P31-77's Q2) — A CHANNEL THAT NEGOTIATED AND NEVER
		// REGISTERED STILL OWNS KEYS.
		//
		// The L3 drop used to live inside `vc.agentID != ""` below, and this is the
		// one teardown case that gate does not cover: a channel that completed the
		// sealed exchange has a composed id (`relay/<link>/<name>`, the record key)
		// but no agentID, because agentID is written by REGISTRATION. So the close
		// deleted the channel map entry, aborted the exchange, and left the record
		// installed — and recordRelayedL3Session refuses a collision for the life of
		// the process, so the proven name was then answered
		// RELAY_CHANNEL_ALREADY_SEALED on every reconnect to this link, forever.
		// Measured at d903ab8 (and identically at 47689cc): recordGone=false,
		// reconnect refused. A peer locks a name out of a link by simply closing its
		// channel after the exchange.
		//
		// P28-14 DISCIPLINE IS KEPT, WITH THE RECORD'S OWN TOKEN. There is no conns
		// entry to be "owned" here — nothing registered — so the ownership question
		// is asked of the record itself: dropL3SessionOwnedBy compares the record's
		// negotiating transport (P31-71's field) against THIS virtualConn, under the
		// ledger's mutex, in one critical section. A live replacement's record is
		// left alone. The sealed label is dropped only when the L3 drop proved the
		// record was ours, because the two are installed by the same handshake and
		// an unowned drop here would strip a live channel's label.
		if vc != nil && vc.agentID == "" {
			if filed := vc.composedID(); filed != "" {
				if s.dropL3SessionOwnedBy(filed, vc) {
					s.dropSealedSession(filed)
					log.Printf("[server] relay %s: channel %d closed before registration — dropped its composed record %q", session.relayID, ctrl.ChannelID, filed)
				}
			}
		}
		if vc != nil && vc.agentID != "" {
			// P28-14: drop only the entries this virtual connection owns. A
			// live direct socket — or a newer relay session displaced into the
			// same namespaced id — may answer to it, and its mutex is the only
			// serialisation its writers have. Identity is read under s.mu, the
			// same lock the admission writes under, so the test is atomic with
			// respect to registration.
			//
			// P31-72 (P31-68 B4a): `owned` is captured rather than tested
			// inline, because the L3 drop below needs the SAME verdict. The
			// record is keyed by this same composed id, so a channel that no
			// longer owns the conns entry does not own the payload keys
			// either — a displacing session's record is its own, and its
			// ledger is the only defence its next frame has.
			s.mu.Lock()
			owned := s.conns[vc.agentID] == Conn(vc)
			if owned {
				delete(s.conns, vc.agentID)
				if s.connWriteMu[vc.agentID] == &vc.session.writeMu {
					delete(s.connWriteMu, vc.agentID)
				}
			}
			s.mu.Unlock()
			// P21-05: the socket is gone, so the route must be too. A stale
			// route may never answer for a closed channel.
			s.dropRelayRoute(vc.agentID)
			session.link.agentGone(vc.agentID)
			s.registry.Unregister(vc.agentID)
			s.sessions.RemoveSession(vc.agentID)
			s.ClearTokenExpiry(vc.agentID)
			// P31-72 (P31-68 B4a): the payload keys and their seq ledger die
			// with the channel, exactly as they do with a direct socket at
			// server_ws.go:661 and for the same reason: a record that outlived
			// its socket would keep a plaintext row labelled v1 and, worse,
			// would let a later reconnecting channel inherit a counter it
			// never earned. Placed where the direct path places it — after
			// unregister / session removal / token expiry — and gated on the
			// ownership verdict above, so the keys of a live replacement are
			// not deleted by its predecessor's teardown.
			//
			// P31-76 — DROP THE NAME THE RECORD WAS FILED UNDER, not the name
			// this channel happens to be admitted as. The record is filed from
			// sec_hello.agent_id (relay_sec.go, recordRelayedL3Session) and this
			// site used to drop vc.agentID, which is the REGISTRATION's name: on
			// the split those were two different strings, so the record survived
			// channel close (P31-75 R2d) and the proof name was then refused
			// RELAY_CHANNEL_ALREADY_SEALED on every reconnect for the life of
			// the process.
			//
			// P31-78 — SCOPED, because the previous sentence ("a channel that
			// completed an exchange therefore drops its composed key") was FALSE
			// as written at d903ab8 and cost two prior reads their PASS: this
			// block is inside the agentID gate (a REGISTERED channel, i.e. one
			// that ADMITTED), and a channel that negotiated without registering
			// skipped it entirely.
			//
			// P31-80 — WHICH DOORS ARE ACTUALLY CLOSED, as measured at this head.
			// The P31-78 wording named "the two sites above (channel_close, and
			// the unopenable-registration drop)" and that list was INCOMPLETE: it
			// did not cover a registration that OPENS CLEANLY and is refused for
			// NAME SHAPE, which P31-79 §E found measured (Q12/Q13: recordGone=
			// false, and an honest fresh-socket peer answered
			// RELAY_CHANNEL_ALREADY_SEALED). The full set, each gated on the
			// RECORD's own ownership token (dropL3SessionOwnedBy), is:
			//
			//	1. channel_close on an UNREGISTERED negotiated channel (P31-78)
			//	2. the unopenable pre-registration frame (P31-78)
			//	3. link loss before registration — cleanupRelaySession (P31-78)
			//	4. the SEALED nameless registration while a deny list is in
			//	   force (P31-80). P31-79 §E named relay_ws.go:988 for this; the
			//	   measurement puts the live site at ADMISSION POINT 1 instead
			//	   (a hop with no key for the channel cannot open the frame to
			//	   discover it names nothing). BOTH carry the drop: :988 as the
			//	   band for a readable frame, admission point 1 as the live arm.
			//	5. the NAME-SHAPE refusal, relayShapeRefusal (P31-80, P31-79 §E)
			//	6. the binding comparison below (P31-76/P31-78)
			//
			// So the sentence is true by construction, and now scoped to what
			// this block actually covers:
			// A CHANNEL THAT ADMITTED DROPS ITS COMPOSED KEY HERE.
			//
			// THE INVARIANT IS ASSERTED, NOT ASSUMED: on a negotiated channel
			// the filed key and the admitted id are one string (the registration
			// arm refuses a mismatch before admission, so nothing else can be
			// live here). If a future edit reintroduces a second derivation the
			// log says so and BOTH spellings are dropped — a teardown that
			// leaves keys behind is the permanent lockout.
			if owned {
				filed := vc.composedID()
				if filed != "" && filed != vc.agentID {
					log.Printf("[server] relay %s: channel %d CLOSING WITH A SPLIT NAME — record %q, admitted id %q; dropping both",
						session.relayID, ctrl.ChannelID, filed, vc.agentID)
					s.dropL3Session(filed)
					s.dropSealedSession(filed)
				}
				s.dropL3Session(vc.agentID)
				if filed != "" && filed == vc.agentID {
					s.dropSealedSession(filed)
				}
			}
			if vc.onClose != nil {
				vc.onClose()
			}
			log.Printf("[server] relay %s: channel %d closed (agent %s)", session.relayID, ctrl.ChannelID, vc.agentID)
		} else {
			log.Printf("[server] relay %s: channel %d closed (no agent registered)", session.relayID, ctrl.ChannelID)
		}

	case "heartbeat":
		// Relay keepalive — nothing to do

	// P31-11: a peer pushed a revocation down this link. Both frames land in
	// the same apply function, so there is exactly one entry point a
	// peer-supplied id can take into the deny set. The application goes
	// through s.revokedAgents — the set denyDecision consults — and through
	// s.closeSessionsFor, the same two calls handleV1RevokeAgent makes for a
	// local revocation.
	//
	// P31-44: the arrival session is named here, where it is in hand, because
	// the apply now re-originates the frame and must exclude this very link.
	// It is passed by identity — the session object, not its relay id string.
	case frameRevocation, frameRevocationSync:
		s.handleRevocationFrame(payload, revokeArrival{session: session})
	}
}

// releaseRefusedRelayChannel deletes a refused channel from every map and
// counter that admission put it in, so a refusal costs the link nothing.
//
// P31-33 (F1): channel_open counts len(session.channels) against the link's
// declared max_agents, and a refusal used to leave its pending virtualConn in
// that map forever. This is the release half of a refusal and it mirrors
// channel_close exactly, for the same reason channel_close is written that way:
//
//   - session.channels is keyed by the channel id the RELAY chose, and the
//     entry is deleted only when it is still THIS virtualConn. A newer session
//     (or a re-used id after a reconnect) may already own that key; deleting by
//     key alone would drop somebody else's live channel.
//   - s.conns / s.connWriteMu are keyed by the COMPOSED agent id, which two
//     lanes can share (a direct socket, or a displaced relay session). The
//     delete is licensed only while this virtualConn is the value the map holds
//     — the P28-14 rule — because the mutex entry is the only serialisation a
//     live socket's writers have.
//   - the route, the link's live set, the registry row, the session context and
//     the token expiry are cleared ONLY when this channel owned the conns entry.
//     P30-15 (B3) is the precedent: those four calls sat outside the identity
//     guard once and tore down a live replacement's state.
//   - vc.onClose releases whatever the channel owns upstream (a forwarded link).
//
// A channel refused BEFORE it was admitted (every deny/shape refusal) has an
// empty agentID: only the map entry and onClose apply, and the guarded block is
// skipped, because nobody registered under an id that was never assigned.
func (s *Server) releaseRefusedRelayChannel(session *relaySession, channelID uint32) {
	if session == nil {
		return
	}
	session.channelsMu.Lock()
	vc, ok := session.channels[channelID]
	if ok && vc != nil {
		delete(session.channels, channelID)
	}
	// P31-84 (F1) / P31-87 — THE ENTRY AND THE EXCHANGE LEAVE IN ONE CRITICAL
	// SECTION. THE ABORT IS THE MECHANISM; THIS FUNCTION DROPS NOTHING.
	//
	// Everything below used to be three steps with the map delete first and the
	// record question asked by EACH CALLER, a few lines earlier, on a value the
	// handshake goroutine writes. Nothing ordered the two: a door that read
	// vc.composedID() == "" dropped nothing, and the exchange then wrote its key
	// into a channel that was already released — or worse, the abort landed
	// after the exchange sampled `h.pending()`, so the record was installed with
	// no key and no teardown left to find it. That is the permanent lockout
	// (P31-83 §2 Part 3, measured at 7fad2d9).
	//
	// The ordering primitive is channelsMu, and what it buys is that `vc.abort()`
	// runs while the channel is un-live — so an in-flight exchange cannot install
	// after this section. It does NOT buy a second drop: the exchange goroutine
	// owns that, and it reaches its own un-gated, token-guarded drop because
	// abort() closes the handshake's done channel and `aborted` samples true
	// (relay_sec.go, the comment above `aborted := !h.pending()`).
	//
	// P31-87 DELETED THE DROP THAT USED TO BE HERE, and the reason is measured
	// rather than stylistic. It captured vc.secComposed under this lock and
	// dropped that key. But secComposed is written only when `!aborted`
	// (relay_sec.go, the `else { vc.secPhase = "" }` arm), and this section has
	// already aborted — so on the racy
	// order it exists for, the capture reads "" and the drop never fires. M-B
	// (drop disabled) left 37 of 37 cells GREEN at 0031a1f, and no arrangement of
	// the surviving code can make the capture non-empty on a channel whose
	// exchange is still running. Keeping a belt that cannot lie across the
	// brace, and calling it one, is the defect this chain keeps finding; it is a
	// no-failure-mode branch, so it is gone.
	var abortedOK bool
	if ok && vc != nil {
		vc.abort()
		abortedOK = true
	}
	session.channelsMu.Unlock()
	if !abortedOK {
		// The channel never opened (a refusal for an id the relay opened
		// twice, or one already closed). Nothing was allocated.
		return
	}

	owned := false
	if vc.agentID != "" {
		s.mu.Lock()
		owned = s.conns[vc.agentID] == Conn(vc)
		if owned {
			delete(s.conns, vc.agentID)
			if s.connWriteMu[vc.agentID] == &vc.session.writeMu {
				delete(s.connWriteMu, vc.agentID)
			}
		}
		s.mu.Unlock()
	}
	if owned {
		s.dropRelayRoute(vc.agentID)
		session.link.agentGone(vc.agentID)
		s.registry.Unregister(vc.agentID)
		s.sessions.RemoveSession(vc.agentID)
		s.ClearTokenExpiry(vc.agentID)
	}
	if vc.onClose != nil {
		vc.onClose()
	}
	log.Printf("[server] relay %s: refused channel %d released (agent %q)", session.relayID, channelID, vc.agentID)
}

// cleanupRelaySession removes all agents from a disconnected relay.
//
// P15-12: relay-first order — snapshot the channels under channelsMu, release
// the session lock, then take relayMu. The pre-fix shape held channelsMu
// (deferred Unlock) across both relayMu acquisitions below, closing the ABBA
// cycle against relayChannelOwner and parking 251 health readers for 145
// minutes. The snapshot is taken once; the sweep works on the copy.
func (s *Server) cleanupRelaySession(session *relaySession) {
	// P31-168G: this link stops being a LIVE uplink before anything can read it
	// as one. The mark is set here, ahead of the down record below, because the
	// record is what an observer waits for: once it says down, every other
	// answer about this session has to agree. See uplinkCollisionFor.
	session.markDown()
	// P22-02: the record is written BEFORE the session leaves the map. The
	// session is deleted here; the peer is not — a killed relay flips to
	// state=down with its last_seen intact instead of vanishing (§6.3).
	session.channelsMu.Lock()
	sweep := make([]*virtualConn, 0, len(session.channels))
	for chanID, vc := range session.channels {
		// P31-64: the third teardown site. A channel that is still handshaking
		// has no agentID, so it never reaches `sweep` — but its goroutine and the
		// keys it holds must still die with the link. abort() is idempotent and
		// takes only the channel's own lock.
		//
		// P31-78 (fix 2's twin): `sweep` is the agentID-gated list, and a channel
		// that completed an exchange and never registered is not in it. Its
		// composed record would outlive the link exactly as it outlived a
		// channel_close before this unit — and the relay id is client-supplied,
		// so the same link can come back and be refused its own name by a record
		// nothing serves. The record is dropped here, under the record's own
		// ownership token, because no conns entry exists to license it.
		if vc != nil {
			vc.abort()
			if vc.agentID == "" {
				if filed := vc.composedID(); filed != "" && s.dropL3SessionOwnedBy(filed, vc) {
					s.dropSealedSession(filed)
					log.Printf("[server] relay %s: link lost with channel %d unregistered — dropped its composed record %q", session.relayID, chanID, filed)
				}
			}
		}
		if vc.agentID != "" {
			sweep = append(sweep, vc)
		}
		delete(session.channels, chanID)
	}
	session.channelsMu.Unlock()
	swept := len(session.channels)

	for _, vc := range sweep {
		// P28-14: identical rule to the channel-close path above, and
		// P30-15 (B3): the WHOLE teardown is gated on it, not just the two map
		// deletes. A relay that reconnects under the same client-supplied
		// relay_id displaces the old session; before this gate the sweep
		// dropped the replacement's route (resolveAgentTransport then answered
		// ROUTE_GONE for a channel that is live), marked its agent inactive,
		// removed its session and cleared its token expiry — every one of them
		// for a channel the sweep does not own. The map deletes were already
		// guarded; the four calls beside them were not, which is the same
		// mistake in the same function.
		s.mu.Lock()
		owned := s.conns[vc.agentID] == Conn(vc)
		if owned {
			delete(s.conns, vc.agentID)
			if s.connWriteMu[vc.agentID] == &vc.session.writeMu {
				delete(s.connWriteMu, vc.agentID)
			}
		}
		s.mu.Unlock()
		if !owned {
			// A newer session runs the same namespaced id now. Its route, row
			// and token are its own; this sweep may only let go of its own
			// entries, which the guarded branch above already did (nothing).
			log.Printf("[server] relay %s: swept channel %d (agent %s) is owned by a newer session — route and row untouched",
				session.relayID, vc.channelID, vc.agentID)
			continue
		}
		// P21-05: a link that dies takes every route it carried with it.
		// The map is swept here, before the sockets' owners can be asked.
		s.dropRelayRoute(vc.agentID)
		session.link.agentGone(vc.agentID)
		s.registry.Unregister(vc.agentID)
		s.sessions.RemoveSession(vc.agentID)
		s.ClearTokenExpiry(vc.agentID)
	}

	// P30-13: the delete RE-VALIDATES ownership. It used to fire on the first
	// check, taken before peerLost (store I/O) ran, so a session that
	// registered under the same relay_id inside that window was deleted by its
	// predecessor's teardown: the upstream logged the link up and then held no
	// session for it. Any fast redial can hit that window, and the declaration
	// this unit makes durable travels on exactly that registration.
	//
	// P22-02 ordering is preserved: the record is written BEFORE the session
	// leaves the map, so a killed relay reads as down rather than vanishing.
	s.relayMu.Lock()
	current := s.relays[session.relayID] == session
	s.relayMu.Unlock()
	if current {
		s.peerLost(session, session.reasonForDown())
		s.relayMu.Lock()
		if s.relays[session.relayID] == session { // re-check: a newer session may have arrived
			delete(s.relays, session.relayID)
		}
		s.relayMu.Unlock()
	} else {
		// A newer socket took this id; its record is the truth now.
		//
		// P31-08 (F6 clause 3): "a newer socket took this LINK" is only the same
		// peer when the identities match. With the record keyed on the admitted
		// id, a link taken over by a DIFFERENT peer would otherwise leave this
		// session's record saying "up" forever with no socket behind it — the
		// one regression the re-key can introduce, and this is the line that
		// closes it. peerLost is still the only writer of a down transition; it
		// writes here because its ownership test is now identity-scoped.
		s.relayMu.RLock()
		cur := s.relays[session.relayID]
		s.relayMu.RUnlock()
		if cur == nil || peerIdentityOf(cur) != peerIdentityOf(session) {
			s.peerLost(session, session.reasonForDown())
		}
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
//
// P31-23A — THE SECOND ADMISSION SITE, re-homed. This function used to derive
// identity from the envelope: `agentID = info.Name`, then Register under it.
// Two things were wrong with that once the hop stopped decrypting:
//
//  1. the id was read out of the PAYLOAD, so it was whatever the relay put
//     there — a name the relay can mint, registered under an id the deny list
//     is never asked about;
//  2. it minted a fresh `relay-agent-<ms>` id for a nameless envelope, so the
//     same bytes could produce an unbounded set of ids.
//
// The id now comes from the caller, which is the CHANNEL PRINCIPAL this server
// assigned at admission (relay_ws.go). A cleartext agent_info arriving here is
// metadata FOR that principal, never a new identity: it may only refine the row
// the channel already owns, and it is deny-checked before it does.
//
// P31-F3 (ported): the session and channel are threaded in because this is the
// SECOND place a relayed agent can register — a channel that has a live
// vc.agentID and then sends agent_info again lands here — and an admission
// point with no deny check is a hole no matter which transport reached it. The
// refusal is answered on the channel it arrived on and the channel is closed,
// so a revoked peer does not keep a live virtual connection by re-registering.
func (s *Server) processAgentMessage(session *relaySession, chanID uint32, agentID string, env protocol.Envelope) {
	// If this is the first message from a relayed agent (AgentInfo),
	// register it like a direct connection.
	if env.Type == "agent_info" || (env.Result != nil && agentID == "") {
		var info protocol.AgentInfo
		if err := json.Unmarshal(env.Result, &info); err == nil {
			if agentID == "" {
				// No channel principal: there is nothing to attach this
				// envelope to, and inventing one here is exactly the
				// mint-from-payload defect this unit removes. Refuse.
				log.Printf("[server] relayed agent_info with no channel principal — not registered (an id is assigned at admission, never read out of a payload)")
				return
			}
			// P31-23A acceptance 3: the deny question is asked AGAIN here,
			// on the id the server assigned, before any row is written. A
			// channel can be revoked between admission and this frame; a
			// revocation that lands in that window must still deny.
			//
			// P31-109 (merge of main 9d3b4a4): main asked this at the second
			// relay admission point with a raw pair —
			// IsAgentRevoked(info.Name) || IsAgentRevoked(arrivalID). That pair
			// IS this call's two arguments: `bare` is the name the frame claims
			// and `composed` is the id the channel arrived under, and
			// denyDecision consults both literal spellings plus the mint
			// registry's union. So main's QUESTION is carried by the argument
			// list, not by a second deny call beside this one.
			//
			// What main carried and this arm did NOT is the ANSWER: main
			// refused the peer by name and tore the channel down; this arm only
			// logged and returned, so a peer refused for re-registering on a
			// channel was told nothing and kept the channel. A silent refusal
			// is a refusal an operator cannot see and a peer cannot act on.
			// revokeRefusal names BOTH ids; refuseRelayChannel answers on the
			// channel it arrived on and releases it (:1818). Main's manual
			// delete of the channel entry is NOT reproduced: releaseRefusedRelayChannel
			// already deletes it under channelsMu and aborts the exchange.
			//
			// Main's `agentID = info.Name` is NOT reproduced either: that is
			// the mint-from-payload defect P31-23A removed, and registering
			// under the claimed name here would reintroduce it at the very
			// site this unit pinned shut (TestP3123A_SecondAdmissionSiteCannotMintFromPayload).
			if s.denyDecision(agentID, info.Name) {
				s.refuseRelayChannel(session, chanID, revokeRefusal(agentID, info.Name))
				log.Printf("[server] relayed agent %s REFUSED at agent_info: revoked (link %s channel %d, matched bare name %q)",
					agentID, session.relayID, chanID, info.Name)
				return
			}
			s.registry.Register(agentID, info.Name, info.Version, info.OS, info.Arch, info.Mode, info.Capabilities, info.ServerRole)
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
			// where the posture is one-sided. Inactive posture: plain JSON via
			// WriteJSON.
			//
			// P31-128 §2.5 (U3) — ONE WRITER, BOTH FRAMES. This site used to
			// call encryptAgentFrame directly, i.e. it decided the key itself
			// and always took the FLEET branch of that helper: a channel with a
			// live L3 record received a fleet-sealed pong, whose AEAD header its
			// L3-first reader parses as a seq number. The peer_hello path above
			// writes unsealed on the same channel, so before this line the two
			// frames on one leg answered the key question differently. The pong
			// now goes through the SAME writer as the refusal, so the arm is
			// derived from the channel's facts and neither call site can name a
			// key.
			if _, werr := s.sealAgentWard(vc, pong, func(mt int, payload []byte) error {
				if mt == websocket.TextMessage {
					return vc.WriteJSON(pong)
				}
				return vc.WriteMessage(mt, payload)
			}); werr != nil {
				log.Printf("[server] relayed pong for %s not delivered: %v", agentID, werr)
			}
		}
		s.registry.Heartbeat(agentID)

	case protocol.TypePong:
		// P12-03: a pong may be the answer to the server's liveness probe.
		s.pongToPending(env)
		s.registry.RecordPong(agentID)

	// P31-165 — envelope parity: the relayed dispatcher mirrors the direct one
	// (server_ws.go:847-910) for the five agent -> server replies/requests that
	// had no arm here. Each arm carries the same registry/session effect as its
	// direct counterpart; without the arm the frame fell to default and was
	// stored as a msg_<millis> row with the effect never applied.

	case protocol.TypeHealthResult:
		// Direct counterpart server_ws.go:847-861: update resource usage and
		// refresh the capability set from the reported HealthResult.
		if env.Result != nil {
			var hr protocol.HealthResult
			if err := json.Unmarshal(env.Result, &hr); err == nil {
				s.registry.UpdateHealth(agentID, ResourceInfo{
					CPUPercent: hr.CPUPercent,
					MemoryMB:   hr.MemoryMB,
					DiskFreeMB: hr.DiskFreeMB,
				})
				if len(hr.Capabilities) > 0 {
					s.registry.UpdateCapabilities(agentID, hr.Capabilities)
				}
			}
		}

	case protocol.TypeError:
		// Direct counterpart server_ws.go:863-878: an error that answers a
		// pending request goes to that caller first; otherwise it is recorded
		// on the agent record (RecordError).
		s.pendingMu.Lock()
		if ch, ok := s.pendingReqs[env.ID]; ok {
			delete(s.pendingReqs, env.ID)
			s.pendingMu.Unlock()
			ch <- env
			return
		}
		s.pendingMu.Unlock()
		if env.Error != nil {
			s.registry.RecordError(agentID, env.Error.Message)
		}

	case protocol.TypeAuthRefreshResult, protocol.TypeTokenRotateResult:
		// Direct counterpart server_ws.go:880-892: the agent confirmed it
		// applied a rotated token. Record the event and schedule the next
		// expiry relative to the new token.
		var result protocol.TokenRotateResult
		if env.Result != nil {
			_ = json.Unmarshal(env.Result, &result)
		}
		log.Printf("[server] relayed agent %s rotated token (rotated=%v)", agentID, result.Rotated)
		s.sessions.AddMemory(agentID, "token_rotated_at", time.Now().UTC().Format(time.RFC3339))
		if s.tokenTTL > 0 {
			s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
		}

	case protocol.TypeAuthRequest, protocol.TypeTokenRefresh:
		// Direct counterpart server_ws.go:894-905: the agent asked for a
		// proactive token refresh; generate a new token and send it back.
		newToken := generateToken()
		if err := s.InitiateTokenRotation(agentID, newToken); err != nil {
			log.Printf("[server] relayed proactive refresh failed for agent %s: %v", agentID, err)
		} else {
			log.Printf("[server] sent refreshed token to relayed agent %s", agentID)
			if s.tokenTTL > 0 {
				s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
			}
		}

	case protocol.TypeAgentUpdateResult:
		// Direct counterpart server_ws.go:907-910: the agent confirmed it
		// started the new binary; record the old PID so the post-update kill
		// path can fire.
		s.handleAgentUpdateResult(agentID, env)

	case protocol.TypeStreamData:
		// P31-162: the relayed leg's parity with the direct arm
		// (server_ws.go:912-914). A relay forwards stream frames unfiltered
		// (internal/relay/relay.go) but this switch had no arm for them, so a
		// relayed frame fell through to default and was stored as a MESSAGE —
		// session memory grew a msg_<millis> base64 JPEG per frame while
		// last_stream_frame, the only key handleV1StreamFrame reads
		// (api_v1_transfer.go:389), was never written. The relayed dispatch
		// therefore answered NO_FRAME forever on a live stream while exec
		// through the same id returned in tens of milliseconds.
		//
		// Same value, same shape as the direct arm — but keyed by the STREAM the
		// frame names (P31-167), not by the agent: `last_stream_frame` is
		// last-writer-wins, and a relayed agent is exactly where two streams are
		// most likely to run at once. The agent-level key survives only as the
		// single-stream fallback inside storeStreamFrame.
		//
		// This arm is also the T2 exclusion: a frame is not a message, so it
		// must not reach the msg_<millis> write below. A case arm returns to
		// the read loop, which is what keeps it out — the default branch is
		// never reached for stream_data.
		s.storeStreamFrame(agentID, env.Result)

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
