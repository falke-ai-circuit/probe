package server

// P31-120 — the legacy-key counter, measured in both directions.
//
// P31-15 gates on `agents_on_legacy_key == 0` and the token occurred zero
// times in this tree, so the gate could never fire. These cells are the
// acceptance for making it measurable. Every one drives a REAL WebSocket
// through the REAL arrival path and reads the REAL served surface; none of
// them asserts an internal map the handler does not also read, because the
// whole point is that the number a test proves and the number GET
// /api/v1/settings returns are one call (SecCounters) on one live state.
//
//	C1  a live agent admitted on the shared fleet key          -> >= 1
//	C2a that agent moved to a per-agent credential, reconnect  -> exactly 0
//	C2b that agent disconnected                                -> exactly 0
//	C3  the HTTP number and the accessor number are the same   -> equal, non-zero anchored
//	C4  negative control: a per-agent agent connects/disconnects -> counter does NOT move
//
// C2 is measured BOTH ways and the artefact names both. The disconnect arm is
// the weak one (everything reads zero when nothing is connected, including a
// counter that counts nothing); the reconnect-on-a-per-agent-credential arm is
// what proves the counter distinguishes the two populations while an agent is
// live and registered.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3120SecNum reads the top-level `agents_on_legacy_key` leaf out of the sec
// object served by GET /api/v1/settings.
func p3120SecNum(t *testing.T, srv *Server) int64 {
	t.Helper()
	sec := p3114Sec(t, srv)
	v, ok := sec["agents_on_legacy_key"]
	if !ok {
		t.Fatalf("sec.agents_on_legacy_key is ABSENT — P31-15's gate has nothing to read: %+v", sec)
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("sec.agents_on_legacy_key is %T, want a JSON number", v)
	}
	return int64(f)
}

// p3120Dial as an agent with an explicit bearer credential, then register the
// given name. Distinct from p2104DialAgent only in taking the credential, which
// is the whole variable under test.
func p3120Dial(t *testing.T, ts *httptest.Server, name, credential string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer " + credential},
	})
	if err != nil {
		t.Fatalf("dial %s as %s: %v", wsURL, name, err)
	}
	res, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: res})
	if err := conn.WriteMessage(websocket.TextMessage, env); err != nil {
		t.Fatalf("send agent_info for %s: %v", name, err)
	}
	return conn
}

// p3120WaitRegistered polls until the registry holds the row. Registration
// happens in a goroutine on the far side of a socket; a fixed sleep is a guess.
func p3120WaitRegistered(t *testing.T, srv *Server, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if p2104RegistryHas(srv, id) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("agent %s never registered", id)
}

// p3120WaitClass polls until the class recorded for id is want. Registration is
// not the signal here: a registry row SURVIVES a disconnect (Unregister only
// flips status), so "the row exists" is already true on a reconnect and waiting
// on it would read the NEW socket's class before its admission wrote it. This
// polls the recorded value itself.
func p3120WaitClass(t *testing.T, srv *Server, id, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		last = srv.agentCredentialClass(id)
		if last == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("recorded credential class for %s = %q, want %q (the admission never recorded it)", id, last, want)
}

// p3120WaitCounter polls the served value until it reads want, or fails with
// the values it actually saw. Used after teardown, where the unregister runs on
// the read loop's exit goroutine.
func p3120WaitCounter(t *testing.T, srv *Server, want int64, why string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last int64 = -1
	for time.Now().Before(deadline) {
		last = srv.SecCounters().AgentsOnLegacyKey
		if last == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("agents_on_legacy_key = %d, want %d (%s)", last, want, why)
}

// ---------------------------------------------------------------------------
// C1 + C3 — a live agent on the shared fleet key is counted, and the number
// the endpoint serves is the same call the accessor answers.
// ---------------------------------------------------------------------------

func TestP3120_LegacyKeyCounterCountsFleetKeyAgent(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 0 {
		t.Fatalf("PRECONDITION: agents_on_legacy_key = %d on a server with no agents, want 0", got)
	}

	conn := p3120Dial(t, ts, "p3120-fleet", "test-token") // the shared fleet key
	defer conn.Close()
	p3120WaitRegistered(t, srv, "p3120-fleet")

	// The classifier recorded the class this socket was ADMITTED with.
	p3120WaitClass(t, srv, "p3120-fleet", CredScopeFleetShared)

	// C1 — the counter moves, and moves once.
	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("C1: agents_on_legacy_key = %d with one agent on the shared fleet key, want 1", got)
	}

	// C3 — the served number IS the accessor's number, read from the endpoint
	// rather than by calling the accessor a second time.
	httpVal := p3120SecNum(t, srv)
	if httpVal != 1 {
		t.Fatalf("C3: GET /api/v1/settings sec.agents_on_legacy_key = %d, want the non-zero anchor 1 — equality alone would pass if both were wrong", httpVal)
	}
	if httpVal != srv.SecCounters().AgentsOnLegacyKey {
		t.Fatalf("C3: HTTP %d != accessor %d — second computation", httpVal, srv.SecCounters().AgentsOnLegacyKey)
	}
}

// ---------------------------------------------------------------------------
// C2a — the SAME agent, live and registered, on a per-agent credential: 0.
// ---------------------------------------------------------------------------

