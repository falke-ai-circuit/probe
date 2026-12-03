package server

// P31-23A — the blind hop's own cells.
//
// The unit removes the decrypt from the relayed channel path (relay_ws.go) and
// re-homes the identity the six consumers were fed from it. These cells pin the
// four things that can silently go wrong when that is done:
//
//	(a) the sealed bytes stop being opaque — something parses them anyway;
//	(b) the hop mints a local identity for a channel it cannot read;
//	(c) the F3 deny question stops firing for a relayed arrival (the hole the
//	    closure shipped two units ago, reopened by a blind hop that does not
//	    re-home it);
//	(d) a channel this hop can neither read nor carry is admitted and then
//	    silently drops, instead of being refused by name.
//
// Cell 3 is the acceptance cell: it drives a SEALED payload through a real
// relay channel while a deny list is in force and requires a named
// FORWARD_AGENT_REVOKED refusal with nothing registered. It goes RED when the
// deny question is un-homed from the blind path (measured: wt-blind, deny gate
// removed — see the artefact) and GREEN with the gate in place.

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3123aSealedAgentInfo seals an agent-info envelope with the fleet token, the
// way an E2E-active agent's first channel frame arrives. The hop must never be
// able to open this — that is the premise of every cell below.
func p3123aSealedAgentInfo(t *testing.T, name string) []byte {
	t.Helper()
	mgr := crypto.NewManager("test-token", true)
	info, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-blind", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "blind-reg", Type: "agent_info", Result: info})
	sealed, err := mgr.Encrypt(env)
	if err != nil {
		t.Fatalf("seal agent_info: %v", err)
	}
	if json.Valid(sealed) {
		t.Fatalf("sealed payload is valid JSON — the cell would not prove opacity")
	}
	return sealed
}

// p3123aOpen opens one relay channel on an already-registered relay socket.
func p3123aOpen(t *testing.T, conn *websocket.Conn, magic byte, chanID uint32) {
	t.Helper()
	open, _ := json.Marshal(map[string]interface{}{
		"type": "channel_open", "channel_id": chanID, "relay_id": "x",
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(magic, 0, open)); err != nil {
		t.Fatalf("send channel_open %d: %v", chanID, err)
	}
}

// ---------------------------------------------------------------------------
// (a) the sealed payload is forwarded as the SAME bytes — never decoded
// ---------------------------------------------------------------------------

// TestP3123A_BlindHopForwardsOpaqueBytes proves the payload path carries raw
// bytes, not a decoded AgentInfo: the bytes handed to the upstream registration
// are byte-identical to the ones that arrived, and the id handed with them is
// the channel principal, not a name.
func TestP3123A_BlindHopForwardsOpaqueBytes(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	// relay_all so this hop carries the channel instead of terminating it.
	srv.SetForwardDefaultAll(true)
	srv.SetForwarderID("blind-hop")

	var gotID string
	var gotFirst []byte
	forwardArrivalFn = func(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error) {
		gotID = agentID
		gotFirst = append([]byte(nil), first...)
		return &ForwardedLink{Agent: agentID, Via: "test-uplink"}, nil
	}
	defer func() { forwardArrivalFn = nil }()

	const relayID = "blind-fwd"
	conn := p3120RelayRegistration(t, ts, 0x61, relayID)
	defer conn.Close()

	sealed := p3123aSealedAgentInfo(t, "opaque-agent")
	p3123aOpen(t, conn, 0x61, 9)
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x61, 9, sealed)); err != nil {
		t.Fatalf("send sealed first frame: %v", err)
	}

	p2104Wait(t, "blind admission to forward the channel", func() bool { return gotFirst != nil })

	want := blindChannelPrincipal(relayID, 9)
	if gotID != want {
		t.Fatalf("forwarded id = %q, want the channel principal %q — an id derived from the payload is a name the relay minted", gotID, want)
	}
	if len(gotFirst) != len(sealed) {
		t.Fatalf("forwarded %d bytes, arrived %d — the payload was re-encoded, not carried", len(gotFirst), len(sealed))
	}
	for i := range sealed {
		if gotFirst[i] != sealed[i] {
			t.Fatalf("forwarded byte %d differs (0x%02x vs 0x%02x) — the hop did not carry the sealed frame verbatim", i, gotFirst[i], sealed[i])
		}
	}
	t.Logf("carried %d sealed bytes verbatim as %s", len(gotFirst), gotID)
}

// ---------------------------------------------------------------------------
// (b) no local identity is held for a channel the hop cannot read
// ---------------------------------------------------------------------------

