package server

// P31-165 — relayed envelope parity: five agent -> server arms that existed in
// the DIRECT dispatcher (server_ws.go:847-910) and were ABSENT in the RELAYED
// one (relay_ws.go processAgentMessage). Measured by P31-162R R6.
//
// Cells:
//   C2a TestP31165_RelayedHealthResult — health_result updates the registry
//       resource usage + capability set, exactly like the direct arm.
//   C2b TestP31165_RelayedErrorRecorded — error is recorded by RecordError
//       (LastError + ErrorCount), exactly like the direct arm.
//   C2c TestP31165_RelayedTokenRotateResult — auth_refresh_result /
//       token_rotate_result writes token_rotated_at and (with tokenTTL) sets
//       tokenExpiry, exactly like the direct arm.
//   C2d TestP31165_RelayedAuthRequestIssuesNewToken — auth_request /
//       token_refresh answers with a token_rotate envelope carrying a NEW token
//       value (two requests -> two different tokens) and stores it in the
//       rotated-token slot, exactly like the direct arm.
//   C2e TestP31165_RelayedAgentUpdateResult — agent_update_result records the
//       old PID in pendingUpdates, exactly like the direct arm.
//
// Mutation (C2, run in the revert): removing any one relayed case arm makes its
// test RED, because the frame falls to default and only a msg_<millis> row is
// written — the registry/session effect is never applied.

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

const (
	p31165RelayID = "p31165-fwd"
	p31165Magic   = byte(0x65)
	p31165ChanID  = uint32(21)
	p31165Bare    = "p31165-win"
	p31165Direct  = "p31165-direct"
)

// p31165DirectRig starts a server with one registered DIRECT agent.
func p31165DirectRig(t *testing.T) (*Server, string, *websocket.Conn, func()) {
	t.Helper()
	srv, ts, cleanup := p2104Server(t)
	conn := p2104DialAgent(t, ts, p31165Direct)
	p2104Wait(t, "direct registration "+p31165Direct, func() bool { return p2104RegistryHas(srv, p31165Direct) })
	return srv, p31165Direct, conn, func() { conn.Close(); cleanup() }
}

// p31165RelayedRig starts a server with one RELAYED agent registered on a
// channel, and returns the composed id the server assigned.
func p31165RelayedRig(t *testing.T) (*Server, string, *websocket.Conn, func()) {
	t.Helper()
	srv, ts, cleanup := p2104Server(t)
	conn := p3120RelayRegistration(t, ts, p31165Magic, p31165RelayID)
	p3120OpenChannel(t, conn, p31165Magic, p31165ChanID, p31165Bare)
	composed := relayIDPrefix + p31165RelayID + "/" + p31165Bare
	p2104Wait(t, "relayed registration "+composed, func() bool { return p2104RegistryHas(srv, composed) })
	return srv, composed, conn, func() { conn.Close(); cleanup() }
}

// p31165SendEnv writes one envelope on either leg.
func p31165SendEnv(t *testing.T, conn *websocket.Conn, relayed bool, env protocol.Envelope) {
	t.Helper()
	payload, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	if relayed {
		if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(p31165Magic, p31165ChanID, payload)); err != nil {
			t.Fatalf("send relayed %s: %v", env.Type, err)
		}
		return
	}
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		t.Fatalf("send direct %s: %v", env.Type, err)
	}
}

// p31165ReadEnvelope reads frames until one carried an envelope of wantType.
func p31165ReadEnvelope(t *testing.T, conn *websocket.Conn, relayed bool, wantType string) protocol.Envelope {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	defer conn.SetReadDeadline(time.Time{})
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("no %q envelope arrived: %v", wantType, err)
		}
		body := data
		if relayed {
			_, ch, payload, perr := parseRelayFrame(data)
			if perr != nil || ch != p31165ChanID {
				continue
			}
			body = payload
		}
		var env protocol.Envelope
		if json.Unmarshal(body, &env) != nil {
			continue
		}
		if env.Type == wantType {
			return env
		}
	}
}

// --- C2a health_result ------------------------------------------------------

type p31165HealthEffect struct {
	HasResource bool
	CPU         float64
	Memory      float64
	Disk        float64
	Caps        string
}

func p31165HealthOf(srv *Server, id string) p31165HealthEffect {
	rec, err := srv.registry.GetHealth(id)
	if err != nil {
		return p31165HealthEffect{}
	}
	var e p31165HealthEffect
	if rec.ResourceUsage != nil {
		e.HasResource = true
		e.CPU = rec.ResourceUsage.CPUPercent
		e.Memory = rec.ResourceUsage.MemoryMB
		e.Disk = rec.ResourceUsage.DiskFreeMB
	}
	caps := append([]string(nil), rec.Capabilities...)
	sort.Strings(caps)
	e.Caps = strings.Join(caps, ",")
	return e
}

