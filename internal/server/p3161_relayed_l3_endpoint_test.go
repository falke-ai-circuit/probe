package server

// P31-61 — the relayed ENDPOINT dispatch, proven at the seam the relayed path
// actually reaches. TestP3151 cannot exercise this yet (no relayed handshake
// exists, so no record is ever installed on that path — see the artefact), so
// the dispatch is pinned here directly: given a live L3 record for a channel
// principal, the branch must (1) open the agent's own frames, (2) DROP a frame
// sealed under the fleet token rather than fall back to it, and (3) FAIL THE
// CHANNEL on a seq fault rather than fail the frame.

import (
	"encoding/json"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
)

// p3161AgentInfo is the envelope the endpoint is expected to parse after an
// open — the same shape a registering agent sends.
func p3161AgentInfo(name string) []byte {
	env := protocol.Envelope{
		ID:     "agent-info",
		Type:   "agent_info",
		Result: json.RawMessage(`{"name":"` + name + `","version":"1.20.5","os":"linux","arch":"amd64","mode":"outbound"}`),
	}
	out, _ := json.Marshal(env)
	return out
}

func TestP3161_RelayedEndpointDispatchAsksL3First(t *testing.T) {
	const principal = "relay/p3161-r1/ch7"
	// P31-62 §2.3 / M6: the AAD's channel_id is 0 on a relayed session — the
	// agent cannot learn its relay channel number, and a number the relay
	// supplies is a value the adversary chooses, not a binding. What binds the
	// frame is the KEY (one channel, one handshake) plus the exactly-next
	// ledger. This cell asserts the DISPATCH's name resolution, not the AAD's
	// channel field, so re-pointing the value changes none of its assertions.
	const chanID = uint32(0)

	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.SetE2E("test-token", true)
	keys := p3156Keys(t)
	srv.recordL3Session(principal, keys, chanID, "", nil)

	// (1) THE AGENT'S OWN FRAME OPENS. Sealed exactly as internal/agent does:
	// k_c2s, origin=agent, the channel the AAD binds.
	sealed, err := session.SealL3(keys.AgentKey(), principal, chanID, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo("p3161-victim"))
	if err != nil {
		t.Fatalf("seal agent frame: %v", err)
	}
	f, verdict, derr := srv.openRelayedEndpointFrame(sealed, principal)
	if derr != nil || verdict != relayedOpenOK {
		t.Fatalf("L3 frame at the endpoint: verdict=%v err=%v; want opened", verdict, derr)
	}
	if !f.Cleartext || !f.Named || f.Info.Name != "p3161-victim" {
		t.Fatalf("opened frame did not decode into the agent_info envelope: cleartext=%v named=%v info=%+v",
			f.Cleartext, f.Named, f.Info)
	}

	// (2) NO FALLBACK. A frame sealed under the FLEET TOKEN while the L3 record
	// exists must be DROPPED — this is the silent-downgrade mechanism, and the
	// branch must not be the one place it can be re-opened.
	fleet, err := p3151SealUnder(t, "test-token")
	if err != nil {
		t.Fatalf("seal under the fleet token: %v", err)
	}
	if _, verdict, _ = srv.openRelayedEndpointFrame(fleet, principal); verdict != relayedOpenL3Drop {
		t.Fatalf("fleet-sealed frame with an L3 record present: verdict=%v; want relayedOpenL3Drop (no second attempt under the token)", verdict)
	}

	// (3) FAIL THE CHANNEL, NOT THE FRAME. A frame that really is the agent's,
	// at a seq the ledger is not expecting, is an injector/desync: the channel
	// must die. Sealed with the correct key so it authenticates — the fault is
	// only reachable by authentic traffic, which is the P31-56 rule.
	gap, err := session.SealL3(keys.AgentKey(), principal, chanID, 9,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo("p3161-victim"))
	if err != nil {
		t.Fatalf("seal gap frame: %v", err)
	}
	if _, verdict, derr = srv.openRelayedEndpointFrame(gap, principal); verdict != relayedOpenFault {
		t.Fatalf("authentic gap at seq 9: verdict=%v err=%v; want relayedOpenFault (channel dies)", verdict, derr)
	}
	if !isL3LinkFault(derr) {
		t.Fatalf("gap returned %T (%v), want a typed l3LinkFault so the caller cannot mistake it for a frame drop", derr, derr)
	}

	// (4) THE v0 FLOOR IS UNTOUCHED. With NO record for this principal, the
	// same fleet-sealed bytes open exactly as they did before this unit — a
	// peer that negotiated nothing is still admitted, and its row still says v0.
	if _, verdict, derr = srv.openRelayedEndpointFrame(fleet, "relay/p3161-r1/ch8"); verdict != relayedOpenOK {
		t.Fatalf("v0 floor for a channel with no L3 record: verdict=%v err=%v; want opened under the fleet key", verdict, derr)
	}
	// The row a plaintext relayed peer produces: the floor names itself v0 while
	// the fleet token is the key, which is the visibility P31-12D §7.2 added.
	// Liveness is part of the rule — AgentPayloadSeal refuses to promote a record
	// whose transport is gone — so both channels get a conn, exactly as the
	// admission path installs one.
	srv.mu.Lock()
	srv.conns["relay/p3161-r1/ch8"] = &p3156Conn{}
	srv.conns[principal] = &p3156Conn{}
	srv.mu.Unlock()
	if got := srv.AgentPayloadSeal("relay/p3161-r1/ch8"); got != PayloadSealV0 {
		t.Fatalf("v0 floor row: payload_seal = %q, want %q (a relayed peer with no L3 record is fleet-sealed, not v1)", got, PayloadSealV0)
	}
	if got := srv.AgentPayloadSeal(principal); got != PayloadSealV1 {
		t.Fatalf("L3 row: payload_seal = %q, want %q (a record exists, so the row must not read v0)", got, PayloadSealV1)
	}
}

