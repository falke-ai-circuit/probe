package server

// P31-120F — the guards the P31-120R review measured as surviving their own
// deletion, one cell each, plus the asymmetry cell F1 was filed for.
//
// The review's finding (F2) was that five guards in the derivation and one
// registration seat could be deleted or weakened with the whole five-cell
// suite still green: a live guard no cell defends is the P31-25A defect class.
// The cells below are each built to red on a WEAKENING of the guard they name,
// not merely on deletion of the branch that contains it — the mutation applied
// to prove each one is stated in the artefact, and each was run.
//
//	F1/A1  relayed agent on a ROLLOVER EXTRA counts 1  (legacy_key.go:103-107 +
//	       relay_identity.go adopt branch — one value, one class)
//	G1     direct agent on the same extra counts 1      (the extras branch)
//	G2     relayed agent behind a PER-NODE relay counts 0 (legacy_key.go:213)
//	G3/G4  an unattributable credential counts 0         (legacy_key.go:120/218)
//	G5     a forwarded (dual-registered) arrival counts 1 (server_ws.go:563)
//	F5     a live socket whose registry row is gone counts 1 (the conn-map walk)

import (
	"encoding/json"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3120fWaitRelayed polls the registry for the composed relayed agent id.
func p3120fWaitRelayed(t *testing.T, srv *Server, wantID string) {
	t.Helper()
	p2104Wait(t, "the relayed registration "+wantID, func() bool {
		return p2104RegistryHas(srv, wantID)
	})
}

// p3120fScope reads the relay's recorded credential scope.
func p3120fScope(srv *Server, link string) string {
	srv.relayIdentityMu.Lock()
	defer srv.relayIdentityMu.Unlock()
	if rec := srv.relayIdentities[link]; rec != nil {
		return rec.TokenFPScope
	}
	return ""
}

// ---------------------------------------------------------------------------
// G1 — a DIRECT agent admitted on a rollover extra is on the fleet key.
// ---------------------------------------------------------------------------

func TestP3120F_DirectAgentOnRolloverExtraIsCounted(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// The documented rollover path: a new primary plus the old fleet token as
	// an extra, so an agent that has not been reconfigured keeps working.
	srv.SetExtraTokens([]string{"old-fleet-token"})

	conn := p3120Dial(t, ts, "p3120f-extra-direct", "old-fleet-token")
	defer conn.Close()
	p3120WaitRegistered(t, srv, "p3120f-extra-direct")
	p3120WaitClass(t, srv, "p3120f-extra-direct", CredScopeFleetShared)

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("G1: agents_on_legacy_key = %d with a direct agent live on a rollover EXTRA, want 1 — the extras half of \"fleet-shared\" is not counted", got)
	}
}

// ---------------------------------------------------------------------------
// F1/A1 — the same extra, presented by a RELAY, must count. At acb01e7 the
// relay record said per-node for this value while the direct path said
// fleet-shared, so this cell read 0 while the cell above read 1.
// ---------------------------------------------------------------------------

func TestP3120F_RelayedAgentOnRolloverExtraIsCounted(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	// SetExtraTokens appends the primary token too, so the extra below is
	// exactly what an un-reconfigured relay presents during a rollover.
	srv.SetExtraTokens([]string{"old-fleet-token"})

	const link, bare = "p3120f-extra-relay", "p3120f-extra-relayed"
	wantID := "relay/" + link + "/" + bare

	conn := p2104RelayRegistrationCred(t, ts, 0x71, map[string]interface{}{
		"type": "relay_register", "relay_id": link,
	}, "old-fleet-token")
	defer conn.Close()

	// The relay record is the counter's input for a relayed agent: it must be
	// the SAME class the direct transport assigns to this same value.
	if scope := p3120fScope(srv, link); scope != CredentialScopeShared {
		t.Fatalf("F1: relay %s scope = %q for a rollover extra, want %q — one credential, two classes (direct says fleet-shared)", link, scope, CredentialScopeShared)
	}

	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": 1, "relay_id": link})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x71, 0, open)); err != nil {
		t.Fatalf("channel_open: %v", err)
	}
	info, _ := json.Marshal(protocol.AgentInfo{Name: bare, Version: "v-test", OS: "linux", Arch: "amd64"})
	reg, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x71, 1, reg)); err != nil {
		t.Fatalf("relayed agent_info: %v", err)
	}
	p3120fWaitRelayed(t, srv, wantID)

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("A1: agents_on_legacy_key = %d with a relayed agent live on a rollover EXTRA, want 1 — a live agent on the fleet key reads zero, the direction that licenses decommission", got)
	}
	if httpVal := p3120SecNum(t, srv); httpVal != 1 {
		t.Fatalf("A1: HTTP sec.agents_on_legacy_key = %d for the relayed-on-extra agent, want 1", httpVal)
	}
}

// ---------------------------------------------------------------------------
// G2 — the relayed scope CONJUNCT: a relay on a PER-NODE credential is not the
// fleet key, so an agent behind it must not be counted. Weakening
// `scopes[relayID] == CredentialScopeShared` to a non-empty test turns this
// cell red; deleting only the conjunct's right-hand side does too.
// ---------------------------------------------------------------------------

