package server

// P31-125 — A SEALED RELAYED ARRIVAL IS DENY-CHECKED BY ITS NAME, NOT REFUSED
// FOR BEING UNREADABLE BY A HOP THAT CAN ACTUALLY READ IT.
//
// MEASURED DEFECT (canary, v1.20.9 image, both sides --e2e=true): with a deny
// list holding ONE unrelated id, every sealed relayed client was refused
// FORWARD_AGENT_REVOKED, while v1.20.6 admitted the same client in the same
// posture. ADMISSION POINT 1 refused on "this hop cannot name the peer" — a
// claim about the hop's own keyless parse (readRelayedFrame) that is FALSE of
// the server: the endpoint dispatch below it opens exactly these frames with
// the fleet key as the v0 floor and recovers the name registration composes.
//
// THE FIX: the open runs first, once, and the deny question is asked with the
// name the frame yields — s.denyDecision(composed, name), the one deny
// authority. The blind refusal survives only where it is honest: an arrival
// whose open yields no name.
//
// THE CELLS, each named with the shape it must red:
//
//	A  TestP3125_SealedRelayedRegistersWithNoDenyList          (unchanged)
//	B  TestP3125_SealedRelayedRegistersDespiteForeignDenyEntry THE CANARY CELL
//	C  TestP3125_SealedRelayedRefusedWhenItsOwnNameIsDenied    the deny list is not bypassed
//	D  TestP3125_PlaintextRelayedStillRefusedE2EKeyRequired    E2E_KEY_REQUIRED untouched
//	E  TestP3125_SealedRelayedStillRefusedBlindWithNoKey       the honest fail-closed case
//	F  direct sealed client revoked — measured by the shipped cell
//	   TestP31122_DirectRevokedAgentToldUnderE2E, run beside these (P31-122).
//
// ONE FRAME, ONE OPEN has NO structural witness in C or E: C refuses BEFORE the
// endpoint arm is reached, so a second open cannot occur inside it and its
// greenness says nothing about the open count. The measured witnesses are
// P31-126's cells — TestP3126_CleanPeerKeepsItsRecordAndItsFrames and
// TestP3126_CleanPeerAdmittedUnderRequire both RED when a second open is
// re-inserted at the endpoint arm (mutant M5) — and
// TestP3180_NamelessDoorDropsRecord, red on the same double open: the channel's
// L3 ledger commits on a successful open, so re-opening the same payload faults
// the channel. B remains the behavioural witness that the opened frame is the
// one admitted.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

const (
	p3125RelayID = "p3125-r1"
	p3125Name    = "p3125-innocent"
	p3125Foreign = "p3125-someone-else"
	p3125ChanID  = uint32(125)
)

// p3125SealedAgentInfo is the first frame a sealed client sends: an agent_info
// envelope sealed under the FLEET key, which is the key this server holds for a
// peer that negotiated nothing (the v0 floor). `token` is the credential the
// bytes are sealed with — "test-token" is the rig's fleet key, and any other
// value is the E cell's genuinely unreadable frame.
func p3125SealedAgentInfo(t *testing.T, token, name string) []byte {
	t.Helper()
	info, err := json.Marshal(protocol.AgentInfo{
		Name: name, Version: "1.20.9", OS: "linux", Arch: "amd64", Mode: "outbound",
	})
	if err != nil {
		t.Fatalf("marshal agent_info: %v", err)
	}
	env, err := json.Marshal(protocol.Envelope{ID: "p3125-reg", Type: "agent_info", Result: info})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	sealed, err := crypto.NewManager(token, true).Encrypt(env)
	if err != nil {
		t.Fatalf("seal agent_info under %q: %v", token, err)
	}
	if json.Valid(sealed) {
		t.Fatalf("sealed payload is valid JSON — this cell would not prove the hop must open it")
	}
	return sealed
}