// TestP3161_RelayedEndpointRecordUnderEitherChannelName is the two-name cell.
//
// A relayed channel is named twice before its first frame opens: the P31-23A
// principal (relay/<link>/ch<n>) at admission, and the composed id
// (relay/<link>/<name>) once the agent_info has been read. Wherever a future
// handshake records the L3 session, the dispatch must FIND it — a lookup that
// asked only the other name would run the fleet-token floor while a per-agent
// record existed for the very channel being served, which is a silent
// downgrade wearing the v0 floor's clothes.
func TestP3161_RelayedEndpointRecordUnderEitherChannelName(t *testing.T) {
	const principal = "relay/p3161-r2/ch4"
	const composed = "relay/p3161-r2/p3161-victim"
	// P31-62 §2.3 / M6: 0, for the same reason as the cell above. The
	// assertions here (verdict, opened name, fleet-token drop) are untouched.
	const chanID = uint32(0)

	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.SetE2E("test-token", true)
	keys := p3156Keys(t)
	srv.recordL3Session(composed, keys, chanID, "", nil)

	sealed, err := session.SealL3(keys.AgentKey(), composed, chanID, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo("p3161-victim"))
	if err != nil {
		t.Fatalf("seal agent frame: %v", err)
	}
	// The dispatch is handed the principal FIRST (that is the order the arrival
	// branch has), so the second name is the one that must resolve.
	f, verdict, derr := srv.openRelayedEndpointFrame(sealed, principal, composed)
	if derr != nil || verdict != relayedOpenOK {
		t.Fatalf("record under the composed id, principal asked first: verdict=%v err=%v; want opened (a live record must win over the fleet floor)", verdict, derr)
	}
	if f.Info.Name != "p3161-victim" {
		t.Fatalf("opened frame named %q, want the sealed agent_info", f.Info.Name)
	}
	// And the fleet token still does not open it: the record exists under one of
	// the channel's names, so the floor is not reachable for this channel.
	fleet, err := p3151SealUnder(t, "test-token")
	if err != nil {
		t.Fatalf("seal under the fleet token: %v", err)
	}
	if _, verdict, _ = srv.openRelayedEndpointFrame(fleet, principal, composed); verdict != relayedOpenL3Drop {
		t.Fatalf("fleet-sealed frame, record under the composed id: verdict=%v; want relayedOpenL3Drop", verdict)
	}
}
