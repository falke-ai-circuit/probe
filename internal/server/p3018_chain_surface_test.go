package server

// P30-18 A1 (third surface) — a deleted relay must not leave a degraded chain
// row behind on GET /api/v1/chain.
//
// /api/v1/chain replays the last observed chain for every id still in the
// link-counter store (linkcounters.go, handleV1Chain: "Links with no live
// session: replay the last observed chain, degraded"). That store deliberately
// outlives a SESSION — a reconnect inherits its counters — so a delete that
// removes the identity row and the peer record but not the link stat leaves a
// row an operator can still see: the same dead-row defect as the 404 on DELETE,
// one surface over.
//
// The retained snapshot only exists if the chain was read WHILE the relay was
// live (setChains is called from observeChains). This cell therefore reads the
// chain first and closes the socket second; a cell that observed after the close
// would find an empty snapshot and pass vacuously — measured, that is exactly
// what the first draft of this probe did.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/relay"
)

// p3018ChainBodies reads GET /api/v1/chain and returns each chain object as raw
// JSON, so a cell can assert on any field without pinning the struct.
func p3018ChainBodies(t *testing.T, rig *p3018Rig) []string {
	t.Helper()
	code, body := p3018Do(t, rig, "GET", "/api/v1/chain")
	if code != 200 {
		t.Fatalf("GET /api/v1/chain: status %d body %s", code, body)
	}
	var env struct {
		Data struct {
			Chains []json.RawMessage `json:"chains"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode /api/v1/chain: %v (%s)", err, body)
	}
	out := make([]string, 0, len(env.Data.Chains))
	for _, raw := range env.Data.Chains {
		out = append(out, string(raw))
	}
	return out
}

// p3018RetainedChains reports how many chain views the link store retains.
func p3018RetainedChains(rig *p3018Rig, relayID string) int {
	return len(rig.srv.linkStats.forRelay(relayID).chainsSnapshot())
}

// p3018LinkStatPresent reports whether the link-counter store still holds a row
// for the relay — the store GET /api/v1/chain replays from.
func p3018LinkStatPresent(rig *p3018Rig, relayID string) bool {
	for _, id := range rig.srv.linkStats.ids() {
		if id == relayID {
			return true
		}
	}
	return false
}

// TestP3018_DeleteClearsChainReplay is the third-surface cell: after the delete,
// neither the link store nor any chain object may name the relay.
//
// RED at the pre-fix tree (measured, verbatim):
//
//	after deleting radxa-relay-p3018-chain the link-counter store still holds
//	it, so GET /api/v1/chain replays a chain for a relay that no longer exists
//	(retained views: 1)
func TestP3018_DeleteClearsChainReplay(t *testing.T) {
	rig := p3018NewRig(t)
	const link = "radxa-relay-p3018-chain"

	// Live relay, so the chain read below actually observes and retains.
	conn := p3017Dial(t, rig.ts, link, &relay.RelayMetadata{
		Version: "1.20.4", HostID: "radxa-host-p3018-chain", ServerID: link, ListenAddr: "0.0.0.0:7811",
	}).conn

	bodies := p3018ChainBodies(t, rig)
	named := ""
	for _, b := range bodies {
		if strings.Contains(b, link) {
			named = b
			break
		}
	}
	if named == "" {
		t.Fatalf("PRECONDITION: a live relay %s is named by no chain object: %v", link, bodies)
	}
	retained := p3018RetainedChains(rig, link)
	if retained == 0 {
		t.Fatalf("PRECONDITION: no chain snapshot retained for a live relay — the replay branch would be untested")
	}
	t.Logf("PRECONDITION met: %d chain view(s) retained for live relay %s", retained, link)

	// The measured shape: the socket closes, the row survives as down.
	conn.Close()
	p2104Wait(t, "relay "+link+" recorded down", func() bool {
		_, _, _, present := p3015Record(rig.srv, link)
		rig.srv.relayMu.RLock()
		live := rig.srv.relays[link] != nil
		rig.srv.relayMu.RUnlock()
		return present && !live
	})

	code, body := p3018Do(t, rig, "DELETE", "/api/v1/relays/"+link)
	if code != 200 {
		t.Fatalf("DELETE /api/v1/relays/%s = %d, want 200 (body %s)", link, code, body)
	}

	// The store the replay reads from must not still hold the row.
	if p3018LinkStatPresent(rig, link) {
		t.Fatalf("after deleting %s the link-counter store still holds it, so GET /api/v1/chain replays a chain for a relay that no longer exists (retained views: %d)",
			link, p3018RetainedChains(rig, link))
	}
	for _, b := range p3018ChainBodies(t, rig) {
		if strings.Contains(b, link) {
			t.Fatalf("after deleting %s, GET /api/v1/chain still renders a chain naming it: %s", link, b)
		}
	}
	t.Logf("A1-third-surface GREEN: %s gone from the link store and from every chain object", link)
}
