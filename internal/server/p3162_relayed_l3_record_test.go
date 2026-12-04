package server

// P31-62 STEPS 1, 2 and 5 — THE RELAYED CHANNEL'S L3 RECORD.
//
// Three cells, each written so the mutation named in the design flips it RED.
// A cell that no defect can break is a comment with a signature.
//
//	RecordCarriesBothIds            the record's AAD id is the BARE name, and the
//	                                composed id must NOT open a frame sealed
//	                                against the bare one (tag, not seq)
//	RecordKeyedByComposedIdAtHandshake
//	                                the record is keyed relay/<link>/<name> and
//	                                nothing lives under the bare name, BEFORE any
//	                                registration; two links carrying one name are
//	                                two records, and a second channel claiming a
//	                                recorded name is refused by code
//	RelayedAADChannelIsZero         the AAD's channel_id is 0 on a relayed
//	                                session — a record that carried the channel
//	                                number must not open the agent's frame
//
// WHY THE SEAM AND NOT A LIVE RELAYED SOCKET. The offer's transport on a
// relayed channel (the virtual-conn shim, the handshaking phase, the goroutine
// that runs negotiateSealedHandshake) is P31-62 Step 3 and is not in this
// change. These cells drive the record's own contract — the composition, the
// two ids, the collision rule — which is exactly what Steps 1, 2 and 5 decide,
// and they drive it through the same writer Step 3's shim calls. When Step 3
// lands, TestP3162_RelayedAgentNegotiatesL3 is the cell that proves the wire;
// nothing here has to move for it.

import (
	"errors"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/session"
)

// p3162Hello is the offer a relayed agent sends, reduced to the facts the
// record is composed from: the name it sealed against.
func p3162Hello(name string) secHelloFrame {
	return secHelloFrame{Type: secFrameHello, AgentID: name}
}

// TestP3162_RecordCarriesBothIds — STEP 1.
//
// The record is keyed by the composed id and carries the BARE id for the AAD.
// The two halves are both load-bearing:
//
//	positive — a frame the agent sealed with its own name (cfg.Name, the only id
//	           it can build) OPENS against a record keyed by the composed id;
//	negative — the same keys sealing the same body under the COMPOSED id does
//	           NOT open: if it did, the addressable id would also be a valid AAD
//	           and a frame could be replayed across the two spellings.
//
// The negative half is delivered at seq 2, a seq the ledger EXPECTS, so the
// refusal it produces is the GCM tag and not a seq fault. A cell that accepted
// either kind of error would pass over a ledger that had drifted.
//
// MUTATION: pass rec.agentID to OpenL3 instead of rec.aadID → the positive half
// fails its tag and this cell goes red.
func TestP3162_RecordCarriesBothIds(t *testing.T) {
	const (
		link = "p3162-r1"
		bare = "p3162-victim"
	)
	composed := relayedL3ID(link, bare)

	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	keys := p3156Keys(t)
	srv.recordL3Session(composed, keys, 0, bare, nil)

	rec := srv.l3Session(composed)
	if rec == nil {
		t.Fatalf("no record under the composed id %q", composed)
	}
	if rec.agentID != composed {
		t.Fatalf("record agentID = %q, want the composed id %q (the map key and the log keep the addressable id)", rec.agentID, composed)
	}
	if rec.aadID != bare {
		t.Fatalf("record aadID = %q, want the bare name %q — the AAD must carry the id the AGENT sealed against", rec.aadID, bare)
	}

	body := p3161AgentInfo(bare)

	// (1) POSITIVE: sealed against the bare name, exactly as internal/agent does.
	sealed, err := session.SealL3(keys.AgentKey(), bare, 0, 1,
		session.DirC2S, session.L3OriginAgent, body)
	if err != nil {
		t.Fatalf("seal with the bare id: %v", err)
	}
	plain, l3, derr := srv.decryptAgentPayloadL3(composed, sealed)
	if derr != nil || !l3 {
		t.Fatalf("a frame sealed with the bare id must open against the composed record (l3=%v): %v", l3, derr)
	}
	if string(plain) != string(body) {
		t.Fatalf("opened plaintext = %q, want %q", plain, body)
	}

	// (2) NEGATIVE: the SAME keys, sealed against the COMPOSED id, at a seq the
	// ledger expects. It must fail the tag — the composed id is not an AAD any
	// agent can produce, and accepting it would make the addressable id a
	// second valid spelling.
	wrong, err := session.SealL3(keys.AgentKey(), composed, 0, 2,
		session.DirC2S, session.L3OriginAgent, body)
	if err != nil {
		t.Fatalf("seal with the composed id: %v", err)
	}
	_, l3, derr = srv.decryptAgentPayloadL3(composed, wrong)
	if derr == nil {
		t.Fatal("a frame sealed against the composed id opened — the record's agentID is being used as the AAD")
	}
	if !l3 {
		t.Fatalf("the refusal did not come from the L3 dispatch: %v", derr)
	}
	if isL3LinkFault(derr) {
		t.Fatalf("the composed-id frame failed the LINK (%v); it must fail its tag and leave the channel alone — a tag failure at the expected seq is a forgery, not a desync", derr)
	}
	if !errors.Is(derr, session.ErrL3Rejected) {
		t.Fatalf("composed-id frame refused with %v, want session.ErrL3Rejected (tag)", derr)
	}
}

