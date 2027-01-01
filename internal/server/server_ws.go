package server

import (
	"encoding/json"
	"fmt"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// writeAgentFrameLocked writes one raw frame on an agent connection. The lock
// is the CONNECTION's, not a lookup: a directConn takes the mutex it carries
// and a virtualConn takes its session's, so this function cannot pick a mutex
// that belongs to a different socket than the one it writes. Before P28-20 it
// resolved the per-agent mutex (connWriteMu) here, which handed a socket the
// mutex of whichever arrival published last.
//
// agentID is retained only so the two call sites (the in-session plaintext
// refusal at :518 and the pong path at :572) read unchanged; it is not
// consulted for locking and must not become a lookup again.
func (s *Server) writeAgentFrameLocked(agentID string, conn Conn, msgType int, payload []byte) error {
	if writeMuProbe != nil {
		writeMuProbe(conn, writeLockOf(conn))
	}
	return conn.WriteMessage(msgType, payload)
}

// connWriteLock returns the per-connection write mutex for agentID and reports
// whether THIS call created the entry. One mutex per connection, whoever asks
// first: the arrival path must arm it BEFORE forwardArrival, because the uplink
// can deliver an upstream frame back through the forward link before
// ForwardAgent returns (P28-09). Replacing a populated entry would hand two
// callers different mutexes for one socket — the unlocked-writer race under
// another name.
//
// created reports whether THIS call created the entry. It is NOT an ownership
// claim at delete time: forwardArrival can park for as long as the uplink takes,
// and a second arrival of the same id inside that window keeps the entry this
// call created, registering and then owning it. The enforced invariant is that
// a delete is licensed only while no live connection has since registered under
// the id — and only for the entry this arrival created (P28-13); the refusal
// branch checks both under s.mu. Deleting an entry a live socket still answers
// to leaves that socket with no serialisation at all, so a caller must never
// delete on created alone (P28-11 B1, P28-13).
func (s *Server) connWriteLock(agentID string) (mu *sync.Mutex, created bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.connWriteMu[agentID]; existing != nil {
		return existing, false
	}
	mu = &sync.Mutex{}
	s.connWriteMu[agentID] = mu
	return mu, true
}

// updatePromotionKillDelay is how long the server waits for the promoted agent
// to stabilise before ordering the kill of its predecessor. A variable so the
// completion path can be tested without a three-second sleep per run.
var updatePromotionKillDelay = 3 * time.Second

// decryptAgentPayload is the ONE decrypt-before-parse helper (P23-14 c): the
// direct read loop (handleMessages, below) and the relay channel loop
// (relay_ws.go) both hand their inbound payloads through it. When the E2E
// posture is active the payload is decrypted; when inactive it passes through
// unchanged. The bool reports whether the posture is active, so a caller can
// distinguish "plaintext by posture" from "decrypted" when it must refuse
// plaintext traffic (P23-14 b). A decrypt failure is an error, never a
// pass-through: "broken key" must not be indistinguishable from "cleartext".
func (s *Server) decryptAgentPayload(data []byte) ([]byte, bool, error) {
	if s.e2eMgr == nil || !s.e2eMgr.IsActive() {
		return data, false, nil
	}
	plain, err := s.e2eMgr.Decrypt(data)
	if err != nil {
		return nil, true, err
	}
	return plain, true, nil
}

// encryptAgentFrame is the outbound half of the same posture (P23-13 live
// wire finding): with E2E active, the server does NOT write commands to the
// agent in cleartext — the first live capture showed exec params riding the
// wire as readable JSON on the server→agent leg while the agent→server leg
// was ciphertext. Every agent-ward envelope write goes through here: sealed
// as a BinaryMessage when the posture is active, TextMessage JSON otherwise.
// Caller owns the per-connection write lock; this helper only seals.
func (s *Server) encryptAgentFrame(env protocol.Envelope) (int, []byte, error) {
	if s.e2eMgr == nil || !s.e2eMgr.IsActive() {
		data, err := json.Marshal(env)
		return websocket.TextMessage, data, err
	}
	plain, err := json.Marshal(env)
	if err != nil {
		return websocket.BinaryMessage, nil, err
	}
	sealed, err := s.e2eMgr.Encrypt(plain)
	if err != nil {
		return websocket.BinaryMessage, nil, err
	}
	return websocket.BinaryMessage, sealed, nil
}

// writeEncryptedJSON marshals env, seals it under the active posture, and
// writes it on conn under the caller-provided locking already held. It is the
// one call every direct-connection agent-ward write uses (P23-13).
// PARENT FIX (orchestrator, c0b4c6d regression): when the posture is INACTIVE
// the write must go through conn.WriteJSON exactly as before this commit -
// every transport shim (direct conn, virtualConn, test harness conns) hooks
// its reply logic on WriteJSON; WriteMessage bypasses those hooks and strands
// the caller until the timeout. Active posture keeps the sealed-BinaryMessage
// WriteMessage path, which no E2E-off deploy ever exercises.
func (s *Server) writeEncryptedJSON(agentID string, conn Conn, env protocol.Envelope) error {
	// P31-56: route through the ONE agent-ward write so a v1 agent's commands
	// carry an L3 seq allocated under the same lock that writes them. When no
	// L3 record exists this is byte-identical to the pre-P31-56 path.
	return s.sendAgentFrame(agentID, conn, env)
}

// completeUpdatePromotion is the completion half of an update: after the
// promoted agent has reconnected, it waits for it to stabilise, orders the
// predecessor process killed through the new connection, and clears the dead
// `<agentID>-canary` registry row. It runs in its own goroutine from
// handleWebSocket. Split out as a method so tests can exercise the completion
// path directly (P9-14 / P9-12 A2: no test reached this call site).
func (s *Server) completeUpdatePromotion(agentID string, oldPID int) {
	time.Sleep(updatePromotionKillDelay) // give new agent time to stabilise
	killParams := protocol.TaskStopParams{PID: oldPID, Signal: 9}
	if _, err := s.forwardToAgentWithTimeout(agentID, protocol.TypeProcKill, killParams, 30*time.Second, ""); err != nil {
		log.Printf("[update] failed to kill old PID %d: %v (old process may have already exited)", oldPID, err)
	} else {
		log.Printf("[update] successfully killed old PID %d — update complete", oldPID)
	}
	// The purge runs after the kill attempt on BOTH paths. A failed kill means
	// the predecessor exited on its own — the handover still happened — and the
	// suffixed row is dead weight that reads as a second live agent either way.
	// P9-14: leaving it inside the success branch was defect B surviving its
	// own fix (P9-12 A2, server_ws.go:140-148).
	s.purgeCanaryRegistryRow(agentID)
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	// Auth check — accept primary, extra, or rotated tokens
	authHeader := r.Header.Get("Authorization")
	if !s.isValidToken(authHeader) {
		// P21-07: a relay rotated to a per-node credential presents that
		// credential on reconnect, not the shared token. Accepting it here is
		// what lets rotation finish without a server restart; the credential
		// is bound to one relay id by bindRelayIdentity at registration.
		//
		// P31-54: after a restart relaySecrets is empty, so the in-memory list
		// above cannot answer for a per-node node reconnecting with its own
		// credential. A value that hashes to a PERSISTED per-node record's
		// token_fp (current or rotation-grace previous) is admitted here so
		// bindRelayIdentity can verify it against that fingerprint. Without this
		// line the only credential such a node could get past the gate with is the
		// shared fleet token — the re-adoption path P31-54 removes.
		ok := false
		if strings.HasPrefix(authHeader, "Bearer ") {
			presentedCred := strings.TrimPrefix(authHeader, "Bearer ")
			ok = s.isValidRelayCredential(presentedCred) || s.isPersistedPerNodeCredential(presentedCred)
		}
		if !ok {
			log.Printf("[server] auth rejected from %s", r.RemoteAddr)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	upgrader := &websocket.Upgrader{
		ReadBufferSize:  65536,
		WriteBufferSize: 65536,
		CheckOrigin:     func(r *http.Request) bool { return true },
	}

	// P31-21 (F5): the credential this socket was admitted with, captured
	// BEFORE the upgrade so the relay path can bind identity from the header
	// instead of from the registration body. It is the same value this
	// function just admitted on — not a second source of truth — and it is
	// never logged.
	presented := ""
	if strings.HasPrefix(authHeader, "Bearer ") {
		presented = strings.TrimPrefix(authHeader, "Bearer ")
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[server] upgrade failed: %v", err)
		return
	}

	// P33-02 A6a: name every upgraded plaintext /ws socket by its resolved
	// client IP (the same clientIP the CIDR filter uses — XFF-aware per
	// P33-06, never the raw proxy hop). TLS upgrades log nothing, so the
	// rollout T4/T5 check is a grep count: 0 once only the TLS doorway is open.
	if r.TLS == nil {
		log.Printf("[ws] plaintext upgrade from %s", s.clientIP(r))
	}

	// Read first message — detect relay vs direct agent.
	// Relay connections send BinaryMessage with framing header.
	// Direct agents send TextMessage (plaintext posture) or BinaryMessage
	// (E2E-sealed envelope) with JSON Envelope.
	msgType, firstData, err := conn.ReadMessage()
	if err != nil {
		log.Printf("[server] failed to read first message: %v", err)
		conn.Close()
		return
	}

	// P28-09 (sealed-frame invariant): keep the bytes the agent actually sent.
	// The decrypt below replaces firstData with plaintext for LOCAL parsing
	// (agent id, policy); the forwarded channel must carry the agent's own
	// frame. Handing the plaintext to the uplink made the registration frame
	// the only unsealed frame on a sealed channel, so an E2E-active upstream
	// failed the AEAD tag check and dropped it — vc.agentID never set and
	// active_agents stayed 0 while every later frame decrypted fine.
	firstDataRaw := firstData

	if msgType == websocket.BinaryMessage {
		// P23-12 (input: P23-07 CHECK 6): an E2E-active agent's first frame is
		// BinaryMessage — AES-GCM ciphertext of its agent-info envelope (agent.go
		// writeMessage encrypts before sending; the agent hello is sent first) —
		// which the old code misread as relay framing: relay_ws.go's channel-0
		// guard parsed ciphertext bytes [1:5] as the channel id "got channel
		// 2993237412" and closed 21/22 live dials with 1006. Classification is
		// exact by GCM auth: same-key ciphertext decrypts (it IS an agent hello),
		// a genuine plaintext relay frame never authenticates (relay framing is
		// not E2E-sealed), so the relay path is unchanged in shape.
		if s.e2eMgr != nil && s.e2eMgr.IsActive() {
			plaintext, derr := s.e2eMgr.Decrypt(firstData)
			if derr != nil {
				// P23-12 classification by GCM auth: a frame that fails to
				// decrypt is relay framing, not a broken agent key.
				s.handleRelayConnection(conn, firstData, presented)
				return
			}
			// E2E-sealed agent hello: continue with the plaintext envelope.
			firstData = plaintext
		} else {
			// E2E inactive: a binary first frame can only be relay framing.
			s.handleRelayConnection(conn, firstData, presented)
			return
		}
	}

	// P23-14 (b) NO SILENT DOWNGRADE: an E2E-active server refuses a
	// plaintext TEXT hello instead of registering it. The codes are the ones
	// docs/SECURITY.md §2 names for this family (E2E_KEY_REQUIRED for the
	// strict/shared-token case). Fail closed: never register a client the
	// posture says must be encrypted.
	if msgType == websocket.TextMessage && s.e2eMgr != nil && s.e2eMgr.IsActive() {
		// P28-01: bounded log (one line per peer per 30s window + one summary
		// line carrying the suppressed count). The refusal itself is unchanged
		// and unconditional — a plaintext client in a reconnect loop used to
		// turn this refusal into 1,600 log lines/s and a filled disk.
		plaintextHelloRefusals.refused(helloRefusalClass, r.RemoteAddr)
		// P28-11 (O2): nil — pre-registration, so no agent id is parsed yet,
		// this socket is not in s.conns, and no delivery goroutine holds it.
		// P31-128: the peer is unreadPeer — it has proved nothing and names no
		// record, so the writer's table lands it on R2 → plaintext carrying the
		// true code. Classification is by the TABLE, not by the old `false`.
		s.writeForwardRefusal(conn, nil, unreadPeer{}, "E2E_KEY_REQUIRED", fmt.Errorf("server requires end-to-end encryption; agent sent a plaintext hello (E2E_KEY_REQUIRED)"))
		conn.Close()
		return
	}

	// Direct agent connection — parse first message as JSON Envelope
	var env protocol.Envelope
	if err := json.Unmarshal(firstData, &env); err != nil {
		log.Printf("[server] failed to parse agent info: %v", err)
		conn.Close()
		return
	}

	// P31-10 — the sealed-hello OFFER is consumed here, before anything else
	// reads the socket, and only when the posture admits it.
	//
	// `off` (the default) performs no read at all: agentSecAdmitsSealing()
	// returns false, sealedOffer is never called, no challenge is written and
	// no key is derived. That is what makes the default byte-identical to the
	// pre-P31-10 path, and TestP3122/P3123's inert cells still pass over it.
	//
	// `dual` and an offer present: run §4.1. A refusal is CLOSED here (name the
	// code, close the socket) rather than falling back to plaintext — a peer
	// that asked for a sealed session and failed the pin gate must not be
	// silently downgraded, because that turns "I am sealed" into a lie the
	// operator cannot see.
	//
	// `dual` and NO offer: fall through untouched. This is the whole point of
	// dual — an old peer that never sends sec_hello registers exactly as it
	// always did, and its session is labelled plaintext.
	sealedFor := ""
	if s.agentSecAdmitsSealing() {
		if hello, offered := sealedOffer(env); offered {
			if _, serr := s.negotiateSealedHandshake(conn, hello, ""); serr != nil {
				s.refuseSealedHandshake(conn, serr)
				return
			}
			sealedFor = hello.AgentID // consumed at registration, below
			// The offer is a HANDSHAKE frame, not a registration: read the
			// peer's real agent_info next, under the deadline the handshake
			// already proved the peer respects.
			_ = conn.SetReadDeadline(time.Now().Add(secHandshakeTimeout))
			_, next, rerr := conn.ReadMessage()
			_ = conn.SetReadDeadline(time.Time{})
			if rerr != nil {
				log.Printf("[server] sealed session: no agent_info after handshake: %v", rerr)
				conn.Close()
				return
			}
			// P31-65 (P31-62 §2.4): the registration on a sealed session is an
			// L3 payload, so this reader asks the L3 dispatch FIRST.
			//
			//	l3 && err == nil -> the plaintext is the registration
			//	l3 && err != nil -> REFUSE. Falling back to a raw parse here is
			//	                    the silent downgrade this chain exists to
			//	                    make structurally impossible: a peer that
			//	                    offered and completed a sealed handshake
			//	                    gets no second, cleartext attempt.
			//	!l3              -> parse raw exactly as before (the pre-handshake
			//	                    client, which never offers and so never
			//	                    reaches this branch with a record)
			//
			// The record is guaranteed present: negotiateSealedHandshake wrote
			// it under hello.AgentID, and the check at the end of this block
			// refuses the session when it does not survive to registration.
			if plain, l3, derr := s.decryptAgentPayloadL3(sealedFor, next); l3 {
				if derr != nil {
					// NOT a parse failure to be retried: the peer holds the
					// keys the record names and its registration did not open
					// under them. Name the refusal locally and close.
					//
					// P31-122S (F2b): the refusal goes through sendAgentFrame,
					// NOT writeForwardRefusal(…, true). `true` sealed under the
					// FLEET key for a peer this branch has just PROVED cannot
					// open under its L3 keys — and that peer, holding a live
					// record, opens L3 FIRST with no fleet fallback
					// (agent.go openInboundFrame). A fleet-sealed frame reaches
					// it as an L3 seq fault and fails the link, so the refusal
					// killed the connection it existed to inform. sendAgentFrame
					// is the one author of the key decision: with a record
					// present it seals under that record, which is the key the
					// peer derived and therefore the only frame it can open.
					log.Printf("[server] sealed session %s: registration did not open under its L3 keys — refused, never parsed as cleartext: %v", sealedFor, derr)
					s.noteSealHandshake(sealRefusalOther)
					if werr := s.sendAgentFrame(sealedFor, conn, protocol.Envelope{
						Type: "error",
						Error: &protocol.ErrorInfo{
							Code:    RefusalAgentSecPinMismatch,
							Message: fmt.Sprintf("sealed session %q: the registration frame did not authenticate under the session's L3 keys", sealedFor),
						},
					}); werr != nil {
						log.Printf("[server] sealed session %s: refusal not delivered: %v", sealedFor, werr)
					}
					conn.Close()
					return
				}
				next = plain
			}
			msgType, firstData = websocket.TextMessage, next
			env = protocol.Envelope{}
			if err := json.Unmarshal(firstData, &env); err != nil {
				log.Printf("[server] sealed session: agent_info parse error: %v", err)
				conn.Close()
				return
			}
		}
	}

	var info protocol.AgentInfo
	if env.Result != nil {
		if err := json.Unmarshal(env.Result, &info); err != nil {
			log.Printf("[server] failed to parse agent info: %v", err)
			conn.Close()
			return
		}
	}

	// Use agent's configured name as ID (unique per agent).
	// Falls back to server hostname if name is empty (backward compat).
	agentID := info.Name
	if agentID == "" {
		hostname, _ := os.Hostname()
		agentID = fmt.Sprintf("a0-%s", hostname)
	}

	// P31-10: a negotiated session is recorded under the id this server
	// ADMITTED, not the string the offer spelled. The offer's agent_id was
	// already required to be non-empty and is the key the pin was looked up
	// under; registration is where the two must agree, so a disagreement is a
	// refusal rather than a session that is sealed for one principal and
	// serving another.
	if sealedFor != "" {
		if sealedFor != agentID {
			s.refuseSealedHandshake(conn, fmt.Errorf("%w: handshake agent_id %q but registration names %q",
				session.ErrTranscriptField, sealedFor, agentID))
			return
		}
		// The record MUST be there: negotiateSealedHandshake wrote it under
		// hello.AgentID, which was just required to equal agentID. A miss means
		// the other half of this unit and this call site disagree, and the one
		// outcome that must never happen is registration proceeding as if a
		// session were sealed when no keys exist for it.
		if !s.recordSealedState(agentID) {
			s.refuseSealedHandshake(conn, fmt.Errorf("sealed session was negotiated for %q but no session record survives to registration", agentID))
			return
		}
	}

	// P31-32: an advertised name is a CLAIM, not an identity. A direct client
	// has no business advertising a composed id — "relay/" or any '/' in this
	// field is a client writing a separator the server alone writes. Refuse it
	// by name, before the deny check, so the answer is "your name is not a
	// name" rather than a revocation miss. Measured bypass at 8b01c2e:
	// name="relay/x/offender" registered here while "offender" was denied.
	if reason, bad := relayShapeRefusal(info.Name); bad {
		log.Printf("[server] direct agent %s REFUSED at arrival: %s (%s)", agentID, RefusalAgentNameShape, reason)
		s.writeForwardRefusal(conn, nil, directPeerFor(agentID, conn), RefusalAgentNameShape, fmt.Errorf("%s: %s", RefusalAgentNameShape, reason))
		conn.Close()
		return
	}

	// P31-35: an EMPTY advertised name is not an identity when a deny list is in
	// force — the direct half of the branch P31-33 added at relay_ws.go:519.
	//
	// The minted fallback above is a0-<server hostname>, so every nameless
	// direct client on this host collapses onto ONE id, and the deny list holds
	// BARE names: "a0-6f686fd8394e" can never be spelled on it. A revoked agent
	// that simply omits `name` therefore reconnects into the one identity the
	// operator cannot revoke. Measured at e177bc5: with p3120Deny("some-other-agent")
	// in force, p2104DialAgent(t, ts, "") registered as a0-6f686fd8394e.
	//
	// The condition is P31-33's, deliberately identical: on a server that has
	// revoked nobody there is nothing for a nameless declaration to evade, so an
	// honest pre-upgrade client keeps its backward-compatible admission
	// (TestP3133_NamelessAgentAdmittedWhenNoDenyList is the relay control;
	// TestP3135_NamelessDirectAgentAdmittedWhenNoDenyList is this transport's).
	// The client chose the absence, so the argument at
	// revoke_enforcement.go:69-74 ("the client did not choose the MINTED id")
	// does not reach the decision to send no name at all.
	//
	// Refused with the same code and the same writer the shape gate above uses,
	// so both transports answer one way and the client learns why: an agent that
	// is told FORWARD_AGENT_NAME_SHAPE can set a name and reconnect, where a
	// silent close is an unexplained redial loop.
	if info.Name == "" && s.revocationsInForce() {
		reason := "direct client declared no name — the server-minted a0-<hostname> id cannot be on the deny list; set a name on this client"
		log.Printf("[server] direct agent %s REFUSED at arrival: %s (nameless, deny list in force)", agentID, RefusalAgentNameShape)
		s.writeForwardRefusal(conn, nil, directPeerFor(agentID, conn), RefusalAgentNameShape, fmt.Errorf("%s: %s", RefusalAgentNameShape, reason))
		conn.Close()
		return
	}

	// Check if agent has been revoked — reject the connection.
	//
	// P31-32: through the shared resolver (denyDecision), on the name the
	// SERVER decided this arrival is. Reading IsAgentRevoked(agentID) raw here
	// is what let a client pick the string the deny list was asked about; the
	// resolver is the same one the relayed path uses, so both transports answer
	// one way. A direct arrival has no relay context, so the composed id is
	// empty and the bare name is the one just admitted above.
	//
	// P31-122 (A2/A4) — THE CONTRACT MOVED. This branch used to close SILENTLY
	// and TestP3120_DirectRevokedAgentStillRefused pinned the silence ("the
	// proof is the close, not a payload"). That was written when the relay leg
	// could not deliver a refusal either, so silence was at least CONSISTENT.
	// The relay leg now delivers, which makes a silent close here an
	// inconsistency an operator cannot debug: the same revoked agent learns its
	// code through a relay and sees an unexplained redial loop when it dials
	// directly. Both legs are told, so the pin is inverted rather than deleted
	// — the cell still proves the deny path fires, it now also proves the agent
	// is TOLD.
	//
	// sendAgentFrame, not a raw write: it is the ONE agent-ward write and its
	// dual branch is the right one here. A peer that negotiated a payload
	// session (sealedFor) has a live L3 record by this point and would DROP a
	// fleet-sealed frame (P31-67: no fleet fallback after a record); a peer that
	// did not is sealed under the posture, or written plaintext when the
	// posture is inactive. No mutex is passed for the same reason the other
	// pre-registration refusals pass nil: this socket is not in s.conns and no
	// delivery goroutine holds it.
	if s.denyDecision("", agentID) {
		log.Printf("[server] server: revoked agent %s attempted to connect — rejecting (%s)", agentID, RefusalAgentRevoked)
		ferr := &ForwardRefusalError{
			Code:    RefusalAgentRevoked,
			AgentID: agentID,
			Reason:  fmt.Sprintf("agent %s is on the deny list — this endpoint refuses it", agentID),
		}
		if werr := s.sendAgentFrame(agentID, conn, protocol.Envelope{
			Type:  "error",
			Error: &protocol.ErrorInfo{Code: ferr.Code, Message: ferr.Error()},
		}); werr != nil {
			log.Printf("[server] revocation refusal for %s not delivered: %v", agentID, werr)
		}
		conn.Close()
		return
	}

	// P31-56 §4.2 mechanism 5 — the payload-seal FLOOR, checked BEFORE the agent
	// is registered. Under `require`, a peer that never reached v1 would have
	// its payloads sealed with the shared operator token, which a relay holds;
	// admitting it and logging the fact is how a posture becomes a suggestion.
	// The refusal is named and closes the socket, and no registry row is
	// created, so "refused" and "admitted at v0" cannot look the same.
	if ferr := s.payloadSealFloorRefusal(agentID, conn); ferr != nil {
		log.Printf("[agent-sec] payload seal REFUSED: %s under posture %s — %v",
			agentID, s.PayloadSealPosture(), ferr)
		s.writeForwardRefusal(conn, nil, directPeerFor(agentID, conn), RefusalAgentSecPinMismatch, ferr)
		conn.Close()
		return
	}

	// P31-09: the direct arrival's id IS its identity; recording it makes the
	// registry answer for an agent whose composed spellings were recorded on
	// the relay transport (a revocation against one of those now denies this
	// bare arrival — the denyDecision union above consults them). Recorded
	// after the deny check, so a refused arrival is not minted into the map.
	if err := s.identities.Record(agentID, agentID); err != nil {
		log.Printf("[server] direct agent %s: mint registry record failed: %v", agentID, err)
	}

	// P21-04: the policy decides where this client registers. `local` (and any
	// server without an uplink, i.e. a chain root) registers here; `relay` and
	// `relay_all` register upstream and leave a read-only mirror behind. A
	// refused forward is answered with its named code and the socket closes —
	// never a silent local registration the policy did not ask for.
	// P28-09 (A1): the deliver closure runs on the uplink read goroutine while
	// handleMessages answers pings and forwardToAgent writes commands on the
	// SAME socket. Every one of those writers serialises on the mutex the
	// SOCKET carries (P28-20); before that, this was a bare WriteMessage and,
	// once registration started succeeding, it panicked the process at gorilla
	// flushFrame ("concurrent write to websocket connection"), taking every
	// agent on the hop with it. The instance is armed before forwardArrival
	// because the upstream can answer before ForwardAgent returns.
	writeMu, muCreated := s.connWriteLock(agentID)
	// The socket's own lock IS the instance armed above — one construction per
	// direct socket, after the upgrade and before the park, so the deliver
	// closure, the pong path and the pre-registration refusal all take the same
	// mutex by identity rather than by a lookup that can disagree with them.
	dc := newDirectConn(conn, writeMu)
	link, ferr := s.forwardArrival(agentID, Chain{}, func(p []byte) {
		if writeMuProbe != nil {
			writeMuProbe(dc, dc.mu)
		}
		_ = dc.WriteMessage(websocket.TextMessage, p)
	}, firstDataRaw)
	if ferr != nil {
		// Nothing registered by THIS arrival. A delete is licensed only while
		// no live connection has since registered under the id: forwardArrival
		// can park for as long as the uplink takes, and a second arrival of the
		// same id inside that window keeps the entry connWriteLock handed out.
		// `muCreated` is a fact about creation, not ownership — deleting on it
		// alone strips the mutex of the connection that now owns it, leaving
		// its pong path and writeToAgentLocked writing bare on one socket
		// (P28-13, reproduced by TestP2813_*). The identity check on the entry
		// keeps this branch from deleting a mutex that is no longer the one this
		// arrival created.
		if muCreated {
			s.mu.Lock()
			if s.conns[agentID] == nil && s.connWriteMu[agentID] == writeMu {
				delete(s.connWriteMu, agentID)
			}
			s.mu.Unlock()
		}
		code, _ := isForwardRefusal(ferr)
		log.Printf("[server] agent %s refused at arrival: %v", agentID, ferr)
		// The deliver closure armed above can already have written a frame on
		// THIS socket inside ForwardAgent's write-failure window, so the
		// refusal goes out under writeMu too. Nobody holds it at this point:
		// the arrival path arms before forwardArrival and never locks around
		// the call (P28-11 O2).
		s.writeForwardRefusal(conn, writeMu, directPeerFor(agentID, conn), code, ferr)
		conn.Close()
		return
	}
	if link != nil {
		// P31-161: a forwarded arrival is not waiting for anything. Clear any
		// earlier local-landing record for this id, so the reconcile does not
		// try to forward an agent that already is.
		s.forgetPendingLocalLanding(agentID)
		log.Printf("[server] agent %s forwarded upstream via %s (policy enforced, mirrored; serving locally too)", agentID, link.Via)
		// P22-06: dual registration — the client stays a live local row AND
		// appears upstream as relay/<link>/<name>. The mirror hook in
		// handleMessages carries its frames upstream from now on, and the
		// link map records the channel so a policy toggle can pull it back
		// down live without touching the client's socket.
		s.registry.Register(agentID, info.Name, info.Version, info.OS, info.Arch, info.Mode, info.Capabilities, info.ServerRole)
		s.sessions.CreateSession(agentID)
		s.mu.Lock()
		s.conns[agentID] = dc
		// P28-16: publish the mutex THIS arrival armed, unconditionally. Compared
		// with a publish-if-nil rule, the only case this changes is the one that
		// matters: a refused peer can delete this arrival's entry while it is
		// parked in forwardArrival, a third arrival can then mint a replacement,
		// and this arrival's deliver closure still holds the instance armed at
		// :321. Publishing-if-nil would keep that foreign entry, leaving the live
		// socket with one mutex for its uplink deliver closure and another for its
		// pong/command path. connWriteLock returns the existing entry when one
		// exists (:81-83), so outside the delete/re-mint window this is a no-op.
		//
		// P28-20: this entry is no longer what a write resolves its lock from —
		// dc carries that instance — so the relay lane's ownership token can no
		// longer decide a direct socket's serialisation. It stays as the record.
		s.connWriteMu[agentID] = writeMu
		s.mu.Unlock()
		s.noteForwardLink(agentID, link)
		go s.autoResumeTransfers(agentID)
		if s.tokenTTL > 0 {
			s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
		}
		// P31-120: record which credential class admitted THIS direct socket,
		// from the same `presented` value the auth gate above accepted. The
		// dually-registered agent is still a live direct transport this server
		// serves, so it belongs in the counter for the same reason it belongs
		// in the registry.
		s.noteAgentCredential(agentID, s.classifyPresentedCredential(presented))
		go s.handleMessages(agentID, dc)
		return
	}

	// P31-161: the client landed locally and stays connected (this is the
	// rule-1 landing: no uplink configured when DecideForward ran, so
	// relay/relay_all terminated here). Record it as waiting so the uplink
	// coming up later re-evaluates the decision and re-parents this client
	// without a reconnect. A landing with an uplink present was a POLICY
	// decision (`local`) — the live toggle owns that one, not this record.
	if s.uplinkForward() == nil {
		s.notePendingLocalLanding(agentID)
	}

	// Register agent
	s.registry.Register(agentID, info.Name, info.Version, info.OS, info.Arch, info.Mode, info.Capabilities, info.ServerRole)

	// Create session
	s.sessions.CreateSession(agentID)

	// Store connection
	s.mu.Lock()
	s.conns[agentID] = dc
	// P28-16: publish the mutex THIS arrival armed rather than minting a second
	// one, and publish it unconditionally. A refused peer arrival can legitimately
	// delete the entry while this arrival was parked in forwardArrival, and a third
	// arrival can mint a replacement before this one registers; the deliver closure
	// already captured writeMu, so registration has to install that same instance
	// or the socket ends up with two mutexes, one of them unreachable from the pong
	// path. Publishing-if-nil keeps whatever instance won that window, which is the
	// same defect from the other side.
	s.connWriteMu[agentID] = writeMu
	s.mu.Unlock()

	// P43-01 D-4 (default off): resume agent_disconnect rows for this agent.
	go s.autoResumeTransfers(agentID)

	// Check if this agent was recently updated. If so, the old process is
	// still running (with the old PID). We need to kill it via the new agent.
	s.pendingMu.Lock()
	if pending, ok := s.pendingUpdates[agentID]; ok {
		oldPID := pending.OldPID
		delete(s.pendingUpdates, agentID)
		s.pendingMu.Unlock()

		// P9-11: the promoted agent is live, so the artifact is no longer
		// being delivered — release its retention pin.
		if artifact := s.takeUpdateArtifact(agentID); artifact != "" {
			s.clearArtifactInFlight(artifact)
		}

		log.Printf("[update] agent %s reconnected after update — scheduling kill of old PID %d", agentID, oldPID)

		// Wait a moment for the new agent to be fully ready, then kill the old process.
		// We send proc_kill to the NEW agent (which is now connected) to kill the OLD process.
		go s.completeUpdatePromotion(agentID, oldPID)
	} else {
		s.pendingMu.Unlock()
	}

	// Track token expiry so the rotation goroutine can proactively rotate it.
	if s.tokenTTL > 0 {
		s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
	}

	// Determine protocol version (missing = "1" = old agent)
	protoVer := info.ProtocolVersion
	if protoVer == "" {
		protoVer = "1"
	}

	log.Printf("[server] agent connected: %s (%s/%s, mode=%s, protocol=%s)", agentID, info.OS, info.Arch, info.Mode, protoVer)

	// P31-120: the credential class this socket was ADMITTED with, recorded
	// beside the registration it belongs to. `presented` is the Bearer value
	// captured before the upgrade and accepted by the gate at the top of this
	// function — the same value, not a second read of the header. No admission
	// decision below or above branches on this; it is an observation.
	s.noteAgentCredential(agentID, s.classifyPresentedCredential(presented))

	// Handle messages
	go s.handleMessages(agentID, dc)
	// P8-04: on reconnect, ask the agent for the spool state of jobs this
	// server still holds open, so a guardian report resolves the record.
	go s.reconcileAgentJobs(agentID)
}

// handleMessages processes incoming WebSocket messages from an agent. The
// socket arrives as a *directConn so that every agent-ward write it makes (the
// pong reply and the in-session plaintext refusal) carries the same lock the
// arrival's deliver closure holds — reads stay bare, because exactly one
// goroutine reads a direct socket (P28-20).
func (s *Server) handleMessages(agentID string, conn *directConn) {
	defer func() {
		conn.Close()
		s.mu.Lock()
		// Only delete the connection if it's still ours.
		// During an update, a new agent connects and replaces the old connection
		// in s.conns. The old handleMessages goroutine should NOT delete the
		// new agent's connection.
		stillOurs := s.conns[agentID] == Conn(conn)
		if stillOurs {
			delete(s.conns, agentID)
			delete(s.connWriteMu, agentID)
		}
		s.mu.Unlock()
		// Only unregister if the connection was ours (not replaced by a new agent)
		if stillOurs {
			// P22-06: a forwarded agent that disconnects takes its upstream
			// channel down with it — the upstream registration must not
			// outlive the client that owns it.
			if link, fwd := s.forwardLinkedAgent(agentID); fwd {
				link.Close()
				s.forgetForwardLink(agentID)
				s.dropMirrored(agentID)
			}
			// P31-161: a client that is gone is no longer waiting for an uplink;
			// dropping the record lets the reconcile loop idle out.
			s.forgetPendingLocalLanding(agentID)
			s.registry.Unregister(agentID)
			s.sessions.RemoveSession(agentID)
			s.ClearTokenExpiry(agentID)
			// P31-120: the credential class dies with the transport, beside
			// every other session-scoped fact above. An agent that is not
			// connected has no credential in force, so the counter must not
			// keep reporting one.
			s.forgetAgentCredential(agentID)
			// P31-56: the L3 payload keys and their seq ledger die with the
			// transport. A record that outlived its socket would keep a
			// plaintext row labelled v1 and, worse, would let a later
			// reconnecting socket inherit a counter it never earned.
			s.dropL3Session(agentID)
			// P8-04: an agent dropped with a detached job open cannot be the
			// executor of its cleanup. Arm the 120s recovery escalation; the
			// guardian on the host is still the one that runs on_death.
			s.agentJobsDisconnected(agentID)
		}
		log.Printf("[server] agent disconnected: %s", agentID)
	}()

	for {
		msgType, data, err := conn.readMessage()
		if err != nil {
			log.Printf("[server] read error from %s: %v", agentID, err)
			return
		}

		// P22-06: a forwarded agent's frames mirror upstream, raw as
		// received — the uplink carries exactly what the agent sent (the
		// same payload shape pipeForwardedAgent carried). A mirror failure
		// never stops local serving: the local row is the serving truth.
		if link, fwd := s.forwardLinkedAgent(agentID); fwd {
			if serr := link.Send(data); serr != nil {
				log.Printf("[forward] mirror to upstream for %s failed: %v", agentID, serr)
			}
		}

		// P23-14 (b)+(c): one shared decrypt-before-parse helper. When the
		// posture is active but the frame is a plaintext TEXT frame, that is
		// the downgrade the posture forbids — refused in place (the agent
		// cannot have negotiated back to cleartext mid-session), never
		// decrypted ("probably plaintext") and never parsed. A decrypt
		// failure on a binary frame is logged and dropped: a broken key is
		// an error, not a pass-through.
		if s.e2eMgr != nil && s.e2eMgr.IsActive() && msgType == websocket.TextMessage {
			// P28-01: same bound as the hello refusal (separate class/budget,
			// per peer, summary per window). Refusal + payload unchanged.
			plaintextFrameRefusals.refused(frameRefusalClass, conn.remoteAddr(), agentID)
			ref := &ForwardRefusalError{Code: "E2E_KEY_REQUIRED", AgentID: agentID, Reason: "server requires e2e; agent sent plaintext after registration"}
			// P28-11 (O1): this socket is registered and other agent-ward
			// writers take connWriteMu, so the refusal cannot write bare —
			// same defect class as the pong path P8-06 fixed.
			_ = s.writeAgentFrameLocked(agentID, conn, websocket.TextMessage, forwardRefusalPayload(ref))
			continue
		}
		// P31-56 — the L3 dispatch, BEFORE the shared-token helper. A live L3
		// record means this agent's frames are per-agent sealed: they open
		// under k_c2s or they are dropped. There is no second attempt under
		// the token, which is the mechanism that makes a silent downgrade
		// structurally impossible rather than merely discouraged.
		//
		// The link-fatal case (seq reuse or gap) closes the socket: continuing
		// would leave the ledger permanently wrong, so every later honest frame
		// would be refused too and the link would be dead while still counting
		// bytes. Nothing diagnostic is written to the peer.
		plain, l3, derr := s.decryptAgentPayloadL3(agentID, data)
		if derr != nil {
			if isL3LinkFault(derr) {
				log.Printf("[l3] closing the link for %s: %v", agentID, derr)
				return
			}
			if l3 {
				// A frame that did not authenticate: DROPPED, never parsed.
				// The bounded line was already written by the dispatch.
				continue
			}
			log.Printf("[server] e2e decrypt error from %s: %v", agentID, derr)
			continue
		}
		data = plain

		var env protocol.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			log.Printf("[server] json decode error from %s: %v", agentID, err)
			continue
		}

		// P21-04: the direct path goes through the same admission as a
		// relayed one. Parity is asserted here and in the relay loop, not
		// inherited from the transport.
		// P22-07: two exemptions, both because the frame is not
		// agent-initiated traffic:
		//   1. tunnel-plane DATA frames — an exec-style admission token per
		//      echoed byte throttled the tunnel itself, and under repetition
		//      the read loop silently dropped tunnel_data frames once the
		//      bucket ran dry (live 9/20, all timeouts on verified ports).
		//      The tunnel's admission happens once, at create.
		//   2. replies to a request the SERVER is waiting on (tunnel_opened,
		//      exec results, pongs) — refusing a reply strands the server's
		//      own caller with a timeout, which is the same
		//      published-but-dead shape as the data-plane drop.
		if env.Type != protocol.TypeTunnelData && !s.isPendingReply(env.ID) && !s.admitInbound(agentID, false) {
			log.Printf("[server] agent %s: rate/concurrency limit refused", agentID)
			continue
		}

		switch env.Type {
		case protocol.TypePing:
			pong := protocol.NewPong(env.ID)
			// P8-06 (P8-16 crash evidence): this was the only server-side
			// WebSocket write that did not take the per-connection write mutex.
			// A pong landing while forwardToAgent was writing an fs-write
			// response is exactly the "concurrent write to websocket
			// connection" panic at gorilla flushFrame. Every writer on a
			// connection serializes through connWriteMu, so the race cannot
			// form — for any payload size, which is why chunk size was never
			// the real threshold.
			// P23-13: the pong goes out sealed like every other frame.
			// (compile fix, parent close): conn is concrete *websocket.Conn in
			// handleMessages and virtualConn never reaches this loop; assert
			// through the Conn interface instead of a dead concrete type-assert.
			var connI Conn = conn
			if err := s.sendAgentFrame(agentID, connI, pong); err != nil {
				log.Printf("[server] pong to %s failed: %v", agentID, err)
			}
			s.registry.Heartbeat(agentID)

		case protocol.TypePong:
			// P12-03: a pong may be the answer to the server's liveness
			// probe — hand it to the waiting probe before recording it.
			s.pongToPending(env)
			s.registry.RecordPong(agentID)

		case protocol.TypeHealthResult:
			// Agent reported health; update resource usage and refresh heartbeat.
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
			// Error responses from agents may be replies to pending requests
			// (e.g. "not yet implemented" for stub capabilities). Check
			// pendingReqs FIRST so the HTTP handler gets the error instead
			// of timing out.
			s.pendingMu.Lock()
			if ch, ok := s.pendingReqs[env.ID]; ok {
				delete(s.pendingReqs, env.ID)
				s.pendingMu.Unlock()
				ch <- env
				continue
			}
			s.pendingMu.Unlock()
			if env.Error != nil {
				s.registry.RecordError(agentID, env.Error.Message)
			}

		case protocol.TypeAuthRefreshResult, protocol.TypeTokenRotateResult:
			// Agent confirmed it applied a rotated token. Record the event and
			// schedule the next expiry from now (relative to the new token).
			// Handles both old ("auth_refresh_result") and new ("token_rotate_result") names.
			var result protocol.TokenRotateResult
			if env.Result != nil {
				_ = json.Unmarshal(env.Result, &result)
			}
			log.Printf("[server] agent %s rotated token (rotated=%v)", agentID, result.Rotated)
			s.sessions.AddMemory(agentID, "token_rotated_at", time.Now().UTC().Format(time.RFC3339))
			if s.tokenTTL > 0 {
				s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
			}

		case protocol.TypeAuthRequest, protocol.TypeTokenRefresh:
			// Agent requested a proactive token refresh (its token is nearing
			// expiry). Generate a new token and send it back.
			newToken := generateToken()
			if err := s.InitiateTokenRotation(agentID, newToken); err != nil {
				log.Printf("[server] proactive refresh failed for agent %s: %v", agentID, err)
			} else {
				log.Printf("[server] sent refreshed token to agent %s", agentID)
				if s.tokenTTL > 0 {
					s.SetTokenExpiry(agentID, time.Now().Add(s.tokenTTL))
				}
			}

		case protocol.TypeAgentUpdateResult:
			// Agent confirmed it started the new binary. Record the old PID
			// so we can kill it once the new agent connects.
			s.handleAgentUpdateResult(agentID, env)

		case protocol.TypeStreamData:
			// Agent sent a screen stream frame. Store it under the STREAM that
			// produced it (P31-167: the frame carries its own stream id, so two
			// concurrent streams on one agent keep their own frames).
			s.storeStreamFrame(agentID, env.Result)

		default:
			// Check if this is a response to a pending request (exec, fs_read, etc.)
			s.pendingMu.Lock()
			if ch, ok := s.pendingReqs[env.ID]; ok {
				delete(s.pendingReqs, env.ID)
				s.pendingMu.Unlock()
				ch <- env
				continue
			}
			s.pendingMu.Unlock()

			// Handle tunnel data from agent (target→client direction)
			if env.Type == protocol.TypeTunnelData {
				s.handleTunnelDataFromAgent(env)
				continue
			}

			// Store results in session context if relevant
			s.sessions.AddMemory(agentID, "last_msg_type", env.Type)
			s.sessions.AddMemory(agentID, fmt.Sprintf("msg_%d", time.Now().UnixMilli()), string(mustMarshalRaw(env)))
		}
	}
}
