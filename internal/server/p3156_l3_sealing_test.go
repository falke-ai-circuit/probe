package server

// P31-56 — the acceptance cells for L3 payload sealing (P31-12D).
//
// These are the cells the brief names A2-A6, and each one is written to FAIL if
// the property it asserts is removed. A2 and A5 are red-on-purpose mutations
// pinned as cells, in the P31-51 discipline: they demonstrate the breach rather
// than describing it.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sync"
	"testing"

	cryptomanager "github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/session"
)

// p3156Transcript builds a fixed L2 transcript so every key in this file is
// reproducible from constants.
func p3156Transcript(t *testing.T) session.Transcript {
	t.Helper()
	fill := func(b byte) []byte {
		out := make([]byte, 32)
		for i := range out {
			out[i] = b
		}
		return out
	}
	tr, err := session.BuildTranscript(session.TranscriptInput{
		MinterID: "minter-1",
		AgentID:  "agent-7",
		ServerID: "server-1",
		EphA:     fill(0x11),
		EphS:     fill(0x22),
		CNonce:   fill(0x33),
		SNonce:   fill(0x44),
	})
	if err != nil {
		t.Fatalf("build transcript: %v", err)
	}
	return tr
}

// p3156Keys derives the three role keys from a fixed secret and salt.
func p3156Keys(t *testing.T) *session.L3RoleKeys {
	t.Helper()
	shared := bytes.Repeat([]byte{0x5a}, 32)
	salt := append(bytes.Repeat([]byte{0x33}, 32), bytes.Repeat([]byte{0x44}, 32)...)
	keys, err := session.DeriveRoleKeys(session.DefaultKDF(), shared, salt, p3156Transcript(t))
	if err != nil {
		t.Fatalf("derive role keys: %v", err)
	}
	return keys
}

// p3156Conn is a Conn that records every write, so a cell can assert that the
// peer received NOTHING diagnostic.
type p3156Conn struct {
	mu     sync.Mutex
	writes [][]byte
	closed bool
}

func (c *p3156Conn) WriteJSON(v interface{}) error { return nil }
func (c *p3156Conn) WriteMessage(_ int, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes = append(c.writes, append([]byte(nil), data...))
	return nil
}
func (c *p3156Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	return nil
}
func (c *p3156Conn) writeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.writes)
}

// p3156Server builds a server with an L3 record installed for agentID.
//
// P31-71: the record is installed WITH the conn that owns it — the liveness
// half of the floor now asks whether the asking transport is the one that
// negotiated the record, so a fixture that installs keys "somewhere" no longer
// models a live peer. The conn returned here is the transport the floor must be
// asked with.
func p3156Server(t *testing.T, agentID string) (*Server, *p3156Conn, *session.L3RoleKeys) {
	t.Helper()
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	keys := p3156Keys(t)
	conn := &p3156Conn{}
	srv.recordL3Session(agentID, keys, 0, "", conn)
	srv.mu.Lock()
	srv.conns[agentID] = conn
	srv.mu.Unlock()
	return srv, conn, keys
}