// TestP3162_RecordKeyedByComposedIdAtHandshake — STEP 2.
//
// The key is composed where the link is known and BEFORE registration, so the
// record a registering channel is served from is the one its own handshake
// wrote. Three things follow, and all three are asserted because each can be
// broken independently:
//
//	(a) the composed id holds the record and the BARE name holds nothing — a
//	    record under the bare name is the collision E1 describes, two links
//	    overwriting one principal;
//	(b) two links carrying the same bare name are TWO records (E1's cell): the
//	    composed id is unique by construction, the bare name is not;
//	(c) a second channel claiming an already-recorded composed id is REFUSED by
//	    name, and the first channel's record — keys AND ledger — is untouched.
//
// "Before registration" is asserted negatively: no conns entry and no registry
// row exists for the composed id. That is the ordering that matters, because a
// record installed after registration would leave the first inbound frame of
// the channel served by the fleet-token floor.
//
// MUTATION: key by hello.AgentID → the second link's record collides with the
// first, part (b) goes red, and the bare-name assertion in (a) goes red with it.
func TestP3162_RecordKeyedByComposedIdAtHandshake(t *testing.T) {
	const bare = "p3162-twolink"

	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	hello := p3162Hello(bare)

	// (a) link A: the record lands under the composed id, before registration.
	composedA, err := srv.recordRelayedL3Session("p3162-link-a", hello, p3156Keys(t), nil)
	if err != nil {
		t.Fatalf("record link A: %v", err)
	}
	if want := "relay/p3162-link-a/" + bare; composedA != want {
		t.Fatalf("composed id = %q, want %q", composedA, want)
	}
	recA := srv.l3Session(composedA)
	if recA == nil {
		t.Fatalf("no record under %q after the handshake facts were recorded", composedA)
	}
	if recA.aadID != bare {
		t.Fatalf("record aadID = %q, want the bare name %q", recA.aadID, bare)
	}
	if srv.l3Session(bare) != nil {
		t.Fatalf("a record exists under the BARE name %q — the AAD id is being used as the map key, which is the two-link collision", bare)
	}
	// BEFORE registration: nothing is addressable yet.
	srv.mu.RLock()
	_, conned := srv.conns[composedA]
	srv.mu.RUnlock()
	if conned {
		t.Fatalf("a conns entry exists for %q before any registration", composedA)
	}
	for _, row := range srv.registry.ListAgents() {
		if row.AgentID == composedA {
			t.Fatalf("a registry row exists for %q before any registration", composedA)
		}
	}

	// (b) link B, same bare name, different keys: a SECOND principal.
	keysB := p3156Keys(t)
	composedB, err := srv.recordRelayedL3Session("p3162-link-b", hello, keysB, nil)
	if err != nil {
		t.Fatalf("record link B: %v — two links carrying one name are two principals and must not collide", err)
	}
	if composedB == composedA {
		t.Fatalf("both links composed to %q", composedA)
	}
	recB := srv.l3Session(composedB)
	if recB == nil {
		t.Fatalf("link B's record is missing: keying by the bare name would have overwritten link A")
	}
	if recA.keys != recB.keys {
		// Expected: two links, two handshakes, two key sets. Documented so a
		// future refactor that shared one key set across links is visible here.
		t.Logf("link A and link B hold distinct key sets (as designed: one handshake per channel)")
	}
	if srv.l3Session(composedA) == nil {
		t.Fatal("link A's record disappeared when link B recorded — the map key is not the composed id")
	}

	// (c) a SECOND channel on link A claiming the same name is refused by code,
	// and link A's live record keeps its keys and its ledger.
	secondKeys := p3156Keys(t)
	_, cerr := srv.recordRelayedL3Session("p3162-link-a", hello, secondKeys, nil)
	if cerr == nil {
		t.Fatal("a second channel claiming an already-recorded composed id was installed — it would reset the first channel's keys and ledger under a live session")
	}
	var fr *ForwardRefusalError
	if !errors.As(cerr, &fr) || fr.Code != RefusalRelayChannelAlreadySealed {
		t.Fatalf("collision refused with %v, want code %s", cerr, RefusalRelayChannelAlreadySealed)
	}
	if got := srv.l3Session(composedA); got == nil || got.keys != recA.keys {
		t.Fatal("the collision replaced link A's live record (keys changed or record gone)")
	}

	// And the surviving record still serves its own agent: seq 1 opens, which a
	// reset ledger or replaced keys would refuse.
	sealed, serr := session.SealL3(recA.keys.AgentKey(), bare, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(bare))
	if serr != nil {
		t.Fatalf("seal against link A's record: %v", serr)
	}
	if _, _, derr := srv.decryptAgentPayloadL3(composedA, sealed); derr != nil {
		t.Fatalf("link A's first honest frame was refused after the collision: %v", derr)
	}
}

