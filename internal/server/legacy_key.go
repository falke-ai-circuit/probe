package server

// P31-120 — the LEGACY-KEY COUNTER: `agents_on_legacy_key`.
//
// WHY THIS FILE EXISTS. P31-15 (decommission the shared fleet key) gates on
// `agents_on_legacy_key == 0`, and the token occurred ZERO times in this tree:
// the gate could never fire because nothing counted the fact it names. The
// P31-14A surface counts seal verdicts, enrolments, forward admission, pin
// provenance and the L1 listener — none of which answers "how many registered
// agents authenticated on the shared fleet key rather than on a per-agent
// credential". Five counters about sealing are not one counter about the key.
//
// WHAT IS COUNTED, POSITIVELY. An agent is on the legacy key when the
// credential that admitted its live transport is a fleet-wide shared value:
// the primary token (s.token) or one of the rollover extras (s.tokens). Both
// are held by the whole fleet by construction, so possession names no peer —
// the same honesty P21-07's CredentialScopeShared records for relays.
//
// Two transports, two records, because the tree already keeps them separately
// and inventing a third would be the second truth P31-14A §3.2 forbids:
//
//   - DIRECT agent: classified at admission from the Bearer value the socket
//     was ADMITTED with (handleWebSocket's `presented`, captured before the
//     upgrade) and recorded per agent id here. This is the one piece of state
//     this unit adds, and it is in-memory only, written at registration,
//     dropped with the transport — the same lifecycle as s.conns, because
//     "which credential admitted this socket" is a fact about a live socket,
//     not about a previous server process.
//   - RELAYED agent: derived on every read from the relay session's persisted
//     identity record (TokenFPScope), which bindRelayIdentity writes at relay
//     admission and rotateRelayCredential moves to per-node. No new writer:
//     the record already existed, it just had no reader for this question.
//
// WHY THE DIRECT SIDE NEEDED A RECORD AT ALL, stated plainly: isValidToken
// collapses all three credential classes (primary, extra, rotated) into one
// bool, so at read time the server could not say which one admitted a live
// direct socket. Recording the class at admission is the additive half of this
// unit; the admission decision itself is untouched — isValidToken answers
// exactly what it answered before, and this file only observes its input.
//
// WHAT THIS COUNTER CANNOT SEE, and it is a real blind spot for the gate: an
// agent that is not currently connected has no credential in force, so it is
// not counted. Zero therefore means "no LIVE TRANSPORT is authenticating on the
// fleet key", not "nobody in the fleet holds it". An offline agent's next dial
// is counted when it lands. Recording a credential class per registry ROW
// would answer the wider question, and that would mean persisting a derived
// fact the tree deliberately keeps un-persisted (registry.go's SecState,
// PinSource, PayloadSeal all state the rule); it is named here as the field
// that would have to exist rather than smuggled in as a proxy.
//
// P31-120F: the OTHER way a live agent used to read zero is closed, so the
// sentence above is now true of the whole live population. bindRelayIdentity
// (relay_identity.go) classified every presented credential but s.token as
// per-node, while the direct transport called a rollover extra (s.tokens, the
// documented SetExtraTokens path) fleet-shared: one value, two classes, and a
// relayed agent on the extra counted 0 while a direct agent on the SAME value
// counted 1 — measured at acb01e7. Both transports now ask
// classifyPresentedCredential, so a live agent on s.token or on any s.tokens
// extra counts whichever transport it rides. The residual gap is the offline
// agent and only the offline agent.
//
// NOT A PROXY. pin_source == none is not used and must not be: a pin's
// provenance is a statement about key material presented in a handshake, and
// an agent can hold an operator pin while still authenticating on the fleet
// token. These are different facts and the counter counts only its own.

import (
	"crypto/subtle"
	"sync"
)

// Credential class vocabulary for one live agent transport. Closed set: a
// reader can grep the string an operator sees, and no value carries an id,
// a fingerprint or any key material (the sec-block shape rule).
const (
	// CredScopeFleetShared — the credential in force is a fleet-wide shared
	// value (primary token or a rollover extra). The population P31-15 retires.
	CredScopeFleetShared = "fleet-shared"
	// CredScopePerAgent — the credential in force was minted for one agent
	// (a rotated agent token, rotatedTokens). Not the legacy key.
	CredScopePerAgent = "per-agent"
	// CredScopeOther — a credential this classifier cannot attribute to either
	// class (an operator bearer, or a value admitted because auth is off).
	// Deliberately NOT counted as legacy: the counter reports what it can
	// prove, never "unknown therefore guilty".
	CredScopeOther = "other"
	// CredScopeNone — the socket presented nothing.
	CredScopeNone = "none"
)

// legacyKeyLedger is the per-agent credential class for live DIRECT transports.
// Zero value is not usable; NewServer constructs the map. Guarded by its own
// mutex so a read never nests inside s.mu or relayIdentityMu — see
// agentsOnLegacyKey's lock order note.
type legacyKeyLedger struct {
	mu      sync.RWMutex
	byAgent map[string]string
}

