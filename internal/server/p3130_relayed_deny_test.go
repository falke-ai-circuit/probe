package server

// P31-30 — F3 on main: a revoked agent arriving THROUGH A RELAY is refused.
//
// The defect, measured at 198fd0b (main, v1.20.5): IsAgentRevoked has exactly
// one production call site (server_ws.go, the direct arrival path). Neither
// relay admission point consults the deny list, so a revoked agent reconnects
// through any relay and registers. A raw check at the relay path could never
// have fired anyway — the deny list holds BARE names while the relay composes
// relay/<relayID>/<name>, so IsAgentRevoked("relay/r1/victim") answers false
// forever.
//
// Two admission points, both covered here:
//   - relay_ws.go site 1: a channel's first frame (agent_info) — the ordinary
//     arrival. Composed id, canonicalised to the bare name.
//   - relay_ws.go site 2: processAgentMessage's agent_info branch — a channel
//     that already carries an id and re-registers. P31-109: on the merged tree
//     the question is denyDecision(channelPrincipal, claimedName) — the id the
//     server assigned, plus the bare name the frame claims — so BOTH spellings
//     main's raw pair covered are still asked, through the branch's predicate.
//
// TestP3130_RelayedRevokedAgentRefused is the ACCEPTANCE cell: RED at 198fd0b
// (the relayed agent registers) and GREEN after the port (refused by name,
// never live).

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3130Deny installs a deny-list entry and proves the set holds it, so the test
// cannot pass by measuring an empty list.
func p3130Deny(t *testing.T, srv *Server, bare string) {
	t.Helper()
	if err := srv.revokedAgents.Revoke(bare); err != nil {
		t.Fatalf("seed deny list with %q: %v", bare, err)
	}
	if !srv.IsAgentRevoked(bare) {
		t.Fatalf("deny list does not hold %q after Revoke — the test would prove nothing", bare)
	}
}

// p3130RelayRegistration opens a relay socket under relayID.
func p3130RelayRegistration(t *testing.T, ts *httptest.Server, magic byte, relayID string) *websocket.Conn {
	t.Helper()
	return p2104RelayRegistration(t, ts, magic, map[string]interface{}{
		"type": "relay_register", "relay_id": relayID,
	})
}

// p3130OpenChannel opens one relay channel and sends an agent_info registration
// on it, exactly as internal/relay.pipeAgentToServer does.
func p3130OpenChannel(t *testing.T, conn *websocket.Conn, magic byte, chanID uint32, relayID, name string) {
	t.Helper()
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": relayID,
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open)); err != nil {
		t.Fatalf("send channel_open %d: %v", chanID, err)
	}
	p3130SendAgentInfo(t, conn, magic, chanID, name)
}

// p3130SendAgentInfo sends an agent_info envelope on an existing channel.
func p3130SendAgentInfo(t *testing.T, conn *websocket.Conn, magic byte, chanID uint32, name string) {
	t.Helper()
	info, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, chanID, env)); err != nil {
		t.Fatalf("send agent_info %q: %v", name, err)
	}
}

// p3130Site2Acted reports whether site 2 has FINISHED deciding about the second
// envelope — in either direction — so a cell reads a settled outcome instead of
// racing a clock.
//
// One predicate over both outcomes, because a poll that could only see the
// admitting branch would misreport under M2. Site 2 either refines the row's
// Name to the claimed value (admitted) or tears the channel down (refused: row
// inactive, session and conns entry gone) — neither state is reachable before
// site 2 runs, both are observable within one poll interval.
//
// M3 is the honest exception: a silent no-op writes nothing, so no predicate can
// observe it finish. That arm polls its full deadline and then reports the
// swallowed admission — the correct red, reached the slow way.
func p3130Site2Acted(srv *Server, composed, claimed string) bool {
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID != composed {
			continue
		}
		if rec.Name == claimed || rec.Status != "active" {
			return true
		}
	}
	// The row is untouched but the channel is already gone: the teardown ran
	// ahead of the registry write it would have accompanied.
	srv.mu.RLock()
	vc, isVirtual := srv.conns[composed].(*virtualConn)
	srv.mu.RUnlock()
	return !isVirtual || vc.agentID == ""
}

// ---------------------------------------------------------------------------
// (a) the canonicaliser
// ---------------------------------------------------------------------------