func TestP3123A_BlindChannelHoldsNoLocalIdentity(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	srv.SetForwardDefaultAll(true)
	srv.SetForwarderID("blind-hop")
	forwardArrivalFn = func(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error) {
		return &ForwardedLink{Agent: agentID, Via: "test-uplink"}, nil
	}
	defer func() { forwardArrivalFn = nil }()

	const (
		relayID = "blind-noident"
		chanID  = uint32(4)
		agent   = "should-not-be-known"
	)
	conn := p3120RelayRegistration(t, ts, 0x62, relayID)
	defer conn.Close()
	p3123aOpen(t, conn, 0x62, chanID)
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x62, chanID, p3123aSealedAgentInfo(t, agent))); err != nil {
		t.Fatalf("send sealed first frame: %v", err)
	}

	principal := blindChannelPrincipal(relayID, chanID)
	p2104Wait(t, "the channel's principal to be admitted", func() bool {
		_, ok := srv.relayRouteFor(principal)
		return ok
	})

	// The registry must carry NOTHING named for this channel: not the sealed
	// name, and not the composed spelling built from it.
	for _, id := range []string{
		agent,
		"relay/" + relayID + "/" + agent,
	} {
		for _, rec := range srv.registry.ListAgents() {
			if rec.AgentID == id || rec.Name == agent {
				t.Fatalf("the hop registered %q (row %q) from bytes it cannot read", rec.AgentID, rec.Name)
			}
		}
	}
	// And the state it DOES hold is the channel, with an empty bare name.
	srv.relayMu.RLock()
	rs := srv.relays[relayID]
	srv.relayMu.RUnlock()
	if rs == nil {
		t.Fatal("relay session vanished")
	}
	rs.channelsMu.RLock()
	vc := rs.channels[chanID]
	rs.channelsMu.RUnlock()
	if vc == nil {
		t.Fatal("channel entry missing")
	}
	if vc.agentID != principal {
		t.Fatalf("vc.agentID = %q, want %q", vc.agentID, principal)
	}
	if vc.bareName != "" {
		t.Fatalf("vc.bareName = %q — the hop recorded a name it never read", vc.bareName)
	}
	if vc.sink == nil {
		t.Fatal("blind channel has no sink: its bytes would go nowhere")
	}
	t.Logf("hop holds: agentID=%q bareName=%q sink!=nil (no name, no version/os/arch, no mint record)", vc.agentID, vc.bareName)
}

// ---------------------------------------------------------------------------
// (c) ACCEPTANCE — the F3 deny question fires for a relayed sealed arrival
// ---------------------------------------------------------------------------

// TestP3123A_SealedChannelRefusedWhileDenyListInForce is the acceptance cell.
//
// Before this unit a sealed relayed channel was DECRYPTED, so the F3 question
// could be asked about the decrypted name. With the decrypt gone, the question
// has no local name to ask about — so it must be answered by the one fact the
// hop does have: it cannot name the peer, and while a deny list is in force it
// therefore cannot prove the arrival is not the revoked agent. DENIED, by name.
//
// RED when the gate is removed (measured in wt-blind): the channel is admitted
// blind and the revoked agent's bytes are carried. GREEN here.
func TestP3123A_SealedChannelRefusedWhileDenyListInForce(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	srv.SetForwardDefaultAll(true)
	srv.SetForwarderID("blind-hop")

	// A deny list in force. The entry need not be the arriving agent's name —
	// the point is that the hop cannot check ANY name it cannot read.
	p3120Deny(t, srv, "some-revoked-agent")

	forwarded := false
	forwardArrivalFn = func(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error) {
		forwarded = true
		return &ForwardedLink{Agent: agentID, Via: "test-uplink"}, nil
	}
	defer func() { forwardArrivalFn = nil }()

	const (
		relayID = "blind-deny"
		chanID  = uint32(11)
	)
	conn := p3120RelayRegistration(t, ts, 0x63, relayID)
	defer conn.Close()
	p3123aOpen(t, conn, 0x63, chanID)
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x63, chanID, p3123aSealedAgentInfo(t, "some-revoked-agent"))); err != nil {
		t.Fatalf("send sealed first frame: %v", err)
	}

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != RefusalAgentRevoked {
		t.Fatalf("refusal code = %v, want %s", ctrl["code"], RefusalAgentRevoked)
	}
	if got, _ := ctrl["channel_id"].(float64); uint32(got) != chanID {
		t.Fatalf("refusal channel_id = %v, want %d", ctrl["channel_id"], chanID)
	}
	if forwarded {
		t.Fatal("the revoked channel was forwarded upstream — the F3 deny hole is open on the blind path")
	}
	principal := blindChannelPrincipal(relayID, chanID)
	if _, ok := srv.relayRouteFor(principal); ok {
		t.Fatalf("%s holds a route after a refusal — the channel is still addressable", principal)
	}
	t.Logf("refused by name: %v", ctrl["reason"])
}