func TestP31165_RelayedHealthResult(t *testing.T) {
	payload, _ := json.Marshal(protocol.HealthResult{
		CPUPercent:   42.5,
		MemoryMB:     128,
		DiskFreeMB:   4096,
		Capabilities: []string{"stream", "update"},
	})
	env := protocol.Envelope{ID: "health-1", Type: protocol.TypeHealthResult, Result: payload}

	dsrv, did, dconn, dclean := p31165DirectRig(t)
	defer dclean()
	p31165SendEnv(t, dconn, false, env)
	p2104Wait(t, "direct health effect", func() bool { return p31165HealthOf(dsrv, did).HasResource })
	direct := p31165HealthOf(dsrv, did)

	rsrv, rid, rconn, rclean := p31165RelayedRig(t)
	defer rclean()
	p31165SendEnv(t, rconn, true, env)
	p2104Wait(t, "relayed health effect", func() bool { return p31165HealthOf(rsrv, rid).HasResource })
	relayed := p31165HealthOf(rsrv, rid)

	if relayed != direct {
		t.Fatalf("relayed health_result effect %+v != direct effect %+v", relayed, direct)
	}
	if relayed.CPU != 42.5 || relayed.Memory != 128 || relayed.Disk != 4096 || relayed.Caps != "stream,update" {
		t.Fatalf("health effect did not carry the reported values: %+v", relayed)
	}
}

// --- C2b error --------------------------------------------------------------

type p31165ErrorEffect struct {
	LastError  string
	ErrorCount int
}

func p31165ErrorOf(srv *Server, id string) p31165ErrorEffect {
	rec, err := srv.registry.GetHealth(id)
	if err != nil {
		return p31165ErrorEffect{}
	}
	return p31165ErrorEffect{LastError: rec.LastError, ErrorCount: rec.ErrorCount}
}

func TestP31165_RelayedErrorRecorded(t *testing.T) {
	env := protocol.Envelope{
		ID:    "err-1",
		Type:  protocol.TypeError,
		Error: &protocol.ErrorInfo{Code: "E_P31165", Message: "p31165 boom"},
	}

	dsrv, did, dconn, dclean := p31165DirectRig(t)
	defer dclean()
	p31165SendEnv(t, dconn, false, env)
	p2104Wait(t, "direct error effect", func() bool { return p31165ErrorOf(dsrv, did).ErrorCount > 0 })
	direct := p31165ErrorOf(dsrv, did)

	rsrv, rid, rconn, rclean := p31165RelayedRig(t)
	defer rclean()
	p31165SendEnv(t, rconn, true, env)
	p2104Wait(t, "relayed error effect", func() bool { return p31165ErrorOf(rsrv, rid).ErrorCount > 0 })
	relayed := p31165ErrorOf(rsrv, rid)

	if relayed != direct {
		t.Fatalf("relayed error effect %+v != direct effect %+v", relayed, direct)
	}
	if relayed.LastError != "p31165 boom" || relayed.ErrorCount != 1 {
		t.Fatalf("error effect did not record the reported error: %+v", relayed)
	}
}

// --- C2c auth_refresh_result / token_rotate_result --------------------------

type p31165RotateEffect struct {
	RotatedAt bool
	ExpirySet bool
}

func p31165RotateOf(srv *Server, id string) p31165RotateEffect {
	mem := p31162Memories(srv, id)
	srv.tokenMu.Lock()
	defer srv.tokenMu.Unlock()
	_, ok := srv.tokenExpiry[id]
	return p31165RotateEffect{
		RotatedAt: mem["token_rotated_at"] != "",
		ExpirySet: ok,
	}
}

func TestP31165_RelayedTokenRotateResult(t *testing.T) {
	for _, typ := range []string{protocol.TypeAuthRefreshResult, protocol.TypeTokenRotateResult} {
		t.Run(typ, func(t *testing.T) {
			payload, _ := json.Marshal(protocol.TokenRotateResult{Rotated: true})
			env := protocol.Envelope{ID: "rotate-1", Type: typ, Result: payload}
			const ttl = time.Hour

			dsrv, did, dconn, dclean := p31165DirectRig(t)
			defer dclean()
			dsrv.tokenTTL = ttl
			p31165SendEnv(t, dconn, false, env)
			p2104Wait(t, "direct rotate effect", func() bool { return p31165RotateOf(dsrv, did).RotatedAt })
			direct := p31165RotateOf(dsrv, did)

			rsrv, rid, rconn, rclean := p31165RelayedRig(t)
			defer rclean()
			rsrv.tokenTTL = ttl
			p31165SendEnv(t, rconn, true, env)
			p2104Wait(t, "relayed rotate effect", func() bool { return p31165RotateOf(rsrv, rid).RotatedAt })
			relayed := p31165RotateOf(rsrv, rid)

			if relayed != direct {
				t.Fatalf("relayed %s effect %+v != direct effect %+v", typ, relayed, direct)
			}
			if !relayed.RotatedAt || !relayed.ExpirySet {
				t.Fatalf("%s did not record token_rotated_at + tokenExpiry: %+v", typ, relayed)
			}
		})
	}
}