func TestP3120_MovedToPerAgentCredentialReadsZero(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const id = "p3120-move"

	// Precondition: the counter does count this agent on the fleet key.
	first := p3120Dial(t, ts, id, "test-token")
	p3120WaitRegistered(t, srv, id)
	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("PRECONDITION: agents_on_legacy_key = %d with the agent on the fleet key, want 1", got)
	}
	first.Close()
	p3120WaitCounter(t, srv, 0, "the fleet-key socket closed")

	// Move it to a per-agent credential: mint the rotated token the P19-04
	// path writes into rotatedTokens[agentID], then reconnect presenting it.
	// That slot is exactly what classifyPresentedCredential consults, so the
	// test drives the same value the server would.
	perAgent := generateToken()
	srv.tokenMu.Lock()
	srv.rotatedTokens[id] = perAgent
	srv.tokenMu.Unlock()

	second := p3120Dial(t, ts, id, perAgent)
	defer second.Close()
	p3120WaitRegistered(t, srv, id)

	// The agent is LIVE and REGISTERED at this point — this is what makes the
	// zero meaningful rather than an artefact of nothing being connected. The
	// wait is on the RECORDED CLASS, not on the registry row: a row survives a
	// disconnect, so "the row exists" is already true and would read the new
	// socket's class before its admission wrote it.
	p3120WaitClass(t, srv, id, CredScopePerAgent)
	if got := srv.SecCounters().AgentsOnLegacyKey; got != 0 {
		t.Fatalf("C2a: agents_on_legacy_key = %d with the agent live on a PER-AGENT credential, want exactly 0 — the counter cannot tell the two populations apart", got)
	}
	if httpVal := p3120SecNum(t, srv); httpVal != 0 {
		t.Fatalf("C2a: HTTP sec.agents_on_legacy_key = %d, want 0", httpVal)
	}
}

// ---------------------------------------------------------------------------
// C2b — the disconnect arm, named as the weaker one it is.
// ---------------------------------------------------------------------------

func TestP3120_DisconnectReadsZero(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	conn := p3120Dial(t, ts, "p3120-drop", "test-token")
	p3120WaitRegistered(t, srv, "p3120-drop")
	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("PRECONDITION: agents_on_legacy_key = %d before disconnect, want 1", got)
	}

	conn.Close()
	p3120WaitCounter(t, srv, 0, "the fleet-key agent disconnected")
}

// ---------------------------------------------------------------------------
// C4 — negative control: a per-agent agent connecting and disconnecting does
// not move the counter.
// ---------------------------------------------------------------------------

func TestP3120_PerAgentAgentDoesNotMoveCounter(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const id = "p3120-peragent"
	perAgent := generateToken()
	srv.tokenMu.Lock()
	srv.rotatedTokens[id] = perAgent
	srv.tokenMu.Unlock()

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 0 {
		t.Fatalf("PRECONDITION: agents_on_legacy_key = %d, want 0", got)
	}

	conn := p3120Dial(t, ts, id, perAgent) // a per-agent credential, never the fleet key
	p3120WaitRegistered(t, srv, id)

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 0 {
		t.Fatalf("C4: agents_on_legacy_key = %d after a per-agent agent CONNECTED, want 0 — the counter moved on the wrong population", got)
	}

	conn.Close()
	p3120WaitCounter(t, srv, 0, "a per-agent agent connected and disconnected")

	if httpVal := p3120SecNum(t, srv); httpVal != 0 {
		t.Fatalf("C4: HTTP sec.agents_on_legacy_key = %d after the negative-control cycle, want 0", httpVal)
	}
}

// ---------------------------------------------------------------------------
// The relayed half — a relayed agent rides the relay's credential, so the
// counter must count it from the relay's recorded scope rather than from the
// direct ledger. Without this cell the relayed branch could be dead code.
// ---------------------------------------------------------------------------

func TestP3120_RelayedAgentOnSharedScopeIsCounted(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const link, bare = "p3120-relay", "p3120-relayed"
	wantID := "relay/" + link + "/" + bare

	conn := p2104RelayRegistration(t, ts, 0x61, map[string]interface{}{
		"type": "relay_register", "relay_id": link,
	})
	defer conn.Close()

	// PRECONDITION: the relay was adopted on the SHARED fleet token, which is
	// the record the counter reads for relayed agents.
	srv.relayIdentityMu.Lock()
	scope := ""
	if rec := srv.relayIdentities[link]; rec != nil {
		scope = rec.TokenFPScope
	}
	srv.relayIdentityMu.Unlock()
	if scope != CredentialScopeShared {
		t.Fatalf("PRECONDITION: relay %s scope = %q, want %q (it presented the fleet token)", link, scope, CredentialScopeShared)
	}

	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x61, 0,
		[]byte(`{"type":"channel_open","channel_id":1,"relay_id":"`+link+`"}`))); err != nil {
		t.Fatalf("channel_open: %v", err)
	}
	info, _ := json.Marshal(protocol.AgentInfo{Name: bare, Version: "v-test", OS: "linux", Arch: "amd64"})
	reg, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x61, 1, reg)); err != nil {
		t.Fatalf("relayed agent_info: %v", err)
	}
	p2104Wait(t, "the relayed registration", func() bool { return p2104RegistryHas(srv, wantID) })

	if got := srv.SecCounters().AgentsOnLegacyKey; got != 1 {
		t.Fatalf("agents_on_legacy_key = %d with one agent behind a shared-scope relay, want 1 — the relayed branch of the counter is dead", got)
	}
	if httpVal := p3120SecNum(t, srv); httpVal != 1 {
		t.Fatalf("HTTP sec.agents_on_legacy_key = %d for the relayed agent, want 1", httpVal)
	}
}