// TestP3130_CanonicalAgentID pins the shapes the resolver must tell apart,
// including the nested relay id that a naive split on '/' gets wrong and the
// three shapes it must refuse to answer for.
func TestP3130_CanonicalAgentID(t *testing.T) {
	cases := []struct {
		name    string
		id      string
		relayID string
		want    string
		wantOK  bool
	}{
		{"relayed form", "relay/fwd-server-7b2fadc8c3ca/nest-proof", "fwd-server-7b2fadc8c3ca", "nest-proof", true},
		{"direct form unchanged", "vegas-c2022", "", "vegas-c2022", true},
		{"nested relay id keeps its slashes", "relay/outer/relay/inner/agent-1", "outer/relay/inner", "agent-1", true},
		{"nested relay id, name that looks like a hop", "relay/outer/relay/inner/relay/x", "outer/relay/inner", "relay/x", true},
		{"other link's namespace", "relay/other-link/nest-proof", "fwd-server-7b2fadc8c3ca", "", false},
		{"inner half of a nested link is not the prefix", "relay/outer/relay/inner/agent-1", "inner", "", false},
		{"empty name after prefix", "relay/link-1/", "link-1", "", false},
		{"bare id under a relay context", "nest-proof", "link-1", "", false},
		{"empty id", "", "", "", false},
		{"empty id under a relay context", "", "link-1", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := canonicalAgentID(tc.id, tc.relayID)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("canonicalAgentID(%q, %q) = (%q, %v), want (%q, %v)",
					tc.id, tc.relayID, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// TestP3130_DeniedFailsClosed proves an id the resolver cannot name is answered
// as DENIED, not admitted: without a name there is no proof the peer is not the
// revoked agent.
func TestP3130_DeniedFailsClosed(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	if bare, denied := srv.relayedAgentDenied("relay/link-1/a1", "link-1"); denied || bare != "a1" {
		t.Fatalf("listed-free agent: (%q, %v), want (a1, false)", bare, denied)
	}
	if bare, denied := srv.relayedAgentDenied("a1", "link-1"); !denied || bare != "" {
		t.Fatalf("uncanonicalisable id: (%q, %v), want (\"\", true) — fail closed", bare, denied)
	}
	if _, denied := srv.relayedAgentDenied("", ""); !denied {
		t.Fatal("empty id admitted — an identity check that cannot name the peer must refuse")
	}

	// The composed spelling is consulted too, so an operator who revoked one
	// relayed instance denies exactly that instance.
	p3130Deny(t, srv, "relay/link-1/a2")
	if _, denied := srv.relayedAgentDenied("relay/link-1/a2", "link-1"); !denied {
		t.Fatal("revocation of the composed id was not honoured")
	}
}

// ---------------------------------------------------------------------------
// (b) ACCEPTANCE: site 1 — a relayed agent whose BARE name is denied
// ---------------------------------------------------------------------------

func TestP3130_RelayedRevokedAgentRefused(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "fwd-server-7b2fadc8c3ca"
		bare    = "nest-proof"
	)
	p3130Deny(t, srv, bare)

	conn := p3130RelayRegistration(t, ts, 0x51, relayID)
	defer conn.Close()
	p3130OpenChannel(t, conn, 0x51, 3, relayID, bare)

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("refusal code = %v, want %s", ctrl["code"], RefusalAgentRevoked)
	}
	if got, _ := ctrl["channel_id"].(float64); uint32(got) != 3 {
		t.Fatalf("refusal channel_id = %v, want 3 (the refused channel, not the link)", ctrl["channel_id"])
	}
	reason, _ := ctrl["reason"].(string)
	if !strings.Contains(reason, bare) {
		t.Fatalf("refusal reason %q does not name the matched bare name %q", reason, bare)
	}
	composed := "relay/" + relayID + "/" + bare
	if !strings.Contains(reason, composed) {
		t.Fatalf("refusal reason %q does not name the relayed id %q", reason, composed)
	}

	// Never live: no registry row for either spelling, and no session created.
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("revoked agent registered as %q — the channel became live", composed)
	}
	if p2104RegistryHas(srv, bare) {
		t.Fatalf("revoked agent registered as bare %q", bare)
	}
}

// TestP3130_NestedRelayIDDenied is acceptance item 5: a nested relay id
// ("outer/relay/inner") canonicalises by prefix, not by splitting on '/', so
// the deny check still fires.
func TestP3130_NestedRelayIDDenied(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "outer/relay/inner"
		bare    = "victim"
	)
	p3130Deny(t, srv, bare)

	conn := p3130RelayRegistration(t, ts, 0x52, relayID)
	defer conn.Close()
	p3130OpenChannel(t, conn, 0x52, 4, relayID, bare)

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("nested relay: refusal code = %v, want %s", ctrl["code"], RefusalAgentRevoked)
	}
	composed := "relay/" + relayID + "/" + bare
	reason, _ := ctrl["reason"].(string)
	if !strings.Contains(reason, composed) {
		t.Fatalf("refusal reason %q does not name the nested relayed id %q", reason, composed)
	}
	if p2104RegistryHas(srv, composed) {
		t.Fatalf("revoked agent registered under nested id %q", composed)
	}
}