// --- C2d auth_request / token_refresh (new token issued, value changes) -----

type p31165RefreshEffect struct {
	NonEmptyA bool
	NonEmptyB bool
	Changed   bool
	SlotA     bool
	SlotB     bool
}

// p31165AuthRequestEffect drives two proactive refresh requests on one leg,
// returning whether a NEW token came back each time and whether the server's
// rotated-token slot held the value it just issued.
func p31165AuthRequestEffect(t *testing.T, srv *Server, id string, conn *websocket.Conn, relayed bool, typ string) p31165RefreshEffect {
	t.Helper()
	readToken := func(reqID string) string {
		p31165SendEnv(t, conn, relayed, protocol.Envelope{ID: reqID, Type: typ})
		env := p31165ReadEnvelope(t, conn, relayed, protocol.TypeAuthRefresh)
		var p protocol.TokenRotateParams
		if err := json.Unmarshal(env.Params, &p); err != nil {
			t.Fatalf("%s answer has no TokenRotateParams: %v", typ, err)
		}
		return p.NewToken
	}
	slotHolds := func(tok string) bool {
		ok := false
		p2104Wait(t, "rotated slot "+id, func() bool {
			srv.tokenMu.Lock()
			defer srv.tokenMu.Unlock()
			ok = srv.rotatedTokens[id] == tok
			return ok
		})
		return ok
	}

	a := readToken("refresh-a")
	slotA := slotHolds(a)
	b := readToken("refresh-b")
	slotB := slotHolds(b)
	return p31165RefreshEffect{
		NonEmptyA: a != "",
		NonEmptyB: b != "",
		Changed:   a != b,
		SlotA:     slotA,
		SlotB:     slotB,
	}
}

func TestP31165_RelayedAuthRequestIssuesNewToken(t *testing.T) {
	for _, typ := range []string{protocol.TypeAuthRequest, protocol.TypeTokenRefresh} {
		t.Run(typ, func(t *testing.T) {
			dsrv, did, dconn, dclean := p31165DirectRig(t)
			defer dclean()
			direct := p31165AuthRequestEffect(t, dsrv, did, dconn, false, typ)

			rsrv, rid, rconn, rclean := p31165RelayedRig(t)
			defer rclean()
			relayed := p31165AuthRequestEffect(t, rsrv, rid, rconn, true, typ)

			if relayed != direct {
				t.Fatalf("relayed %s effect %+v != direct effect %+v", typ, relayed, direct)
			}
			if !relayed.NonEmptyA || !relayed.NonEmptyB || !relayed.Changed || !relayed.SlotA || !relayed.SlotB {
				t.Fatalf("%s did not issue a new (changed) token and store it: %+v", typ, relayed)
			}
		})
	}
}

// --- C2e agent_update_result ------------------------------------------------

type p31165UpdateEffect struct {
	Recorded bool
	OldPID   int
}

func p31165UpdateOf(srv *Server, id string) p31165UpdateEffect {
	srv.pendingMu.Lock()
	defer srv.pendingMu.Unlock()
	pu, ok := srv.pendingUpdates[id]
	if !ok {
		return p31165UpdateEffect{}
	}
	return p31165UpdateEffect{Recorded: true, OldPID: pu.OldPID}
}

func TestP31165_RelayedAgentUpdateResult(t *testing.T) {
	payload, _ := json.Marshal(protocol.AgentUpdateResult{
		Success: true,
		OldPID:  4242,
		NewPID:  4343,
		Message: "started",
	})
	env := protocol.Envelope{ID: "upd-1", Type: protocol.TypeAgentUpdateResult, Result: payload}

	dsrv, did, dconn, dclean := p31165DirectRig(t)
	defer dclean()
	p31165SendEnv(t, dconn, false, env)
	p2104Wait(t, "direct update effect", func() bool { return p31165UpdateOf(dsrv, did).Recorded })
	direct := p31165UpdateOf(dsrv, did)

	rsrv, rid, rconn, rclean := p31165RelayedRig(t)
	defer rclean()
	p31165SendEnv(t, rconn, true, env)
	p2104Wait(t, "relayed update effect", func() bool { return p31165UpdateOf(rsrv, rid).Recorded })
	relayed := p31165UpdateOf(rsrv, rid)

	if relayed != direct {
		t.Fatalf("relayed update effect %+v != direct effect %+v", relayed, direct)
	}
	if relayed.OldPID != 4242 {
		t.Fatalf("update effect did not record the old PID: %+v", relayed)
	}
}