// ---------------------------------------------------------------------------
// (d) a sealed channel this hop can neither read nor carry is refused by name
// ---------------------------------------------------------------------------

func TestP3123A_SealedChannelWithoutUplinkRefusedByName(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()
	// No uplink and no policy: this hop is a chain root and holds no key.

	const (
		relayID = "blind-root"
		chanID  = uint32(12)
	)
	conn := p3120RelayRegistration(t, ts, 0x64, relayID)
	defer conn.Close()
	p3123aOpen(t, conn, 0x64, chanID)
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x64, chanID, p3123aSealedAgentInfo(t, "unreadable"))); err != nil {
		t.Fatalf("send sealed first frame: %v", err)
	}

	ctrl := p2104ReadControl(t, conn)
	if ctrl["code"] != "E2E_KEY_REQUIRED" {
		t.Fatalf("refusal code = %v, want E2E_KEY_REQUIRED — a hop that cannot read a channel must refuse it by name", ctrl["code"])
	}
	principal := blindChannelPrincipal(relayID, chanID)
	if _, ok := srv.relayRouteFor(principal); ok {
		t.Fatalf("%s is routed after a refusal", principal)
	}
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == principal {
			t.Fatalf("%s registered despite the hop holding no key", principal)
		}
	}
}

// ---------------------------------------------------------------------------
// (e) the cleartext path keeps every consumer it had
// ---------------------------------------------------------------------------

func TestP3123A_CleartextPathStillRegistersByName(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "clear-path"
		bare    = "clear-agent"
	)
	conn := p3120RelayRegistration(t, ts, 0x65, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x65, 6, bare)

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "cleartext relayed registration", func() bool { return p2104RegistryHas(srv, composed) })
	if _, ok := srv.relayRouteFor(composed); !ok {
		t.Fatalf("%s registered without a route", composed)
	}
	if _, ok := srv.relayRouteFor(bare); !ok {
		t.Fatalf("%s is not addressable by its published name — setRelayRoute lost its second key", bare)
	}
}

// ---------------------------------------------------------------------------
// (f) the SECOND admission site takes the id from the channel, not the payload
// ---------------------------------------------------------------------------

// TestP3123A_SecondAdmissionSiteCannotMintFromPayload proves processAgentMessage
// no longer promotes a name out of an envelope into an identity. Before this
// unit a later agent_info either replaced the channel's id with info.Name or
// minted relay-agent-<ms>; both made the payload an identity source.
func TestP3123A_SecondAdmissionSiteCannotMintFromPayload(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const (
		relayID = "second-site"
		bare    = "admitted-name"
		imposter = "imposter-name"
	)
	conn := p3120RelayRegistration(t, ts, 0x66, relayID)
	defer conn.Close()
	p3120OpenChannel(t, conn, 0x66, 8, bare)

	composed := relayIDPrefix + relayID + "/" + bare
	p2104Wait(t, "channel admission", func() bool { return p2104RegistryHas(srv, composed) })

	// A second agent_info claiming a different name.
	info, _ := json.Marshal(protocol.AgentInfo{Name: imposter, Version: "v2", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "second", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x66, 8, env)); err != nil {
		t.Fatalf("send second agent_info: %v", err)
	}
	time.Sleep(150 * time.Millisecond)

	for _, id := range []string{imposter, relayIDPrefix + relayID + "/" + imposter} {
		if p2104RegistryHas(srv, id) {
			t.Fatalf("a later envelope minted the id %q — identity still comes from the payload", id)
		}
	}
	for _, rec := range srv.registry.ListAgents() {
		if len(rec.AgentID) > 12 && rec.AgentID[:12] == "relay-agent-" {
			t.Fatalf("a nameless envelope minted %q", rec.AgentID)
		}
	}
	// The channel's own principal still owns the row.
	if !p2104RegistryHas(srv, composed) {
		t.Fatalf("%s lost its row to a later envelope", composed)
	}
}

// p3130Note records, in-tree, that the brief's "P3130 revoke cells" do not
// exist in this worktree: the revoke/deny acceptance cells at this base are
// P3120 (relayed deny), P3122 (claim inert), P3132 (name shape), P3133
// (real-relay refusal) and P3135 (nameless direct). They are the set run for
// acceptance 6.
var _ = httptest.NewRecorder