// TestP3130_SecondAdmissionPointDenied covers the SECOND registration site:
// a channel that already carries an id, then sends agent_info again for a name
// that is on the deny list. A fix at site 1 alone leaves this open.
func TestP3130_SecondAdmissionPointDenied(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "fwd-server-site2"
		first   = "innocent-agent"
		bare    = "late-victim"
	)
	conn := p3130RelayRegistration(t, ts, 0x53, relayID)
	defer conn.Close()
	p3130OpenChannel(t, conn, 0x53, 5, relayID, first)

	// Wait until the first registration is live, so the channel really does
	// carry an id when the second agent_info arrives.
	p2104Wait(t, "first relayed registration", func() bool {
		return p2104RegistryHas(srv, "relay/"+relayID+"/"+first)
	})

	// Revoke AFTER admission, then re-register on the same channel.
	p3130Deny(t, srv, bare)
	p3130SendAgentInfo(t, conn, 0x53, 5, bare)

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("site 2: refusal code = %v, want %s", ctrl["code"], RefusalAgentRevoked)
	}
	if p2104RegistryHas(srv, bare) {
		t.Fatalf("revoked agent registered at site 2 as bare %q", bare)
	}
}

// ---------------------------------------------------------------------------
// (c) negatives — the fix must not over-block
// ---------------------------------------------------------------------------

// TestP3130_UnrevokedRelayedAgentAdmitted keeps the fix honest: a relayed agent
// that is NOT on the deny list still registers, under its composed id.
func TestP3130_UnrevokedRelayedAgentAdmitted(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "fwd-server-clean"
		bare    = "clean-agent"
	)
	p3130Deny(t, srv, "somebody-else")

	conn := p3130RelayRegistration(t, ts, 0x54, relayID)
	defer conn.Close()
	p3130OpenChannel(t, conn, 0x54, 6, relayID, bare)

	p2104Wait(t, "unrevoked relayed registration", func() bool {
		return p2104RegistryHas(srv, "relay/"+relayID+"/"+bare)
	})
}

