package server

// P30-18 — a dead relay row must be deletable, and the delete must be REAL.
//
// The measured defect (probe-radxa v1.20.4) is that `DELETE` on either path
// answered 404, so two rows with connected=false could not be cleared without a
// restart — and a restart wipes the in-memory revocation list. These cells are
// black-box on purpose: every one drives the production mux and the production
// /ws registration surface, and NONE of them names a symbol this unit adds. That
// is what makes the same file the A5 falsification probe at base 4113d43
// (where it must fail with 404) and the GREEN proof afterwards.
//
// A1 delete a non-connected relay -> 200, row gone from /api/v1/relays AND
//    /api/v1/servers (both lists fetched after the delete).
// A2 delete a CONNECTED relay -> 409 with a stated reason; the row survives.
// A3 the link's policy rows do not orphan — and an unrelated row is untouched.
// A4 the delete is durable: a NEW server over the same store does not re-seed
//    the row, and the artefact states whether the row was ever persisted.
//
// The "dead row" in every cell is produced the way production produces it: a
// real relay registers over /ws, then its socket closes. Nothing is poked into
// a map by hand, so a cell cannot pass on a shape the server never emits.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

// p3018Rig is one server over a PRIVATE store directory: registry.json,
// servers.json, relay_identities.json and forward_policies.json all live in
// dir, so a second Server built over the same dir is a restart, not a guess.
type p3018Rig struct {
	srv *Server
	ts  *httptest.Server
	dir string
}

