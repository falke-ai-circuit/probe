package server

// P31-10 — THE OPEN FRONT DOOR, measured rather than assumed.
//
// P31-10 arms a sealed handshake. That is worth exactly nothing if the socket
// the handshake runs on is reachable without a credential, so the unit's brief
// makes this a hard constraint: state the interaction with file:line, and if
// the handshake is reachable through the tokenless path, SAY SO.
//
// MEASURED AT THIS HEAD (the same two findings the brief names as B3/B4, still
// UNAPPLIED, re-read rather than quoted):
//
//	internal/server/server_token.go:120-122   `if s.token == "" { return true }`
//	                                          — a server started with no token
//	                                          admits EVERY Bearer value, including
//	                                          the empty one, and every upgrade.
//	internal/server/server_token.go:124,129,137
//	                                          `authHeader == "Bearer "+<token>` —
//	                                          a plain ==, not a constant-time
//	                                          compare (timing oracle on the token).
//
// The cells below pin the CONSEQUENCE for this unit's mechanism, on the only
// path where a sealed handshake can be reached: handleWebSocket
// (server_ws.go:157) calls isValidToken BEFORE the upgrade, and the sealed
// consumer runs after it. So:
//
//   - with a token configured, the handshake is NOT reachable without that
//     credential: the HTTP layer answers 401 and no socket exists to negotiate
//     on. That is the honest statement, and TestP3110_TokenlessServerSealsToo
//     (b) is the cell;
//   - with NO token configured, the server is an open door by B3 — and under
//     --agent-sec=dual a stranger can complete a sealed handshake on it. The
//     seal is real cryptography between two parties, but it is NOT an admission
//     decision: any anonymous peer that runs the frames is a peer. Cell (a)
//     measures that, so nobody can read this unit as having closed B3.
//
// The remedy is B3/B4's (refuse to boot a server with no token, constant-time
// compare), which the brief places OUT of scope. What this unit does about it
// is refuse to pretend: the posture is off by default, and the seal is
// explicitly not an admission gate (see p3110RevocationIsTheOnlyDeny below).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// p3110OpenDoorServer builds a tokenless server: the B3 configuration.
func p3110OpenDoorServer(t *testing.T) (*Server, *httptest.Server, func()) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", dir+"/servers.json")
	srv := NewServer("", "", "") // token == "" is the B3 condition
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	ts := httptest.NewServer(srv.mux)
	return srv, ts, func() {
		ts.Close()
		srv.registry.Stop()
	}
}

// TestP3110_TokenlessServerSealsToo is (a): under B3, a stranger with NO
// credential completes a sealed handshake. This is expected, documented, and
// NOT a regression this unit introduces — it is the front door B3 left open.
// The cell exists so the claim "a sealed handshake is reachable without a
// credential" is a measurement with a name, not a caveat in prose.
func TestP3110_TokenlessServerSealsToo(t *testing.T) {
	srv, ts, cleanup := p3110OpenDoorServer(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	peer := p3110NewPeer(t, "open-door", "srv-test")
	// A pin exists because an operator configured this agent. The PIN is what
	// still refuses a wrong key — but nothing refuses the ABSENCE of a
	// credential, which is B3's hole.
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin: %v", err)
	}

	// No Authorization header at all.
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatalf("dial with NO credential: %v — this cell expects B3's open door; if it now refuses, B3 has been applied and this cell (and the artefact's finding) must be updated, not deleted", err)
	}
	defer conn.Close()

	_, l3keys := p3110Handshake(t, conn, peer, peer.ident)
	// Registration follows the handshake, and the label describes a LIVE
	// session (AgentSecState requires the transport, by design). P31-65: the
	// registration is SEALED under the negotiated k_c2s — sending agent_info
	// here is still what makes this the full open-door measurement: a stranger
	// with no credential is not merely able to seal, it is able to REGISTER as
	// a sealed peer.
	p3110SendSealedInfo(t, conn, l3keys, peer.id)
	p2104Wait(t, "tokenless sealed registration", func() bool { return p2104RegistryHas(srv, peer.id) })
	if got := srv.AgentSecState(peer.id); got != AgentSecStateSealed {
		t.Fatalf("sec_state = %q on a tokenless server, want %q — the measurement this cell exists for did not reproduce", got, AgentSecStateSealed)
	}
	// The finding, restated as the log line a reader of the artefact will see.
	t.Logf("B3 CONFIRMED (server_token.go:120-122): with no token configured, a socket with no credential completed a sealed handshake — the seal is real, the admission is not. This unit does not close B3.")
}

// TestP3110_TokenConfiguredHandshakeNeedsIt is (b), the half that constrains
// this unit: with a token configured, the sealed handshake is NOT reachable
// without that credential. The refusal happens at the HTTP layer
// (server_ws.go:157, before the upgrade), so there is no socket to negotiate on
// and no "sealed but unauthenticated" state to reason about.
func TestP3110_TokenConfiguredHandshakeNeedsIt(t *testing.T) {
	srv, ts, cleanup := p3110Server(t) // token == "test-token"
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	peer := p3110NewPeer(t, "needs-token", "srv-test")
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin: %v", err)
	}

	for _, tc := range []struct{ name, header string }{
		{"no header", ""},
		{"empty bearer", "Bearer "},
		{"wrong token", "Bearer not-the-token"},
	} {
		hdr := http.Header{}
		if tc.header != "" {
			hdr.Set("Authorization", tc.header)
		}
		conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/ws", hdr)
		if err == nil {
			conn.Close()
			t.Fatalf("%s: dial SUCCEEDED on a token-configured server — the sealed handshake is reachable without the credential", tc.name)
		}
		if resp == nil || resp.StatusCode != http.StatusUnauthorized {
			code := 0
			if resp != nil {
				code = resp.StatusCode
			}
			t.Fatalf("%s: refusal status = %d, want 401 (server_ws.go:157 isValidToken before the upgrade)", tc.name, code)
		}
	}
	if got := srv.AgentSecState(peer.id); got != AgentSecStatePlaintext {
		t.Fatalf("a refused dial left sec_state = %q, want %q", got, AgentSecStatePlaintext)
	}
}

// p3110RevocationIsTheOnlyDeny is not a cell; it is the one-line statement the
// brief asks for, in code form so it cannot drift from the cells above:
//
//	A sealed handshake is NOT an admission decision. It proves a peer holds the
//	key pinned for an agent id; it does not decide whether that agent may
//	connect. Admission remains: token (server_token.go, B3/B4), deny list
//	(denyDecision, which covers BOTH transports), and P31-09A's union hole.
//	Revocation is enforced at the socket (closeSessionsFor) — including for a
//	sealed session, which is TestP3110_RevokeClosesLiveSealedSession.
func p3110RevocationIsTheOnlyDeny() {}