func TestP3120F_RelayedAgentOnPerNodeRelayIsNotCounted(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const link, bare, perNode = "p3120f-pn-relay", "p3120f-pn-relayed", "p3120f-per-node-secret"

	// Adopt the per-node record first: isValidRelayCredential reads
	// s.relaySecrets at the handshake gate, so this is also the production
	// order (a node's own credential is known before it reconnects).
	if _, err := srv.bindRelayIdentity(link, perNode, ""); err != nil {
		t.Fatalf("adopt per-node relay %s: %v", link, err)
	}
	if scope := p3120fScope(srv, link); scope != CredentialScopePerNode {
		t.Fatalf("PRECONDITION: relay %s scope = %q, want %q (it presented its own credential)", link, scope, CredentialScopePerNode)
	}

	conn := p2104RelayRegistrationCred(t, ts, 0x72, map[string]interface{}{
		"type": "relay_register", "relay_id": link,
	}, perNode)
	defer conn.Close()

	open, _ := json.Marshal(map[string]interface{}{"type": "channel_open", "channel_id": 1, "relay_id": link})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x72, 0, open)); err != nil {
		t.Fatalf("channel_open: %v", err)
	}
	info, _ := json.Marshal(protocol.AgentInfo{Name: bare, Version: "v-test", OS: "linux", Arch: "amd64"})
	reg, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x72, 1, reg)); err != nil {
		t.Fatalf("relayed agent_info: %v", err)
	}
	p3120fWaitRelayed(t, srv, "relay/"+link+"/"+bare)

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 0 {
		t.Fatalf("G2: agents_on_legacy_key = %d with one agent behind a PER-NODE relay, want 0 — the scope conjunct is not enforced", got)
	}
}

// ---------------------------------------------------------------------------
// G3/G4 — a credential the classifier cannot attribute to either class. The
// tokenless auth-off server is the live state that yields CredScopeOther: the
// socket is admitted (auth is deliberately off) and presents a value that is
// neither the fleet key nor a per-agent token, so "unknown therefore innocent"
// would count an agent nobody can name.
// ---------------------------------------------------------------------------

func TestP3120F_UnattributableCredentialIsNotCounted(t *testing.T) {
	srv, ts, buf, cleanup := p3125aTokenless(t, false, false)
	defer cleanup()
	_ = buf

	conn := p3120Dial(t, ts, "p3120f-other", "some-value-nobody-minted")
	defer conn.Close()
	p3120WaitRegistered(t, srv, "p3120f-other")

	// The class is the guard's own output, asserted directly: this is the cell
	// that reds if CredScopeOther is reported as fleet-shared (G4) or if an
	// unrecorded/other class is summed as legacy (G3).
	p3120WaitClass(t, srv, "p3120f-other", CredScopeOther)
	if got := srv.SecCounters().AgentsOnLegacyKey; got != 0 {
		t.Fatalf("G3/G4: agents_on_legacy_key = %d with one live agent on an UNATTRIBUTABLE credential, want 0 — an unknown class was counted as the legacy key", got)
	}
	if httpVal := p3120SecNum(t, srv); httpVal != 0 {
		t.Fatalf("G3/G4: HTTP sec.agents_on_legacy_key = %d, want 0", httpVal)
	}
}

// ---------------------------------------------------------------------------
// G5 — the FORWARDED arrival seat (server_ws.go, the link != nil branch). A
// dual-registered agent is a live direct transport this server serves, so it
// belongs in the counter; the seat that records it sits in a branch that
// returns before the ordinary registration block, so it has no second writer.
// ---------------------------------------------------------------------------

func TestP3120F_ForwardedArrivalSeatIsCounted(t *testing.T) {
	up, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer downCleanup()

	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("relay-ds")
	down.SetForwardPolicy("p3120f-fwd", PolicyRelay)

	conn := p3120Dial(t, downTS, "p3120f-fwd", "test-token")
	defer conn.Close()

	// The prefix is installed by ForwardAgent BEFORE the local conns write, so
	// waiting on it is waiting on the forwarded branch having been taken.
	p2104Wait(t, "upstream registration", func() bool {
		return p2104RegistryHas(up, "relay/relay-ds/p3120f-fwd")
	})
	p3120WaitCounter(t, down, 1, "a forwarded agent on the fleet key is a live local transport")

	if class := down.agentCredentialClass("p3120f-fwd"); class != CredScopeFleetShared {
		t.Fatalf("G5: recorded class for the forwarded arrival = %q, want %q — the forwarded-arrival seat did not record it", class, CredScopeFleetShared)
	}
}

// ---------------------------------------------------------------------------
// F5 — the walk is over LIVE TRANSPORTS, not registry rows. Remove the row
// under a serving socket and the counter must still say 1; the previous walk
// (ListAgents) said 0 for exactly this state.
// ---------------------------------------------------------------------------

func TestP3120F_LiveSocketWithoutRowIsCounted(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const id = "p3120f-rowless"
	conn := p3120Dial(t, ts, id, "test-token")
	defer conn.Close()
	p3120WaitRegistered(t, srv, id)
	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("PRECONDITION: agents_on_legacy_key = %d before the row removal, want 1", got)
	}

	// The row-removal path (registry.Remove is the operator delete and the
	// forwarded-teardown removal). The socket is untouched and keeps serving.
	if !srv.registry.Remove(id) {
		t.Fatalf("PRECONDITION: registry.Remove(%s) reported no row", id)
	}
	srv.mu.RLock()
	_, live := srv.conns[id]
	srv.mu.RUnlock()
	if !live {
		t.Fatalf("PRECONDITION: %s is no longer in the conn map — this cell is only meaningful for a serving socket", id)
	}

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("F5: agents_on_legacy_key = %d for a LIVE socket whose registry row was removed, want 1 — the walk is over rows, so a serving transport can read zero", got)
	}
}