// p3125Rig boots the E2E-active server with AgentSec dual and, when `deny` is
// non-empty, that bare name on the deny list.
func p3125Rig(t *testing.T, deny string) (*Server, string) {
	t.Helper()
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if deny != "" {
		p3120Deny(t, srv, deny)
		if !srv.revocationsInForce() {
			t.Fatalf("FIXTURE: a deny entry was seeded but no revocation is in force — the arm under test cannot fire")
		}
	}
	return srv, wsURL
}

// p3125SendRegistration opens one channel and sends one sealed fleet-key
// registration on it.
func p3125SendRegistration(t *testing.T, conn *websocket.Conn, srv *Server, payload []byte) {
	t.Helper()
	p3164OpenChannel(t, conn, srv, p3125RelayID, p3125ChanID)
	p3164Send(t, conn, p3125ChanID, payload)
}

// p3125WaitRegistered waits for the composed row this admission builds.
func p3125WaitRegistered(t *testing.T, srv *Server, composed string) bool {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if p2104RegistryHas(srv, composed) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// p3125NoRefusal reads the relay socket for a short window and reports the
// first forward_refused code it sees ("" when none arrives). It is the negative
// probe for the cells that must NOT be refused.
func p3125NoRefusal(conn *websocket.Conn, d time.Duration) string {
	code, _ := p3180AwaitRefusal(conn, d)
	return code
}

// ---------------------------------------------------------------------------
// A — no deny list: the posture that already worked must keep working.
// ---------------------------------------------------------------------------

func TestP3125_SealedRelayedRegistersWithNoDenyList(t *testing.T) {
	srv, wsURL := p3125Rig(t, "")
	conn := p3164DialRelay(t, wsURL, p3125RelayID, srv)
	composed := relayedL3ID(p3125RelayID, p3125Name)

	p3125SendRegistration(t, conn, srv, p3125SealedAgentInfo(t, "test-token", p3125Name))

	registered := p3125WaitRegistered(t, srv, composed)
	t.Logf("A: denyList=none | registered=%v id=%q", registered, composed)
	if !registered {
		t.Fatalf("A REGRESSED: a sealed relayed client did not register with NO deny list in force")
	}
}

// ---------------------------------------------------------------------------
// B — THE CANARY CELL: a deny list naming ANOTHER agent must not refuse this one.
// ---------------------------------------------------------------------------

func TestP3125_SealedRelayedRegistersDespiteForeignDenyEntry(t *testing.T) {
	srv, wsURL := p3125Rig(t, p3125Foreign)
	conn := p3164DialRelay(t, wsURL, p3125RelayID, srv)
	composed := relayedL3ID(p3125RelayID, p3125Name)

	p3125SendRegistration(t, conn, srv, p3125SealedAgentInfo(t, "test-token", p3125Name))

	// Read FIRST, before the registration can be consumed: a refusal is the
	// defect's shape and it arrives as a control frame on channel 0.
	code := p3125NoRefusal(conn, 400*time.Millisecond)
	registered := p3125WaitRegistered(t, srv, composed)
	t.Logf("B: denyList=[%q] | refusalCode=%q registered=%v id=%q", p3125Foreign, code, registered, composed)

	if code == RefusalAgentRevoked {
		t.Fatalf("CANARY DEFECT: a sealed relayed client was refused %s while the deny list named only %q — "+
			"admission refused on inability to peek at a frame this server can open", code, p3125Foreign)
	}
	if !registered {
		t.Fatalf("a sealed relayed client did not register while the deny list named only %q (refusalCode=%q)", p3125Foreign, code)
	}
	if !p3120AgentActive(srv, composed) {
		t.Errorf("the row exists but is not ACTIVE — the admission did not finish")
	}
}

// ---------------------------------------------------------------------------
// C — the deny list is not bypassed: its own target is still refused, by name.
// ---------------------------------------------------------------------------

func TestP3125_SealedRelayedRefusedWhenItsOwnNameIsDenied(t *testing.T) {
	srv, wsURL := p3125Rig(t, p3125Name)
	conn := p3164DialRelay(t, wsURL, p3125RelayID, srv)
	composed := relayedL3ID(p3125RelayID, p3125Name)

	p3125SendRegistration(t, conn, srv, p3125SealedAgentInfo(t, "test-token", p3125Name))

	code, reason := p3180AwaitRefusal(conn, 4*time.Second)
	t.Logf("C: denyList=[%q] | code=%q reason=%q", p3125Name, code, reason)

	if code != RefusalAgentRevoked {
		t.Fatalf("BYPASS: a denylisted sealed relayed client was answered %q, want %s", code, RefusalAgentRevoked)
	}
	// The reason must name the agent — the canary's complaint was a refusal
	// that named only the channel, so an operator could not tell a real
	// revocation from an unreadable frame.
	if !strings.Contains(reason, p3125Name) {
		t.Fatalf("the refusal does not name the agent it refused: %q", reason)
	}
	if strings.Contains(reason, "un-nameable arrival") {
		t.Fatalf("WRONG ARM: the refusal is the blind one, not the deny one — the name WAS readable: %q", reason)
	}
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("a registry row for %q exists after a revocation refusal", composed)
	}
	for _, row := range srv.registry.ListAgents() {
		if row.AgentID == blindChannelPrincipal(p3125RelayID, p3125ChanID) {
			t.Fatalf("%q was registered under the channel principal — the refused channel became addressable",
				blindChannelPrincipal(p3125RelayID, p3125ChanID))
		}
	}
}

