package server

// P31-08 — F6 clauses 3 and 4: the peer record is keyed on the ADMITTED
// identity, and the two-listeners-one-store rule is stated and pinned.
//
// Clause 3, the defect at 76af05a: `st.doc.Peers[session.relayID]` used the
// relay link as the peer's identity (servers.go:708, :714 up; :793, :801 down).
// The link is where a registration arrived; the id a pin is stored against is
// what the peer declared about ITSELF. Two consequences, one cell each:
//
//	TestP3108_ReconnectOnNewLinkKeepsOneRecord   a peer that reconnects on a
//	                                             NEW link is ONE record
//	TestP3108_TwoPeersOnOneLinkBothSurvive       two peers reusing one link
//	                                             keep two records
//
// Clause 3's "watch out" — the P30-15 ownership check written against the old
// key — is TestP3015_PeerLostDoesNotStompLiveReplacement, unmodified, in this
// same package; the artefact names it as the cell proving a displaced
// predecessor's teardown still leaves the live replacement's record alone.
//
// Clause 4: two listeners on one store are ONE identity by rule.
// TestP3108_TwoListenersOneStoreShareOneIdentity pins the rule; the reasoning
// lives on serversPath() (servers.go) where a reader meets it.
//
// The state model (P31-03 §8.2: admission / direction / sec_state) is written
// by peerRegistered and rendered on /api/v1/servers. NOTHING reads it:
// TestP3108_AdmissionFieldIsNotAnInput revokes a record on disk and watches the
// same peer register normally, which is what "enforcement off" has to mean.
//
// Every cell drives the production /ws registration surface and reads the
// production /api/v1/servers payload. None of them pokes a record into the map,
// so a cell cannot pass on a shape the server never emits.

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

// p3108Rig is one server over a PRIVATE store directory, so "the peer records
// for this server" is a question with one answer.
type p3108Rig struct {
	srv *Server
	ts  *httptest.Server
	dir string
}