// TestP3162_RelayedAADChannelIsZero — STEP 5.
//
// A relayed session's AAD channel_id is 0, on both sides, because the agent
// cannot learn its relay channel number (M6) and a number the relay supplies is
// a number the adversary chooses — not a binding. What binds is the KEY: one
// channel runs one handshake.
//
// THE CELL IS DELIBERATELY NEGATIVE. It records a session that carried the
// channel number (the shape a coder reaches for when "the AAD must bind the
// channel" sounds right) and asserts the agent's frame — sealed with 0, which
// is the only value it can produce — does NOT open. So the cell is RED-in-the-
// sense-that-matters if the recorded channel id ever comes from vc.channelID:
// the assertion is on the design, not on the code's convenience.
//
// MUTATION: record with chanID (i.e. pass the channel number instead of 0) →
// the frame opens, and this cell fails saying so.
func TestP3162_RelayedAADChannelIsZero(t *testing.T) {
	const (
		link   = "p3162-r5"
		bare   = "p3162-chanzero"
		chanNo = uint32(7)
	)
	composed := relayedL3ID(link, bare)
	keys := p3156Keys(t)

	// What the agent can produce: channel_id 0, its own name, seq 1.
	agentFrame, err := session.SealL3(keys.AgentKey(), bare, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(bare))
	if err != nil {
		t.Fatalf("seal the agent's first frame: %v", err)
	}

	// (1) THE DESIGN: the record carries 0, so the agent's frame opens.
	good := NewServer("", "test-token", t.TempDir()+"/registry.json")
	goodId, gerr := good.recordRelayedL3Session(link, p3162Hello(bare), keys, nil)
	if gerr != nil {
		t.Fatalf("record through the relayed writer: %v", gerr)
	}
	if rec := good.l3Session(goodId); rec == nil || rec.channelID != 0 {
		t.Fatalf("relayed record channelID = %v, want 0 (the agent cannot learn its channel number)", rec)
	}
	if _, l3, derr := good.decryptAgentPayloadL3(goodId, agentFrame); derr != nil || !l3 {
		t.Fatalf("the agent's first L3 frame must open at a relayed record with channelID 0 (l3=%v): %v", l3, derr)
	}

	// (2) THE MUTANT SHAPE, asserted as a design fact: a record that carried the
	// channel number refuses that very frame. If this half ever passes, the
	// written channel id is coming from the wire and the binding is advisory.
	bad := NewServer("", "test-token", t.TempDir()+"/registry.json")
	bad.recordL3Session(composed, keys, chanNo, bare, nil)
	if _, _, derr := bad.decryptAgentPayloadL3(composed, agentFrame); derr == nil {
		t.Fatalf("a record with channelID=%d opened the agent's channelID=0 frame — the relayed AAD's channel field is being taken from the channel instead of fixed at 0 (M6)", chanNo)
	} else if isL3LinkFault(derr) {
		t.Fatalf("the channel-number record failed the LINK (%v); the AAD mismatch must be a tag failure and must not tear down a channel", derr)
	}
}