// TestP3130_SecondSiteAdmitsUnrevoked pins the same negative at site 2, so the
// "the deny check does not over-block a re-registration" reasoning is measured
// rather than asserted.
//
// P31-109 (merge of main 9d3b4a4) — POLARITY AMENDED, and the reason is a
// measured collision rather than a convenience.
//
// As main wrote this cell it asserted p2104RegistryHas(srv, "agent-b"): that a
// second agent_info on a live channel registers a row under the BARE name the
// envelope claims. On this branch that assertion is the DEFECT, not the
// contract — P31-23A removed mint-from-payload and
// TestP3123A_SecondAdmissionSiteCannotMintFromPayload fails the build if a
// later envelope creates a row under info.Name. The two cells cannot both hold:
// one requires the row, the other requires its absence, on the same path.
//
// Measured at a0e2d80 (this branch, BEFORE this merge existed). The recipe is
// NOT "drop main's test file in" — that does not compile: the file calls
// srv.relayedAgentDenied, which a0e2d80 does not define (relay_deny.go arrives
// only with this merge), and dropping main's
// relay_deny.go instead collides (RefusalAgentRevoked redeclared). What was
// actually run is main's p3130_relayed_deny_test.go verbatim plus
// relayedAgentDenied stubbed verbatim from 9d3b4a4, and nothing else:
//
//	go test ./internal/server/ -run TestP3130_SecondSiteAdmitsUnrevoked -count=1
//	--- FAIL: TestP3130_SecondSiteAdmitsUnrevoked (3.07s)
//	    p3130_relayed_deny_test.go:292: timed out waiting for site 2 admission of an unrevoked agent
//
// That address is a dated observation, not the key: in 9d3b4a4's 341-line copy of
// the file it is the `p2104Wait(t, "site 2 admission of an unrevoked agent", ...)`
// call — the only wait carrying that message — so anchor on the message if the
// numbers have moved.
//
// So the cell was already red here, for the branch's own reasons. It is not a
// regression this merge introduced, and restoring its original assertion would
// mean reverting P31-23A.
//
// What the negative control still has to prove is kept: an unrevoked
// re-registration is ADMITTED, not refused. On this branch "admitted" means the
// channel's own row survives and is refined — the principal is never replaced by
// the payload — and no row appears under the claimed bare name.
func TestP3130_SecondSiteAdmitsUnrevoked(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "fwd-server-clean2"
		first   = "agent-a"
		second  = "agent-b"
	)
	conn := p3130RelayRegistration(t, ts, 0x55, relayID)
	defer conn.Close()
	p3130OpenChannel(t, conn, 0x55, 7, relayID, first)
	composed := "relay/" + relayID + "/" + first
	p2104Wait(t, "first registration", func() bool {
		return p2104RegistryHas(srv, composed)
	})

	p3130SendAgentInfo(t, conn, 0x55, 7, second)

	// P31-112 — THE POSITIVE ARM READS STATE THAT CAN ONLY EXIST IF SITE 2
	// ADMITTED.
	//
	// The arm this replaces was `p2104RegistryHas(srv, composed)`, and it was a
	// tautology: p2104RegistryHas (p2104_forwardpolicy_test.go:53-60) tests row
	// EXISTENCE only, and Unregister (registry.go:306-315) never deletes a row —
	// it flips Status to "inactive". Site 1 registered the row BEFORE site 2 was
	// ever asked, so the row was present no matter what site 2 did. Measured
	// with two mutants at the real call site (relay_ws.go:2144 of this tree):
	//
	//	M2 — site 2 refuses EVERY agent_info (`if s.denyDecision(...)` -> `if true`):
	//	     the channel is released, status flips to "inactive", the session and
	//	     the conns entry are gone ... and the cell still PASSED.
	//	M3 — site-2 admission reduced to a silent no-op: admission swallowed ...
	//	     and the cell still PASSED.
	//
	// A control that cannot fail certifies the exact defect class this site
	// exists to catch, so the arm now reads the four facts admission produces
	// and over-block destroys:
	//
	//	status == "active"  — Unregister's flip is observed (M2 red);
	//	sess != nil         — RemoveSession's delete is observed (M2 red);
	//	the conns entry is this channel's live virtualConn — release and
	//	                     teardown delete it (M2 red);
	//	name == second      — the re-registration REFINED the row's Name, which
	//	                     is the only trace a silent no-op leaves missing (M3
	//	                     red). Site 1 registered it as `first`; only the
	//	                     second admission can write `second`.
	//
	// P31-112b — THE SAMPLE POINT IS THE DECISION, NOT A CLOCK. This read used
	// to sit behind `time.Sleep(300 * time.Millisecond)`, and once the arm above
	// actually read mutable state that fixed window became a false-red
	// generator: under full-package load (774 cells, ~820 s) the far-side
	// goroutine had not reached processAgentMessage at t+300 ms, and a green
	// tree reported "site-2 admission swallowed". Poll until the decision is
	// observable in EITHER direction, then assert — a sleep long enough for one
	// machine's idle run is a race on the next machine's loaded one.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !p3130Site2Acted(srv, composed, second) {
		time.Sleep(20 * time.Millisecond)
	}
	var status, name string
	found := false
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == composed {
			found, status, name = true, rec.Status, rec.Name
		}
	}
	sess := srv.sessions.GetSession(composed)
	// conns is guarded by srv.mu (server.go:48); read it the way the admission
	// path writes it rather than touching the map bare. P28-16's shape: a
	// virtualConn entry whose agentID is set is a channel this lane terminated
	// and admitted — an empty agentID means the channel never registered.
	srv.mu.RLock()
	vc, isVirtual := srv.conns[composed].(*virtualConn)
	srv.mu.RUnlock()
	live := isVirtual && vc.agentID != ""

	if !found || status != "active" || sess == nil || !live {
		t.Fatalf("unrevoked re-registration NOT admitted: found=%v status=%q session=%v live=%v", found, status, sess != nil, live)
	}
	if name != second {
		t.Fatalf("site-2 admission swallowed: record still names %q, frame claimed %q", name, second)
	}
	if p2104RegistryHas(srv, second) {
		t.Fatalf("a later envelope minted the id %q — P31-23A regressed: identity came from the payload", second)
	}
}

// TestP3130_RefusalArrivesBeforeAnyFrame proves the refusal is a typed control
// frame on the link, not a silent drop: the peer is told, by code, on the
// channel it opened.
func TestP3130_RefusalArrivesBeforeAnyFrame(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "fwd-server-typed"
		bare    = "typed-victim"
	)
	p3130Deny(t, srv, bare)

	conn := p3130RelayRegistration(t, ts, 0x56, relayID)
	defer conn.Close()
	p3130OpenChannel(t, conn, 0x56, 8, relayID, bare)

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	var refusal map[string]interface{}
	for i := 0; i < 4; i++ {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("no typed refusal arrived: %v", err)
		}
		_, chanID, payload, perr := parseRelayFrame(data)
		if perr != nil || chanID != 0 {
			continue
		}
		var ctrl map[string]interface{}
		if json.Unmarshal(payload, &ctrl) != nil {
			continue
		}
		if ctrl["type"] == "forward_refused" {
			refusal = ctrl
			break
		}
	}
	if refusal == nil {
		t.Fatal("no forward_refused control frame arrived — the peer was dropped silently")
	}
	if refusal["code"] != RefusalAgentRevoked {
		t.Fatalf("typed code = %v, want %s", refusal["code"], RefusalAgentRevoked)
	}
}