func p3018NewRig(t *testing.T) *p3018Rig {
	t.Helper()
	dir := t.TempDir()
	regPath := filepath.Join(dir, "registry.json")
	srv := NewServer("", "test-token", regPath)
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	if err := srv.SetRelayIdentityPath(filepath.Join(dir, "relay_identities.json")); err != nil {
		t.Fatalf("SetRelayIdentityPath: %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	rig := &p3018Rig{srv: srv, ts: ts, dir: dir}
	t.Cleanup(func() {
		// p3018Quiesce first: the server writes servers.json / registry.json
		// from each relay's read-loop goroutine after a socket closes, so a
		// TempDir removal that starts while a peer-down write is still in
		// flight fails with "directory not empty" — measured as an A2 failure
		// whose assertions had all passed. Wait for the writes, do not sleep
		// at them.
		rig.quiesce()
		ts.CloseClientConnections()
		ts.Close()
		srv.registry.Stop()
	})
	return rig
}

// quiesce closes every relay socket the server still holds and waits, bounded,
// until the teardown has finished writing into the store directory.
//
// peerLost runs BEFORE the session leaves s.relays (P22-02 ordering: the record
// is written before the map delete), so "no sessions left" is proof that every
// pending peer-down write has returned. Taking the store lock afterwards then
// waits out any write that was already inside it.
func (rig *p3018Rig) quiesce() {
	var closers []func()
	rig.srv.relayMu.RLock()
	for _, rs := range rig.srv.relays {
		c := rs.conn
		closers = append(closers, func() { _ = c.Close() })
	}
	rig.srv.relayMu.RUnlock()
	for _, closeIt := range closers {
		closeIt()
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rig.srv.relayMu.RLock()
		n := len(rig.srv.relays)
		rig.srv.relayMu.RUnlock()
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	st := rig.srv.inventory()
	st.mu.Lock()
	st.mu.Unlock()
}

// p3018Do issues one request through the production mux with the server token.
func p3018Do(t *testing.T, rig *p3018Rig, method, path string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	rig.srv.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// p3018RelayIDs reads GET /api/v1/relays and returns the ids the operator sees.
func p3018RelayIDs(t *testing.T, rig *p3018Rig) map[string]bool {
	t.Helper()
	code, body := p3018Do(t, rig, "GET", "/api/v1/relays")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/relays: status %d body %s", code, body)
	}
	var env struct {
		Data struct {
			Relays []struct {
				ID        string `json:"id"`
				Connected bool   `json:"connected"`
			} `json:"relays"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode /api/v1/relays: %v (%s)", err, body)
	}
	out := map[string]bool{}
	for _, r := range env.Data.Relays {
		out[r.ID] = r.Connected
	}
	return out
}

// p3018ServerIDs reads GET /api/v1/servers and returns every peer id, with the
// state the payload reports. Servers[0] is this process and is excluded by role.
func p3018ServerIDs(t *testing.T, rig *p3018Rig) map[string]string {
	t.Helper()
	code, body := p3018Do(t, rig, "GET", "/api/v1/servers")
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/servers: status %d body %s", code, body)
	}
	var env struct {
		Data struct {
			Servers []map[string]interface{} `json:"servers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode /api/v1/servers: %v (%s)", err, body)
	}
	out := map[string]string{}
	for _, e := range env.Data.Servers {
		if role, _ := e["role"].(string); role != rolePeer {
			continue
		}
		id, _ := e["id"].(string)
		state, _ := e["state"].(string)
		out[id] = state
	}
	return out
}

// p3018SeedDeadRelay registers a real relay over /ws, then closes its socket and
// waits until the server has recorded it down. What remains is exactly the
// measured shape: a row an operator can see that is not connected.
func p3018SeedDeadRelay(t *testing.T, rig *p3018Rig, relayID, hostID string) {
	t.Helper()
	conn := p3017Dial(t, rig.ts, relayID, &relay.RelayMetadata{
		Version:    "1.20.4",
		HostID:     hostID,
		ServerID:   relayID,
		ListenAddr: "0.0.0.0:7800",
	}).conn
	if err := conn.Close(); err != nil {
		t.Fatalf("close %s: %v", relayID, err)
	}
	p2104Wait(t, "relay "+relayID+" recorded down", func() bool {
		reason, _, _, present := p3015Record(rig.srv, relayID)
		rig.srv.relayMu.RLock()
		live := rig.srv.relays[relayID] != nil
		rig.srv.relayMu.RUnlock()
		return present && !live && reason != stateReasonSocketOpen
	})
}

// TestP3018_DeleteDeadRelayClearsBothInventories is A1 (+ A3's observable side:
// the policy rows it reports).
//
// RED at 4113d43: both DELETEs answer 404 and the row survives both lists.
func TestP3018_DeleteDeadRelayClearsBothInventories(t *testing.T) {
	rig := p3018NewRig(t)
	const (
		link   = "radxa-relay-p3018"
		hostID = "radxa-host-p3018-a1"
		policy = "relay/" + link + "/eas1"
	)

	p3018SeedDeadRelay(t, rig, link, hostID)

	// PRECONDITION: the row is visible in BOTH inventories and is not connected.
	if conn, ok := p3018RelayIDs(t, rig)[link]; !ok {
		t.Fatalf("PRECONDITION: relay %s absent from GET /api/v1/relays before the delete — %v", link, p3018RelayIDs(t, rig))
	} else if conn {
		t.Fatalf("PRECONDITION: relay %s reads connected=true after its socket closed", link)
	}
	if state, ok := p3018ServerIDs(t, rig)[link]; !ok || state == "up" {
		t.Fatalf("PRECONDITION: relay %s absent-or-up in GET /api/v1/servers (%q)", link, state)
	}

	// Seed the policy row that must not orphan, plus a control the delete must
	// not touch. Both go through the production durable setter.
	if err := rig.srv.SetForwardPolicy(policy, PolicyRelay); err != nil {
		t.Fatalf("seed policy %s: %v", policy, err)
	}
	if err := rig.srv.SetForwardPolicy("p3018-unrelated-agent", PolicyRelay); err != nil {
		t.Fatalf("seed control policy: %v", err)
	}

	code, body := p3018Do(t, rig, "DELETE", "/api/v1/relays/"+link)
	if code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/relays/%s = %d, want 200 (body %s)", link, code, body)
	}

	// A1: gone from BOTH lists, fetched after the delete.
	if conn, ok := p3018RelayIDs(t, rig)[link]; ok {
		t.Fatalf("relay %s still listed by GET /api/v1/relays after a 200 delete (connected=%v)", link, conn)
	}
	if state, ok := p3018ServerIDs(t, rig)[link]; ok {
		t.Fatalf("relay %s still listed by GET /api/v1/servers after a 200 delete (state=%q)", link, state)
	}

	// A1 (second path): the same row can be deleted through the path an operator
	// reads it from. Re-seed under a new id so this is a real delete, not a
	// repeat of a row that is already gone.
	const link2 = "radxa-relay-p3018-b"
	p3018SeedDeadRelay(t, rig, link2, "radxa-host-p3018-a1b")
	code, body = p3018Do(t, rig, "DELETE", "/api/v1/servers/"+link2)
	if code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/servers/%s = %d, want 200 (body %s)", link2, code, body)
	}
	if _, ok := p3018RelayIDs(t, rig)[link2]; ok {
		t.Fatalf("relay %s still listed by GET /api/v1/relays after DELETE /api/v1/servers", link2)
	}
	if _, ok := p3018ServerIDs(t, rig)[link2]; ok {
		t.Fatalf("relay %s still listed by GET /api/v1/servers after DELETE /api/v1/servers", link2)
	}

	// A3: the link's policy row is gone, the control row is not.
	if _, ok := rig.srv.GetForwardPolicies()[policy]; ok {
		t.Fatalf("policy row %s orphaned after its relay was deleted: %v", policy, rig.srv.GetForwardPolicies())
	}
	if _, ok := rig.srv.GetForwardPolicies()["p3018-unrelated-agent"]; !ok {
		t.Fatalf("delete removed an UNRELATED policy row: %v", rig.srv.GetForwardPolicies())
	}
	t.Logf("A1/A3 GREEN: %s gone from both lists; policy %s removed, control kept", link, policy)
}

// TestP3018_DeleteConnectedRelayRefused is A2. A silent 200 that drops a live
// row fails this unit outright, so the cell asserts the status, the stated
// reason, AND that both lists still carry the row afterwards.
func TestP3018_DeleteConnectedRelayRefused(t *testing.T) {
	rig := p3018NewRig(t)
	const (
		link   = "radxa-live-p3018"
		hostID = "radxa-host-p3018-a2"
	)

	conn := p3017Dial(t, rig.ts, link, &relay.RelayMetadata{
		Version:    "1.20.4",
		HostID:     hostID,
		ServerID:   link,
		ListenAddr: "0.0.0.0:7802",
	}).conn
	defer conn.Close()

	if conn, ok := p3018RelayIDs(t, rig)[link]; !ok || !conn {
		t.Fatalf("PRECONDITION: relay %s is not listed as connected", link)
	}

	code, body := p3018Do(t, rig, "DELETE", "/api/v1/relays/"+link)
	if code == http.StatusOK {
		t.Fatalf("DELETE of a CONNECTED relay answered 200 — a live row was dropped: %s", body)
	}
	if code != http.StatusConflict {
		t.Fatalf("DELETE of a connected relay = %d, want 409 (body %s)", code, body)
	}

	// The reason is stated on the wire: a code and a sentence naming the relay.
	var env struct {
		OK    bool `json:"ok"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("refusal is not a typed error body: %v (%s)", err, body)
	}
	if env.OK {
		t.Fatalf("409 body reports ok=true: %s", body)
	}
	if env.Error.Code != "RELAY_CONNECTED" {
		t.Fatalf("refusal code = %q, want RELAY_CONNECTED (body %s)", env.Error.Code, body)
	}
	for _, want := range []string{link, "connected"} {
		if !strings.Contains(env.Error.Message, want) {
			t.Fatalf("refusal message does not state %q, so the operator cannot tell why: %q", want, env.Error.Message)
		}
	}

	// The live row is untouched in BOTH inventories.
	if conn, ok := p3018RelayIDs(t, rig)[link]; !ok || !conn {
		t.Fatalf("refused delete altered GET /api/v1/relays for the live relay")
	}
	if state, ok := p3018ServerIDs(t, rig)[link]; !ok || state != "up" {
		t.Fatalf("refused delete altered GET /api/v1/servers for the live relay (state=%q present=%v)", state, ok)
	}
	t.Logf("A2 GREEN: connected relay refused 409 %s: %s", env.Error.Code, env.Error.Message)
}

// TestP3018_DeleteIsDurableAcrossRestart is A4. The row was persisted by the
// registration path (servers.json peer record + relay_identities.json), so a
// naive delete would leave it on disk and a restart would bring it back. The
// cell builds a SECOND Server over the same directory — the restart — and reads
// both production endpoints from it.
func TestP3018_DeleteIsDurableAcrossRestart(t *testing.T) {
	rig := p3018NewRig(t)
	const (
		link   = "radxa-relay-p3018-a4"
		hostID = "radxa-host-p3018-a4"
	)

	p3018SeedDeadRelay(t, rig, link, hostID)

	// State whether the row was persisted at all: if it never reached disk, A4
	// would be vacuous and the delete could not be what keeps it away.
	serversRaw, err := os.ReadFile(filepath.Join(rig.dir, "servers.json"))
	if err != nil {
		t.Fatalf("read servers.json: %v", err)
	}
	identRaw, err := os.ReadFile(filepath.Join(rig.dir, "relay_identities.json"))
	if err != nil {
		t.Fatalf("read relay_identities.json: %v", err)
	}
	persistedServers := strings.Contains(string(serversRaw), link)
	persistedIdent := strings.Contains(string(identRaw), link)
	if !persistedServers || !persistedIdent {
		t.Fatalf("PRECONDITION: the row was NOT persisted (servers.json=%v relay_identities.json=%v) — durability would be untested", persistedServers, persistedIdent)
	}

	code, body := p3018Do(t, rig, "DELETE", "/api/v1/relays/"+link)
	if code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/relays/%s = %d, want 200 (body %s)", link, code, body)
	}

	// The stores on disk must no longer name it — read the bytes, not the map.
	for _, name := range []string{"servers.json", "relay_identities.json"} {
		raw, err := os.ReadFile(filepath.Join(rig.dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if strings.Contains(string(raw), link) {
			t.Fatalf("%s still carries %s after the delete:\n%s", name, link, raw)
		}
	}

	// RESTART: a fresh Server over the same directory.
	restarted := NewServer("", "test-token", filepath.Join(rig.dir, "registry.json"))
	restarted.mux = http.NewServeMux()
	restarted.registerRoutes()
	if err := restarted.SetRelayIdentityPath(filepath.Join(rig.dir, "relay_identities.json")); err != nil {
		t.Fatalf("restart SetRelayIdentityPath: %v", err)
	}
	restarted.registry.Stop()
	restartRig := &p3018Rig{srv: restarted, dir: rig.dir}

	if conn, ok := p3018RelayIDs(t, restartRig)[link]; ok {
		t.Fatalf("after a restart, GET /api/v1/relays re-seeded %s (connected=%v) — the delete was not durable", link, conn)
	}
	if state, ok := p3018ServerIDs(t, restartRig)[link]; ok {
		t.Fatalf("after a restart, GET /api/v1/servers re-seeded %s (state=%q) — the delete was not durable", link, state)
	}
	t.Logf("A4 GREEN: %s was persisted in servers.json+relay_identities.json before the delete, absent from both after a restart", link)
}

// TestP3018_DeleteUnknownRelayNotFound is the negative control: a delete that
// names nothing must not answer 200, or "deleted" stops meaning anything.
func TestP3018_DeleteUnknownRelayNotFound(t *testing.T) {
	rig := p3018NewRig(t)
	code, body := p3018Do(t, rig, "DELETE", "/api/v1/relays/p3018-never-existed")
	if code != http.StatusNotFound {
		t.Fatalf("DELETE of an unknown relay = %d, want 404 (body %s)", code, body)
	}
	t.Logf("negative control GREEN: unknown relay -> 404 %s", strings.TrimSpace(string(body)))
}