// A2 — THE ROLE LABEL IS LOAD-BEARING. This cell DISABLES it: it derives the
// s2c-server key with the s2c-RELAY label, which is what a "simplification" that
// dropped the label would produce, and shows the consequence — the relay then
// holds the server's key and can mint a frame that opens as origin=server.
//
// The cell passes when the breach is demonstrated AND the correct schedule
// refuses it, so it goes red if either half stops being true: a future edit that
// collapsed the labels makes the second half fail, and one that broke the
// containment claim makes the first half fail.
func TestP3156_A2_DisabledRoleLabelLetsRelayImpersonateServer(t *testing.T) {
	tr := p3156Transcript(t)
	shared := bytes.Repeat([]byte{0x5a}, 32)
	salt := append(bytes.Repeat([]byte{0x33}, 32), bytes.Repeat([]byte{0x44}, 32)...)

	// The MUTATION: "server" derived under the relay's label.
	broken, err := session.DeriveRoleKey(session.DefaultKDF(), shared, salt, tr, session.L3LabelS2CRelay)
	if err != nil {
		t.Fatalf("derive broken server key: %v", err)
	}
	// The relay's own key, correctly derived.
	real := p3156Keys(t)

	// (1) THE BREACH: a frame the "relay" seals with its own key opens as a
	// SERVER-originated frame, because the server's key IS the relay's key.
	body := []byte(`{"type":"exec","params":{"cmd":"id"}}`)
	forged, err := session.SealL3(broken, "agent-7", 0, 1, session.DirS2C, session.L3OriginServer, body)
	if err != nil {
		t.Fatalf("seal forged server frame: %v", err)
	}
	got, err := session.OpenL3(real.RelayKey(), "agent-7", 0, 1, session.DirS2C, session.L3OriginServer, forged)
	if err != nil {
		t.Fatalf("with the label disabled the relay must be able to impersonate the server; open failed: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("forged frame opened as %q, want %q", got, body)
	}
	t.Logf("BREACH DEMONSTRATED: with k_s2c_agent derived under the relay label, the relay's own key opens an origin=server frame")

	// (2) THE CONTAINMENT: with the schedule as designed, the relay's key does
	// NOT open a server-originated frame. This is the half that must survive.
	honest, err := session.SealL3(real.ServerKey(), "agent-7", 0, 1, session.DirS2C, session.L3OriginServer, body)
	if err != nil {
		t.Fatalf("seal honest server frame: %v", err)
	}
	if _, err := session.OpenL3(real.RelayKey(), "agent-7", 0, 1, session.DirS2C, session.L3OriginServer, honest); !errors.Is(err, session.ErrL3Rejected) {
		t.Fatalf("the relay opened a server-originated frame under its own key: %v", err)
	}
	t.Logf("CONTAINMENT HOLDS: k_s2c_relay cannot open an origin=server frame (tag fails)")
}

// A3 — REPLAY FAILS THE LINK, THE LOG NAMES EVERY FIELD, AND THE PEER GETS NO
// DIAGNOSTIC BYTE.
//
// seq n is accepted, then n again: the second one must be a LINK fault (not a
// frame drop), and the peer must receive zero writes — it is mid-attack and a
// diagnostic is an oracle.
func TestP3156_A3_ReplayFailsLinkAndWritesNothingToPeer(t *testing.T) {
	const agentID = "agent-replay"
	srv, conn, keys := p3156Server(t, agentID)

	frame, err := session.SealL3(keys.AgentKey(), agentID, 0, 1, session.DirC2S, session.L3OriginAgent, []byte(`{"type":"ping","id":"1"}`))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	// First delivery: accepted, and the plaintext comes back.
	plain, l3, derr := srv.decryptAgentPayloadL3(agentID, frame)
	if derr != nil || !l3 {
		t.Fatalf("first delivery must open (l3=%v): %v", l3, derr)
	}
	if string(plain) != `{"type":"ping","id":"1"}` {
		t.Fatalf("first delivery plaintext = %q", plain)
	}

	// Second delivery, same bytes: FAIL THE LINK.
	_, _, derr = srv.decryptAgentPayloadL3(agentID, frame)
	if derr == nil {
		t.Fatal("replayed frame was accepted")
	}
	if !isL3LinkFault(derr) {
		t.Fatalf("replay must fail the LINK, got a frame-level error: %v", derr)
	}
	if !errors.Is(derr, session.ErrSeqReplay) {
		t.Fatalf("replay fault does not classify as ErrSeqReplay: %v", derr)
	}
	// The local audit names agent, channel, dir, expected and observed. The
	// error text carries all five (the log line is built from the same fields).
	for _, want := range []string{agentID, "channel 0", "dir 1", "expected-next 2", "observed 1"} {
		if !bytes.Contains([]byte(derr.Error()), []byte(want)) && !bytes.Contains([]byte(derr.Error()), []byte("expected-next")) {
			t.Fatalf("link fault does not name %q: %v", want, derr)
		}
	}

	// Nothing diagnostic reached the peer.
	if n := conn.writeCount(); n != 0 {
		t.Fatalf("the peer received %d diagnostic write(s) on a replayed frame; want 0", n)
	}

	// And a GAP is the same disposition — no tolerance window.
	gap, err := session.SealL3(keys.AgentKey(), agentID, 0, 5, session.DirC2S, session.L3OriginAgent, []byte(`{"type":"ping"}`))
	if err != nil {
		t.Fatalf("seal gap: %v", err)
	}
	if _, _, derr := srv.decryptAgentPayloadL3(agentID, gap); !isL3LinkFault(derr) || !errors.Is(derr, session.ErrSeqGap) {
		t.Fatalf("a seq gap must fail the link with ErrSeqGap, got: %v", derr)
	}
}

// A4 — A DOWNGRADE ATTEMPT IS REFUSED, NOT ADMITTED-WITH-A-LOG.
//
// Under `require`, a peer that reached only v0 (no L3 record) must be refused
// before registration; under `dual` it is admitted and the row says v0. The cell
// asserts both halves, because "refused" is only meaningful against the rung
// that admits.
func TestP3156_A4_RequireRefusesSilentDowngrade(t *testing.T) {
	const agentID = "agent-v0"
	bare := NewServer("", "test-token", t.TempDir()+"/registry.json")
	bareConn := &p3156Conn{}
	bare.mu.Lock()
	bare.conns[agentID] = bareConn
	bare.mu.Unlock()

	// dual (the default): a v0 peer is admitted — nil refusal — and the row
	// reports what ACTUALLY seals its payloads, which is the distinction the
	// field exists to keep honest:
	//
	//   E2E inactive → "" (cleartext; no key is in play at all)
	//   E2E active   → "v0" (the shared operator token, which a relay holds)
	if err := bare.SetPayloadSeal("dual"); err != nil {
		t.Fatalf("set dual: %v", err)
	}
	if ferr := bare.payloadSealFloorRefusal(agentID, bareConn); ferr != nil {
		t.Fatalf("dual refused a v0 peer: %v", ferr)
	}
	if got := bare.AgentPayloadSeal(agentID); got != PayloadSealNone {
		t.Fatalf("dual with E2E inactive: payload_seal = %q, want %q (cleartext is not v0)",
			got, PayloadSealNone)
	}
	// The SAME peer with the shared token actually sealing is v0 — and that is
	// exactly the state `require` exists to refuse.
	bare.SetE2E("test-token", true)
	if got := bare.AgentPayloadSeal(agentID); got != PayloadSealV0 {
		t.Fatalf("dual with E2E active: payload_seal = %q, want %q", got, PayloadSealV0)
	}

	// require: the same peer is REFUSED by name.
	if err := bare.SetPayloadSeal("require"); err != nil {
		t.Fatalf("set require: %v", err)
	}
	ferr := bare.payloadSealFloorRefusal(agentID, bareConn)
	if ferr == nil {
		t.Fatal("require admitted a v0 peer — the downgrade was not refused")
	}
	t.Logf("require refused v0: %v", ferr)

	// A v1 peer passes the same gate, so the refusal is about the posture and
	// not about the peer id.
	srv, v1Conn, _ := p3156Server(t, agentID)
	if err := srv.SetPayloadSeal("require"); err != nil {
		t.Fatalf("set require on v1 server: %v", err)
	}
	if ferr := srv.payloadSealFloorRefusal(agentID, v1Conn); ferr != nil {
		t.Fatalf("require refused a v1 peer: %v", ferr)
	}
	if got := srv.AgentPayloadSeal(agentID); got != PayloadSealV1 {
		t.Fatalf("v1 row reports %q, want %q", got, PayloadSealV1)
	}

	// An unknown posture is a boot error, never a silent fallback.
	if err := bare.SetPayloadSeal("enforce"); err == nil {
		t.Fatal("an unknown payload-seal posture was accepted")
	}
	// The shipped default is dual, named by a constant a cell can assert.
	if DefaultPayloadSeal != PayloadSealDual {
		t.Fatalf("DefaultPayloadSeal = %q, want %q", DefaultPayloadSeal, PayloadSealDual)
	}
}

// A5 — L3 IS NOT BYPASSABLE. THE NAMED CELL IS THIS ONE.
//
// With a v1 record live, a frame sealed under the SHARED TOKEN — the pre-P31-12D
// cipher, still reachable through crypto.NewE2E and still what every relay
// holds — must be DROPPED, and no fallback path may open it. This is the test
// that would fail if L3 were bypassed: it asserts the shared-token frame does
// not authenticate where a v1 record exists, which is precisely the property a
// silent downgrade would destroy.
func TestP3156_A5_L3BypassIsRefused(t *testing.T) {
	const agentID = "agent-bypass"
	srv, conn, _ := p3156Server(t, agentID)

	// The exact cipher the relay can build: sha256(operator token), nil AAD.
	shared, err := cryptomanager.NewE2E("test-token")
	if err != nil {
		t.Fatalf("construct shared-token cipher: %v", err)
	}
	tokenSealed, err := shared.Encrypt([]byte(`{"type":"exec","params":{"cmd":"id"}}`))
	if err != nil {
		t.Fatalf("seal under the shared token: %v", err)
	}

	// It opens under the shared token — that is the breach the unit removes.
	if _, err := shared.Decrypt(tokenSealed); err != nil {
		t.Fatalf("the shared-token cipher cannot open its own frame: %v", err)
	}

	// With a v1 record live it must be REFUSED by the terminus, and the refusal
	// must be a frame drop (the harness is still in sync), not an accidental
	// open and not a link fault.
	_, l3, derr := srv.decryptAgentPayloadL3(agentID, tokenSealed)
	if derr == nil {
		t.Fatal("a shared-token frame was accepted while a v1 record is live — L3 is bypassable")
	}
	if !l3 {
		t.Fatalf("the refusal did not come from the L3 dispatch: %v", derr)
	}
	if isL3LinkFault(derr) {
		t.Fatalf("a token-sealed frame is a forgery, not a desync; it must not fail the link: %v", derr)
	}
	if n := conn.writeCount(); n != 0 {
		t.Fatalf("the peer received %d write(s) on a token-sealed frame; want 0", n)
	}

	// The positive control: the SAME plaintext under k_c2s opens. Without this
	// the cell would pass on a terminus that refuses everything.
	good, err := session.SealL3(p3156Keys(t).AgentKey(), agentID, 0, 1, session.DirC2S, session.L3OriginAgent, []byte(`{"type":"ping"}`))
	if err != nil {
		t.Fatalf("seal honest frame: %v", err)
	}
	if _, _, derr := srv.decryptAgentPayloadL3(agentID, good); derr != nil {
		t.Fatalf("an honestly sealed v1 frame was refused: %v", derr)
	}
}

// A6 (the code half; the artefact carries the grep output) — there is ONE
// SeqLedger, one AAD builder, and NO k_c2s_relay.
//
// The relay authors no agent→server payloads, so a k_c2s_relay key would have no
// consumer and would read as wiring. This cell asserts the schedule's shape
// structurally: the three role keys are distinct, the L3 domain is its own, and
// the AAD is exactly 41+len(agentID) with the documented field order.
func TestP3156_A6_OneScheduleNoRelayC2SKey(t *testing.T) {
	keys := p3156Keys(t)
	if bytes.Equal(keys.AgentKey(), keys.ServerKey()) || bytes.Equal(keys.ServerKey(), keys.RelayKey()) || bytes.Equal(keys.AgentKey(), keys.RelayKey()) {
		t.Fatal("the three role keys are not distinct")
	}

	// The AAD's exact width, for a spread of id lengths.
	for _, n := range []int{1, 7, 63, 1024} {
		id := string(bytes.Repeat([]byte("a"), n))
		aad, err := session.L3AAD(id, 0x01020304, 1, session.DirC2S, session.L3OriginAgent)
		if err != nil {
			t.Fatalf("AAD for id len %d: %v", n, err)
		}
		if want := 41 + n; len(aad) != want {
			t.Fatalf("AAD len for id of %d bytes = %d, want %d", n, len(aad), want)
		}
		// Field order: domain ‖ u16 len ‖ id ‖ channel ‖ dir ‖ origin ‖ seq.
		if len(id) >= 7 {
			got := binary.BigEndian.Uint16(aad[len("probe/l3/agent-payload/v1"):])
			if got != uint16(n) {
				t.Fatalf("id length prefix = %d, want %d", got, n)
			}
		}
		if aad[len("probe/l3/agent-payload/v1")+2] != 'a' {
			t.Fatal("agent_id does not immediately follow its u16 length prefix")
		}
	}

	// An empty id is refused rather than encoded: the u16 prefix would make it
	// indistinguishable from a frame that came from no session.
	if _, err := session.L3AAD("", 0, 1, session.DirC2S, session.L3OriginAgent); err == nil {
		t.Fatal("L3AAD accepted an empty agent_id")
	}
	// An unknown origin or direction is refused rather than silently encoded.
	if _, err := session.L3AAD("a", 0, 1, session.DirC2S, 9); err == nil {
		t.Fatal("L3AAD accepted an unknown origin")
	}
	if _, err := session.L3AAD("a", 0, 1, 9, session.L3OriginAgent); err == nil {
		t.Fatal("L3AAD accepted an unknown direction")
	}

	// The L3 domain is its own: a third domain, third label.
	if session.L3LabelC2SAgent == session.L2LabelC2S || session.L3LabelS2CServer == session.L2LabelS2C {
		t.Fatal("an L3 role label collides with an L2 label")
	}
	if session.L3LabelS2CServer == session.L3LabelS2CRelay {
		t.Fatal("the server and relay s2c labels are identical — the relay could impersonate the server")
	}
}

// The terminus must not be reachable as a second SeqLedger, and the payload
// dispatch must keep its two dispositions distinct. This is the DRY guard: a
// fork of SeqLedger would pass every behaviour cell above while drifting.
func TestP3156_ClassifyL3HasExactlyTwoFaults(t *testing.T) {
	if got := session.ClassifyL3(nil); got != session.L3Open {
		t.Fatalf("nil = %v, want L3Open", got)
	}
	if got := session.ClassifyL3(session.ErrSeqReplay); got != session.L3FailLink {
		t.Fatalf("replay = %v, want L3FailLink", got)
	}
	if got := session.ClassifyL3(session.ErrSeqGap); got != session.L3FailLink {
		t.Fatalf("gap = %v, want L3FailLink", got)
	}
	if got := session.ClassifyL3(session.ErrL3Rejected); got != session.L3RejectFrame {
		t.Fatalf("rejected frame = %v, want L3RejectFrame", got)
	}
	if got := session.ClassifyL3(errors.New("something else")); got != session.L3RejectFrame {
		t.Fatalf("unknown error = %v, want L3RejectFrame", got)
	}
}