// classifyPresentedCredential names the class of the credential a socket was
// admitted with. It is a pure observation of the same value handleWebSocket
// already captured and isValidToken already accepted: it decides nothing, and
// no admission path branches on its answer.
//
// ONE VALUE, ONE CLASS (P31-120F/F1). This is the only classifier of a
// presented credential in the tree, and BOTH transports ask it: the direct
// arrival records its answer here, and bindRelayIdentity (relay_identity.go)
// asks it before writing TokenFPScope, so a rollover extra cannot be
// fleet-shared on one transport and per-node on the other. Before this, the
// relay path recognised only s.token and a relayed agent on an extra read 0
// while a direct agent on the same value read 1.
//
// Constant-time compares mirror isValidToken's, so the classifier cannot become
// a timing oracle beside the gate it describes.
func (s *Server) classifyPresentedCredential(presented string) string {
	if presented == "" {
		return CredScopeNone
	}
	if s.token != "" && subtle.ConstantTimeCompare([]byte(presented), []byte(s.token)) == 1 {
		return CredScopeFleetShared
	}
	for _, t := range s.tokens {
		if t != "" && subtle.ConstantTimeCompare([]byte(presented), []byte(t)) == 1 {
			return CredScopeFleetShared
		}
	}
	s.tokenMu.Lock()
	perAgent := false
	for _, rt := range s.rotatedTokens {
		if rt != "" && subtle.ConstantTimeCompare([]byte(presented), []byte(rt)) == 1 {
			perAgent = true
			break
		}
	}
	s.tokenMu.Unlock()
	if perAgent {
		return CredScopePerAgent
	}
	return CredScopeOther
}

// noteAgentCredential records the class for a live direct transport. Called at
// registration, beside the conns write, and never on a refusal path: a socket
// that was not admitted has no credential in force and is not a row.
func (s *Server) noteAgentCredential(agentID, class string) {
	if s.legacyKeys == nil || agentID == "" || class == "" {
		return
	}
	s.legacyKeys.mu.Lock()
	if s.legacyKeys.byAgent == nil {
		s.legacyKeys.byAgent = make(map[string]string)
	}
	s.legacyKeys.byAgent[agentID] = class
	s.legacyKeys.mu.Unlock()
}

// forgetAgentCredential drops the class with the transport. An agent that is
// not connected has no credential in force; keeping the last one would make the
// counter report a fleet that is not currently using the key.
func (s *Server) forgetAgentCredential(agentID string) {
	if s.legacyKeys == nil || agentID == "" {
		return
	}
	s.legacyKeys.mu.Lock()
	delete(s.legacyKeys.byAgent, agentID)
	s.legacyKeys.mu.Unlock()
}

// agentCredentialClass reports the recorded class for a direct transport, or
// CredScopeNone when nothing is recorded (not connected, or relayed).
func (s *Server) agentCredentialClass(agentID string) string {
	if s.legacyKeys == nil || agentID == "" {
		return CredScopeNone
	}
	s.legacyKeys.mu.RLock()
	class := s.legacyKeys.byAgent[agentID]
	s.legacyKeys.mu.RUnlock()
	if class == "" {
		return CredScopeNone
	}
	return class
}

// agentsOnLegacyKey is the counter P31-15's gate names: the number of LIVE
// transports whose credential in force is the shared fleet key.
//
// LOCK ORDER (no nesting, by construction): the inputs are snapshotted under
// one lock each and every lock is RELEASED before the next is taken. This read
// therefore cannot participate in a conns↔registry or ledger↔registry cycle,
// which is the discipline pinCounts() states for its own walk.
//
// THE POPULATION IS THE CONN MAP, NOT THE REGISTRY (P31-120F/F5). The previous
// walk was over registry.ListAgents(), and a live socket whose row had been
// removed read 0: registry.Remove is the operator-delete path and the forwarded
// teardown path (refuseTeardownForwardedAgent) removes rows out from under a
// socket, so the counter could be asked about a transport that was serving and
// answer "nobody". A socket that is serving is in s.conns by construction, so
// walking it cannot lose a live transport. TestP3120F_LiveSocketWithoutRowIsCounted
// pins that by removing the row and requiring the count to stay 1.
func (s *Server) agentsOnLegacyKey() int64 {
	// 1. direct transports: the recorded class, under its own mutex.
	classes := map[string]string{}
	if s.legacyKeys != nil {
		s.legacyKeys.mu.RLock()
		for id, class := range s.legacyKeys.byAgent {
			classes[id] = class
		}
		s.legacyKeys.mu.RUnlock()
	}

	// 2. the live transports, and (for a relayed one) which relay carries it.
	lives := map[string]string{} // agent id -> relay id ("" for a direct socket)
	s.mu.RLock()
	for id, conn := range s.conns {
		if vc, ok := conn.(*virtualConn); ok && vc.session != nil {
			lives[id] = vc.session.relayID
			continue
		}
		lives[id] = ""
	}
	s.mu.RUnlock()

	// 3. each relay's credential scope, from its persisted identity record.
	scopes := map[string]string{}
	s.relayIdentityMu.Lock()
	for _, relayID := range lives {
		if relayID == "" {
			continue
		}
		if rec := s.relayIdentities[relayID]; rec != nil {
			scopes[relayID] = rec.TokenFPScope
		}
	}
	s.relayIdentityMu.Unlock()

	// 4. the sum over live transports: the transport is the population, these
	// are its facts.
	var n int64
	for id, relayID := range lives {
		if relayID != "" {
			if scopes[relayID] == CredentialScopeShared {
				n++
			}
			continue
		}
		if classes[id] == CredScopeFleetShared {
			n++
		}
	}
	return n
}