// ---------------------------------------------------------------------------
// D — E2E_KEY_REQUIRED is untouched: a plaintext registration is still refused.
// ---------------------------------------------------------------------------

func TestP3125_PlaintextRelayedStillRefusedE2EKeyRequired(t *testing.T) {
	srv, wsURL := p3125Rig(t, p3125Foreign)
	conn := p3164DialRelay(t, wsURL, p3125RelayID, srv)

	info, _ := json.Marshal(protocol.AgentInfo{Name: p3125Name, Version: "1.20.9", OS: "linux", Arch: "amd64"})
	plain, _ := json.Marshal(protocol.Envelope{ID: "p3125-plain", Type: "agent_info", Result: info})
	p3125SendRegistration(t, conn, srv, plain)

	code, reason := p3180AwaitRefusal(conn, 4*time.Second)
	t.Logf("D: plaintext on E2E-active | code=%q reason=%q", code, reason)
	if code != "E2E_KEY_REQUIRED" {
		t.Fatalf("DOWNGRADE: a plaintext relayed registration was answered %q, want E2E_KEY_REQUIRED", code)
	}
	if p2104RegistryHas(srv, relayedL3ID(p3125RelayID, p3125Name)) {
		t.Fatalf("a plaintext registration registered while the E2E posture is active")
	}
}

// ---------------------------------------------------------------------------
// E — the honest fail-closed case: a frame this hop truly cannot open.
// ---------------------------------------------------------------------------

func TestP3125_SealedRelayedStillRefusedBlindWithNoKey(t *testing.T) {
	srv, wsURL := p3125Rig(t, p3125Foreign)
	conn := p3164DialRelay(t, wsURL, p3125RelayID, srv)

	// Sealed under a credential this server does not hold: no fleet key opens
	// it and no L3 record exists, so the open yields NO name. That is the case
	// the blind refusal exists for and this unit must not loosen.
	p3125SendRegistration(t, conn, srv, p3125SealedAgentInfo(t, "a-credential-this-hop-does-not-hold", p3125Name))

	code, reason := p3180AwaitRefusal(conn, 4*time.Second)
	t.Logf("E: sealed under a foreign key | code=%q reason=%q", code, reason)
	if code != RefusalAgentRevoked {
		t.Fatalf("LOOSENED: an unopenable sealed arrival was answered %q, want the blind refusal %s",
			code, RefusalAgentRevoked)
	}
	if !strings.Contains(reason, "un-nameable arrival") {
		t.Fatalf("WRONG ARM: expected the blind-admission reason for a frame this hop cannot open, got %q", reason)
	}
	if p2104RegistryHas(srv, relayedL3ID(p3125RelayID, p3125Name)) {
		t.Fatalf("an unopenable sealed frame registered an identity")
	}
}
