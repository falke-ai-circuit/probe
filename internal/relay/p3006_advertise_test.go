package relay

// P30-06 F1/F2 — the producer cells. Each one reads what the real producer
// emits, not a claim written in the receiving shape.
//
// F1 was: advertisedSnapshot parsed agent_id / agent.id / top-level name, none
// of which any agent sends, so every channel was skipped and the advertised set
// was empty for every real client. The frame below is built the way an agent
// builds it (internal/agent/agent.go:592-604): an AgentInfo marshalled into a
// protocol.Envelope.Result.
//
// F2 was: `json:"advertised_children,omitempty"` erased the empty slice, making
// "advertises nothing" and "too old to advertise" the same bytes.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p3006AgentFirstFrame is the first message a real agent sends, produced from
// the production types — no hand-written JSON.
func p3006AgentFirstFrame(t *testing.T, name string) []byte {
	t.Helper()
	info, err := json.Marshal(protocol.AgentInfo{
		Name:            name,
		Version:         "1.20.4",
		OS:              "linux",
		Arch:            "amd64",
		Mode:            "outbound",
		ProtocolVersion: "2",
		Capabilities:    []string{"exec", "filesystem"},
	})
	if err != nil {
		t.Fatalf("marshal AgentInfo: %v", err)
	}
	frame, err := json.Marshal(protocol.Envelope{
		ID:     "agent-info",
		Type:   "agent_info",
		Result: info,
	})
	if err != nil {
		t.Fatalf("marshal Envelope: %v", err)
	}
	return frame
}

// p3006RelayWithClients builds a relay with the given clients attached through
// the same container a live channel is held in (ChannelMap → *Channel), each
// carrying the first frame it actually sent.
func p3006RelayWithClients(t *testing.T, relayID string, names ...string) *Relay {
	t.Helper()
	r := New(Config{
		UpstreamURL:        "ws://127.0.0.1:1/ws",
		Token:              "test-token",
		RelayID:            relayID,
		AllowAnyDownstream: true,
	})
	for _, name := range names {
		ch := r.channels.Alloc(nil, nil)
		ch.FirstFrame = p3006AgentFirstFrame(t, name)
	}
	return r
}

// TestP3006_RealClientFirstFrameIsAdvertised is F1's covering cell. It goes RED
// if advertisedSnapshot reads any shape other than .result.name: with the old
// parse, the set is empty and the client never appears.
func TestP3006_RealClientFirstFrameIsAdvertised(t *testing.T) {
	const (
		relayID = "radxa-relay"
		client  = "local-only-sensor"
	)
	r := p3006RelayWithClients(t, relayID, client)

	snap := r.advertisedSnapshot()
	if len(snap) != 1 {
		t.Fatalf("advertisedSnapshot = %d entries (%+v), want 1 — a real client's first frame must be readable", len(snap), snap)
	}
	// The receiver names a relayed client relay/<relayID>/<name> (relay_ws.go),
	// and dedupes advertised children against live channel children BY ID. A
	// bare name here would render every client twice.
	wantID := "relay/" + relayID + "/" + client
	if snap[0].ID != wantID {
		t.Errorf("advertised id = %q, want %q (the receiver's own id convention)", snap[0].ID, wantID)
	}
	if snap[0].Forwarded {
		t.Errorf("advertised child %q forwarded = true, want false — attachment, not routing", snap[0].ID)
	}
}

// TestP3006_UnparseableFirstFrameIsSkipped: a channel whose first frame is not
// an AgentInfo envelope yields no child. An invented id would be a claim about a
// client the relay cannot identify.
func TestP3006_UnparseableFirstFrameIsSkipped(t *testing.T) {
	r := p3006RelayWithClients(t, "r1")
	ch := r.channels.Alloc(nil, nil)
	ch.FirstFrame = []byte(`{"id":"x","type":"exec","params":{"command":"ls"}}`)

	if snap := r.advertisedSnapshot(); len(snap) != 0 {
		t.Fatalf("advertisedSnapshot = %+v, want empty for a non-registration first frame", snap)
	}
}

// TestP3006_EmptyAdvertisementIsOnTheWire is F2's producer cell: a relay with no
// clients must emit the key with an empty array. `omitempty` erased exactly
// this, so the receiver could not tell "advertises nothing" from "too old".
func TestP3006_EmptyAdvertisementIsOnTheWire(t *testing.T) {
	r := p3006RelayWithClients(t, "quiet-relay")
	snap := r.advertisedSnapshot()
	if snap == nil {
		t.Fatalf("advertisedSnapshot returned nil; a fresh relay's claim is an EMPTY SET, not no claim")
	}

	reg := ControlMessage{
		Type:     "relay_register",
		RelayID:  "quiet-relay",
		Metadata: &RelayMetadata{Version: "1.20.4", HostID: "host-x", Advertised: snap},
	}
	wire, err := json.Marshal(reg)
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	var decoded struct {
		Metadata map[string]json.RawMessage `json:"metadata"`
	}
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatalf("decode registration: %v", err)
	}
	raw, present := decoded.Metadata["advertised_children"]
	if !present {
		t.Fatalf("advertised_children ABSENT from a registration that claims zero: %s", wire)
	}
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Fatalf("advertised_children = %s, want [] (an explicit claim of zero)", raw)
	}
}

// TestP3006_OldRelayOmitsTheField: absence must still be expressible. A peer
// that builds its metadata without the field (pre-P30-01 binary) sends no key;
// nil is the only value that does that, and the receiver reads it as no claim.
func TestP3006_OldRelayOmitsTheField(t *testing.T) {
	wire, err := json.Marshal(RelayMetadata{Version: "1.19.9"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	raw, present := decoded["advertised_children"]
	if present && strings.TrimSpace(string(raw)) != "null" {
		t.Fatalf("nil advertisement = %s, want null/absent — a peer with no claim must not assert one", raw)
	}
}
