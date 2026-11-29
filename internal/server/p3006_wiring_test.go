package server

// P30-06 F3/F5 — the wiring cells.
//
// F3: deleting `nf.SetHostID(s.ownHostID())` in forward_policy.go left the whole
// TestP3001 set green (measured at d41efc1: 9/9 PASS, ok 0.192s). The call is
// what makes a forwarder link provable as this box, so it needs a cell that goes
// red when it is removed. A struct-literal readback cannot do that: it would
// assert a field the test itself set. This cell drives the real path —
// uplinkForward() creates the forwarder, an agent arrival forwards through it,
// the registration crosses a real socket — and reads the host_id the UPSTREAM
// received.
//
// F5: the cap existed only on the dead advertised_children frame. This cell
// registers a peer claiming more children than the limit over a real /ws socket
// and asserts what topology renders.

import (
	"net/http/httptest"
	"testing"
)

// TestP3006_ForwarderWiringDeclaresHostID is F3's covering cell.
//
// Path: SetUplinkForwardTarget → forwardArrival → uplinkForward() (where the
// wiring line lives) → ForwardAgent → connect() → relay_register carrying
// ForwardMetadata{HostID} → the upstream session's metadata.
//
// RED when `nf.SetHostID(s.ownHostID())` is deleted: the upstream records an
// empty host_id and mergeProof has nothing to compare.
func TestP3006_ForwarderWiringDeclaresHostID(t *testing.T) {
	up, upTS, upCleanup := p2104Server(t)
	defer upCleanup()
	down, downTS, downCleanup := p2104Server(t)
	defer downCleanup()

	down.SetUplinkForwardTarget(upTS.URL, "test-token")
	down.SetForwarderID("p3006-ds")
	down.SetForwardPolicy("agent-p3006", PolicyRelay)

	conn := p2104DialAgent(t, downTS, "agent-p3006")
	defer conn.Close()

	// The client's own registration arriving upstream is the proof the forward
	// link exists and completed its registration handshake.
	p2104Wait(t, "upstream registration of the forwarded client", func() bool {
		return p2104RegistryHas(up, "relay/p3006-ds/agent-p3006")
	})

	// Read the claim the UPSTREAM recorded for this link. It crossed a socket
	// and a JSON encode/decode; it is not a field on the test's own struct.
	var got string
	p2104Wait(t, "upstream host_id for the forwarder link", func() bool {
		up.relayMu.RLock()
		defer up.relayMu.RUnlock()
		rs := up.relays["p3006-ds"]
		if rs == nil || rs.metadata == nil {
			return false
		}
		got = rs.metadata.HostID
		return got != ""
	})

	want := down.ownHostID()
	if want == "" {
		t.Fatalf("ownHostID() is empty; this cell needs a comparable claim")
	}
	if got != want {
		t.Fatalf("upstream recorded host_id=%q for the forwarder link, want %q — the SetHostID wiring is not on the live path", got, want)
	}
}

// TestP3006_RegistrationCapIsEnforced is F5's covering cell: a peer claiming
// more children than maxAdvertisedChildren must not render them all, and must
// still read as a peer that advertises (the claim survives — truncated and
// logged — rather than being downgraded to "too old to advertise").
func TestP3006_RegistrationCapIsEnforced(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	over := maxAdvertisedChildren + 500
	adv := make([]AdvertisedChild, 0, over)
	for i := 0; i < over; i++ {
		id := "local-" + itoaP3006(i)
		adv = append(adv, AdvertisedChild{ID: id, Name: id, Forwarded: false})
	}
	if len(adv) != over {
		t.Fatalf("built %d entries, want %d", len(adv), over)
	}

	conn := p3001RegisterRelay(t, srv, ts, "greedy-relay", "host-greedy", adv, true)
	defer conn.Close()

	nodes, _ := p3001Topology(t, srv)
	n := p3001NodeByID(nodes, "greedy-relay")
	if n == nil {
		t.Fatalf("node missing; nodes=%v", p3001IDs(nodes))
	}
	if kids := p3001ChildIDs(n); len(kids) != maxAdvertisedChildren {
		t.Fatalf("rendered %d children from a %d-entry claim, want the cap %d", len(kids), over, maxAdvertisedChildren)
	}
	if advertised, ok := n["advertised_children"]; !ok {
		t.Errorf("advertised_children absent for a capped claim — the peer still advertises")
	} else if f, ok := advertised.(float64); !ok || int(f) != maxAdvertisedChildren {
		t.Errorf("published advertised_children = %v, want the rendered count %d", advertised, maxAdvertisedChildren)
	}
	if a, ok := n["advertises"].(bool); !ok || !a {
		t.Errorf("advertises = %v, want true — capping must not erase the claim", n["advertises"])
	}
}

// itoaP3006 is strconv.Itoa, kept local so this file adds no import that is not
// used for anything else.
func itoaP3006(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