func p3108NewRig(t *testing.T) *p3108Rig {
	t.Helper()
	dir := t.TempDir()
	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	if err := srv.SetRelayIdentityPath(filepath.Join(dir, "relay_identities.json")); err != nil {
		t.Fatalf("SetRelayIdentityPath: %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	rig := &p3108Rig{srv: srv, ts: ts, dir: dir}
	t.Cleanup(func() {
		// Peer-down writes land from the relay read-loop goroutine AFTER a socket
		// closes, so removing the temp dir first fails with "directory not
		// empty" and reports it as a cell failure whose assertions had all
		// passed (measured: the same defect P30-18 hit, fixed there by waiting
		// rather than sleeping). peerLost writes BEFORE the session leaves
		// s.relays, so "the map is empty, then the store lock is free" is proof
		// every pending write has returned.
		ts.CloseClientConnections()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			srv.relayMu.RLock()
			n := len(srv.relays)
			srv.relayMu.RUnlock()
			if n == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		st := srv.inventory()
		st.mu.Lock()
		st.mu.Unlock()
		ts.Close()
		srv.registry.Stop()
	})
	return rig
}

// p3108Peers reads the persisted peer map: peer id -> record copy. A copy, so a
// later write cannot change what an assertion already read.
func p3108Peers(t *testing.T, rig *p3108Rig) map[string]peerRecord {
	t.Helper()
	st := rig.srv.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make(map[string]peerRecord, len(st.doc.Peers))
	for id, rec := range st.doc.Peers {
		if rec != nil {
			out[id] = *rec
		}
	}
	return out
}

// p3108Rows reads GET /api/v1/servers and returns every PEER row keyed by id,
// as the operator sees it.
func p3108Rows(t *testing.T, rig *p3108Rig) map[string]map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/servers", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	rig.srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/servers: status %d body %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data struct {
			Servers []map[string]interface{} `json:"servers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode /api/v1/servers: %v (%s)", err, rec.Body.String())
	}
	out := map[string]map[string]interface{}{}
	for _, e := range env.Data.Servers {
		if role, _ := e["role"].(string); role != rolePeer {
			continue
		}
		id, _ := e["id"].(string)
		out[id] = e
	}
	return out
}

// p3108Register registers one peer declaring `serverID` as ITSELF on link
// `link`, and returns the live socket.
func p3108Register(t *testing.T, rig *p3108Rig, link, serverID string) *p3017Registration {
	t.Helper()
	reg := p3017Dial(t, rig.ts, link, &relay.RelayMetadata{
		Version:    "1.20.5",
		HostID:     "p3108-host",
		ServerID:   serverID,
		ListenAddr: "0.0.0.0:7701",
	})
	if !reg.accepted {
		t.Fatalf("registration of link %q as %q was not accepted: %v", link, serverID, reg.ctrl)
	}
	return &reg
}

// p3108AwaitDown waits, bounded, until the record keyed by id reads down.
func p3108AwaitDown(t *testing.T, rig *p3108Rig, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if rec, ok := p3108Peers(t, rig)[id]; ok && rec.DownSince != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("peer %q never reached a down record; records=%v", id, p3108PeerIDs(t, rig))
}

// p3108PeerIDs lists the persisted peer ids, for failure messages.
func p3108PeerIDs(t *testing.T, rig *p3108Rig) []string {
	t.Helper()
	peers := p3108Peers(t, rig)
	out := make([]string, 0, len(peers))
	for id := range peers {
		out = append(out, id)
	}
	return out
}

// TestP3108_ReconnectOnNewLinkKeepsOneRecord is acceptance 1.
//
// The same peer declares itself once and comes back on a DIFFERENT relay link.
// Keyed on the link (76af05a) that is two peers: one down record under the old
// link plus one up record under the new, and an operator watching the fleet
// sees a phantom. Keyed on the admitted identity it is one record, and the
// cell counts the map — a count is the assertion a re-key cannot satisfy by
// accident.
func TestP3108_ReconnectOnNewLinkKeepsOneRecord(t *testing.T) {
	rig := p3108NewRig(t)
	const (
		peerID = "srv-p3108-peer-one"
		oldLnk = "p3108-link-alpha"
		newLnk = "p3108-link-bravo"
	)

	first := p3108Register(t, rig, oldLnk, peerID)
	rec, ok := p3108Peers(t, rig)[peerID]
	if !ok {
		t.Fatalf("no record keyed on the admitted id %q after registration; records=%v",
			peerID, p3108PeerIDs(t, rig))
	}
	if rec.PeerID != peerID || rec.LinkID != oldLnk {
		t.Fatalf("record identity split is wrong: peer_id=%q link_id=%q, want %q / %q",
			rec.PeerID, rec.LinkID, peerID, oldLnk)
	}
	firstSeen := rec.FirstSeen

	// The old link dies; the peer comes back on a NEW one.
	if err := first.conn.Close(); err != nil {
		t.Fatalf("close first link: %v", err)
	}
	p3108AwaitDown(t, rig, peerID)

	second := p3108Register(t, rig, newLnk, peerID)
	defer second.conn.Close()

	p3108Await(t, "the peer back up on the new link", func() bool {
		rec, ok := p3108Peers(t, rig)[peerID]
		return ok && rec.DownSince == nil && rec.LinkID == newLnk
	})

	peers := p3108Peers(t, rig)
	if len(peers) != 1 {
		t.Fatalf("ACCEPTANCE 1 BROKEN: %d record(s) %v for one peer that changed link — "+
			"a reconnect on a new link must not appear as a new peer", len(peers), p3108PeerIDs(t, rig))
	}
	rec = peers[peerID]
	if rec.FirstSeen != firstSeen {
		t.Errorf("first_seen changed across the re-link: %q -> %q (the record is the same peer's)",
			firstSeen, rec.FirstSeen)
	}
	if rec.LinkID != newLnk {
		t.Errorf("link_id = %q, want %q — the record follows the peer, and names its current link",
			rec.LinkID, newLnk)
	}

	// And the operator's surface agrees: one peer row, up.
	rows := p3108Rows(t, rig)
	if len(rows) != 1 {
		t.Fatalf("ACCEPTANCE 1 BROKEN: /api/v1/servers lists %d peer row(s), want 1", len(rows))
	}
	row, ok := rows[peerID]
	if !ok {
		t.Fatalf("the row is not keyed on the admitted id %q: %v", peerID, rows)
	}
	if state, _ := row["state"].(string); state != "up" {
		t.Errorf("row state = %q, want up", state)
	}
	if got, _ := row["link_id"].(string); got != newLnk {
		t.Errorf("row link_id = %q, want %q", got, newLnk)
	}
	t.Logf("ONE RECORD: %q survived the link change (%s -> %s), first_seen %s",
		peerID, oldLnk, newLnk, rec.FirstSeen)
}

// TestP3108_TwoPeersOnOneLinkBothSurvive is acceptance 2.
//
// A link id is client-supplied. Two different peers that happen to send the
// same one are two peers, and before this unit the second registration wrote
// over the first's record — the first peer's history vanished, not merely its
// socket. Both records must survive, keyed on what each peer declared.
func TestP3108_TwoPeersOnOneLinkBothSurvive(t *testing.T) {
	rig := p3108NewRig(t)
	const (
		linkA = "p3108-shared-link"
		peerA = "srv-p3108-a"
		peerB = "srv-p3108-b"
	)

	a := p3108Register(t, rig, linkA, peerA)
	// B re-uses A's link id and declares itself. A's socket is not closed yet:
	// the question is what the MAP holds, and a displaced session's teardown
	// runs on its own goroutine.
	b := p3108Register(t, rig, linkA, peerB)
	defer b.conn.Close()
	defer a.conn.Close()

	peers := p3108Peers(t, rig)
	if _, ok := peers[peerA]; !ok {
		t.Fatalf("ACCEPTANCE 2 BROKEN: peer %q has no record after %q reused its link — records=%v",
			peerA, peerB, p3108PeerIDs(t, rig))
	}
	if _, ok := peers[peerB]; !ok {
		t.Fatalf("peer %q has no record; records=%v", peerB, p3108PeerIDs(t, rig))
	}
	if len(peers) != 2 {
		t.Fatalf("ACCEPTANCE 2 BROKEN: %d record(s) %v for two declared peers on one link",
			len(peers), p3108PeerIDs(t, rig))
	}
	if got := peers[peerB].LinkID; got != linkA {
		t.Errorf("%q link_id = %q, want %q", peerB, got, linkA)
	}
	if got := peers[peerA].LinkID; got != linkA {
		t.Errorf("%q link_id = %q, want %q (its last observed link is still the truth)",
			peerA, got, linkA)
	}

	// A's displaced socket dies: A's record must go down (its peer id is live
	// nowhere else) and B's must stay up. Before the identity-scoped ownership
	// test, A stayed "up" forever with no socket behind it — the regression the
	// re-key makes possible, asserted here rather than left to review.
	if err := a.conn.Close(); err != nil {
		t.Fatalf("close A: %v", err)
	}
	p3108AwaitDown(t, rig, peerA)
	p3108Await(t, "B still up", func() bool {
		rec, ok := p3108Peers(t, rig)[peerB]
		return ok && rec.DownSince == nil
	})
	if peers := p3108Peers(t, rig); len(peers) != 2 {
		t.Fatalf("a displaced peer's teardown changed the record COUNT: %v", p3108PeerIDs(t, rig))
	}
	t.Logf("TWO RECORDS: %v survived one link id; %q down, %q up",
		p3108PeerIDs(t, rig), peerA, peerB)
}

// TestP3108_TwoListenersOneStoreShareOneIdentity is acceptance 4.
//
// serversPath() resolves servers.json from the registry's directory, so two
// listeners over one store share ONE Local.ID. That is the RULE (stated on
// serversPath): the document is the identity domain, and a second process
// minting into it would have both processes overwriting each other's id on
// every boot. The cell pins the rule so it cannot drift into "a bug someone
// fixes later without a ruling".
func TestP3108_TwoListenersOneStoreShareOneIdentity(t *testing.T) {
	dir := t.TempDir()
	regPath := filepath.Join(dir, "registry.json")

	first := NewServer("", "test-token", regPath)
	t.Cleanup(first.registry.Stop)
	firstID := first.LocalServerID()
	if firstID == "" {
		t.Fatal("PRECONDITION: first listener resolved no id")
	}

	// A second listener, same store directory, no shared memory: exactly what a
	// second process over the same directory is.
	second := NewServer("", "test-token", regPath)
	t.Cleanup(second.registry.Stop)
	secondID := second.LocalServerID()

	if secondID != firstID {
		t.Fatalf("RULE BROKEN (or silently changed): two listeners over %s published %q / %q — "+
			"one store is one identity; if that is meant to change, serversPath() must say so first",
			dir, firstID, secondID)
	}
	if first.peerIdentitySnapshot().ID != second.peerIdentitySnapshot().ID {
		t.Fatalf("the rule holds in the store but not on the wire: %q / %q",
			first.peerIdentitySnapshot().ID, second.peerIdentitySnapshot().ID)
	}

	// The control: a DIFFERENT store is a different identity. Without this the
	// cell would pass just as happily if every server shared one id.
	other := NewServer("", "test-token", filepath.Join(t.TempDir(), "registry.json"))
	t.Cleanup(other.registry.Stop)
	if other.LocalServerID() == firstID {
		t.Fatalf("a separate store produced the SAME id %q — the id is not per-store", firstID)
	}
	t.Logf("ONE STORE, ONE IDENTITY: %s shared by two listeners over %s; separate store differs",
		firstID, dir)
}

// TestP3108_AdmissionFieldIsNotAnInput is acceptance 5's enforcement half.
//
// The state model is a RECORD, not a gate. The proof is behavioural and cannot
// be argued with: revoke a peer's record on disk — the strongest form of "the
// server believes this peer is not admitted" the format allows — then have the
// peer register. If any path consulted the field, this registration would be
// refused. It is admitted, and the record is rewritten to admitted, which is
// what "the field describes the old decision" means.
func TestP3108_AdmissionFieldIsNotAnInput(t *testing.T) {
	rig := p3108NewRig(t)
	const (
		peerID = "srv-p3108-revoked-on-paper"
		link   = "p3108-link-revoked"
	)

	first := p3108Register(t, rig, link, peerID)
	rec, ok := p3108Peers(t, rig)[peerID]
	if !ok {
		t.Fatalf("PRECONDITION: no record for %q", peerID)
	}
	if rec.Admission != peerAdmissionAdmitted {
		t.Fatalf("admission = %q after a successful registration, want %q",
			rec.Admission, peerAdmissionAdmitted)
	}
	if rec.Direction != peerDirectionInbound {
		t.Fatalf("direction = %q, want %q", rec.Direction, peerDirectionInbound)
	}
	if rec.SecState != peerSecStatePlaintext {
		t.Fatalf("sec_state = %q, want %q — the link carried no sealed handshake and must not claim one",
			rec.SecState, peerSecStatePlaintext)
	}

	// Revoke it on paper.
	st := rig.srv.inventory()
	st.load()
	st.mu.Lock()
	if live := st.doc.Peers[peerID]; live != nil {
		live.Admission = peerAdmissionRevoked
	}
	st.dirty = true
	st.writeLocked(true)
	st.mu.Unlock()
	if got := p3108Peers(t, rig)[peerID].Admission; got != peerAdmissionRevoked {
		t.Fatalf("PRECONDITION: the on-disk revocation did not land (admission=%q)", got)
	}

	if err := first.conn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	p3108AwaitDown(t, rig, peerID)

	// The same peer, presenting the same credential, on a fresh link.
	second := p3108Register(t, rig, "p3108-link-after-revoke", peerID)
	defer second.conn.Close()

	if p3108Peers(t, rig)[peerID].Admission != peerAdmissionAdmitted {
		t.Fatalf("the record did not return to admitted — a torn state model is worse than none")
	}
	t.Logf("ENFORCEMENT OFF: a record marked %q admitted this peer again (registration is decided by "+
		"relayAllowed + bindRelayIdentity, exactly as at 76af05a)", peerAdmissionRevoked)
}

// p3108Await polls a condition, bounded, with a message naming what never
// happened.
func p3108Await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestP3108_F6Clause5RemainingHostnameDerivation is F6 clause 5 in executable
// form: the identity spaces this unit did NOT close are named, and the two it
// relies on are pinned so a silent hostname fallback cannot re-enter the
// record key.
//
// MEASURED, and worse than the brief assumed: at 76af05a the hostname fallback
// in serverChainID (forward_policy.go:330-336) is not reachable only for a
// server with an unusable store. It is reachable for ANY server that has not
// run Start/StartTLS, because ensureServerIdentity is called from exactly
// those two places (server.go:688, :788) and from nowhere else. A Server built,
// used, and never Started — every test rig in this package, and any future
// embedded use — derives "server-"+hostname for its chain id.
//
// What THIS unit closes: the peer record key and the record's LinkID carry no
// hostname, because they come from the wire declaration and the relay id, not
// from os.Hostname().
//
// What stays OPEN into P31-04: serverChainID's fallback and the forwardLinkID
// ("fwd-"+serverChainID) that derives from it. The fallback is a genuine
// bootstrap affordance — a server with an unwritable store has no id at all
// (TestP3107_HostnameFallbackOnlyWithoutStore) — so closing it is a ruling
// about what an id-less server may publish, which is P31-04's, not this unit's.
func TestP3108_F6Clause5RemainingHostnameDerivation(t *testing.T) {
	rig := p3108NewRig(t)
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		t.Skipf("no host name on this box: %v", err)
	}
	const peerID = "srv-p3108-no-hostname"
	reg := p3108Register(t, rig, "p3108-link-hostname", peerID)
	defer reg.conn.Close()

	// CLOSED here: neither a record key nor a link id is hostname-derived, on
	// any server — this holds whether or not the boot path ran.
	for id, rec := range p3108Peers(t, rig) {
		if strings.Contains(id, host) || strings.Contains(rec.LinkID, host) {
			t.Fatalf("a record key or link id carries the host name: id=%q link=%q host=%q — "+
				"the re-key must take identity from the wire declaration, never from os.Hostname()",
				id, rec.LinkID, host)
		}
	}

	// OPEN into P31-04, asserted rather than described: a server that never ran
	// Start still derives its chain id from the host name. When P31-04 closes
	// this space, this assertion flips and the cell is how the flip is noticed.
	if got := rig.srv.serverChainID(); got != "server-"+host {
		t.Fatalf("the store-less/never-Started fallback changed shape: serverChainID=%q, want %q. "+
			"If P31-04 closed it, update this cell and the artefact's clause-5 table together",
			got, "server-"+host)
	}

	// The boot path is the fix that already exists: after ensureServerIdentity
	// (what Start does at server.go:688), the chain id IS the store id and the
	// host name is gone. That is the state a production listener is in.
	rig.srv.ensureServerIdentity()
	local := rig.srv.serverChainID()
	if local != rig.srv.LocalServerID() {
		t.Fatalf("after the boot path, chain id %q is not the store id %q", local, rig.srv.LocalServerID())
	}
	if strings.Contains(local, host) {
		t.Fatalf("after the boot path, chain id %q still contains the host name %q", local, host)
	}
	if fl := rig.srv.forwardLinkID(); strings.Contains(fl, host) {
		t.Fatalf("after the boot path, forward link id %q still contains the host name %q", fl, host)
	}
	t.Logf("CLOSED here: record key and link_id carry no hostname. OPEN into P31-04: serverChainID "+
		"falls back to %q until the boot path runs (reachable for any never-Started server, not only "+
		"a store-less one); after ensureServerIdentity the chain id is %s and forward link id is %s",
		"server-"+host, local, rig.srv.forwardLinkID())
}
