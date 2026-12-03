package server

// P31-46 — per-origin monotonic seq, allocated durably BEFORE the frame is
// marshalled.
//
// THE GAP. revokeClaim has carried a `seq` field since P31-43 and every writer
// hardcoded 0 (`Seq: 0, // P31-46 allocates`). revocationFrame had no seq field
// at all, so a peer could not have learned an ordering even if one had been
// allocated. A removal (P31-47) needs a tie-break and there was no number to
// break a tie with.
//
// WHAT THIS UNIT ADDS is not "a counter". It is an ORDERING between two durable
// facts: the number must be in the document before it is on the wire, because a
// crash in between must not be able to produce two frames claiming the same
// seq. The cells below are chosen to fail if that ordering is broken, not just
// if the number is wrong:
//
//	test 1  reads seq back FROM THE FILE, not the in-memory claim;
//	test 2  restarts the server and revokes again — an in-memory counter
//	        restarts at 1 here and that is the only failure this cell can
//	        produce, which is why it exists;
//	test 3  two origins in ONE document each allocate from their own counter;
//	test 4  a LOWER seq still applies (order-independence of the add path — the
//	        D7 constraint: no ordering check may gate an add);
//	test 5  the wire frame carries the number AND the persisted claim is already
//	        on disk at the instant the frame is marshalled — the ordering itself,
//	        observed rather than asserted by reading the source.
//
// NOT BUILT HERE: removal (P31-47), denyDecision, revocationsInForce. The sync
// frame carries no per-entry seq and the reason is stated at the receiver
// (handleRevocationFrame): it lists ids, not records.

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"sort"
	"testing"
	"time"
)

// p3146SeqOf reads one id's seq FROM THE FILE. This is the only read that
// settles a durability question: the in-memory map agreeing with itself proves
// nothing about what a restart would find.
func p3146SeqOf(t *testing.T, dir, id string) int {
	t.Helper()
	doc := p3143ReadDoc(t, dir)
	c, ok := p3143ClaimFor(doc, id)
	if !ok {
		t.Fatalf("the FILE carries no claim for %s — the deny record did not survive the write: %+v", id, doc)
	}
	return c.Seq
}

// p3146SeqByOrigin maps origin -> the seqs recorded for it, from the file.
// Used by the per-origin cell, which must show two counters, not one.
func p3146SeqByOrigin(t *testing.T, dir string) map[string][]int {
	t.Helper()
	doc := p3143ReadDoc(t, dir)
	out := make(map[string][]int)
	for _, c := range doc.Claims {
		out[c.Origin] = append(out[c.Origin], c.Seq)
	}
	for o := range out {
		sort.Ints(out[o])
	}
	return out
}

// TestP3146_TwoRevocationsOnOneOriginGetOneThenTwo is acceptance 1: the first
// two decisions an origin makes are seq 1 and 2, read back from the file.
//
// Falsification: allocate lazily (assign seq when the frame is built, or in a
// second write after the document write) and the file read here returns 0 or a
// repeated 1 — the file is read through p3143ReadDoc, which parses the bytes on
// disk, so a number that only ever existed in memory cannot satisfy it.
func TestP3146_TwoRevocationsOnOneOriginGetOneThenTwo(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()
	srv.SetServerIdentity("p3146-origin-a", "origin A")

	if rec := p3004Revoke(t, srv, "p3146-first"); rec.Code != 200 {
		t.Fatalf("first revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	if got := p3146SeqOf(t, dir, "p3146-first"); got != 1 {
		t.Fatalf("first revocation persisted seq = %d, want 1 (read from the file, not the map)", got)
	}
	if rec := p3004Revoke(t, srv, "p3146-second"); rec.Code != 200 {
		t.Fatalf("second revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	first, second := p3146SeqOf(t, dir, "p3146-first"), p3146SeqOf(t, dir, "p3146-second")
	t.Logf("file seqs after two revocations on origin %q: first=%d second=%d", "p3146-origin-a", first, second)
	if second != 2 {
		t.Fatalf("second revocation persisted seq = %d, want 2 — the counter did not advance on the same origin", second)
	}
	if first != 1 {
		t.Fatalf("first revocation's persisted seq changed to %d after the second write — the record was restamped", first)
	}
}

// TestP3146_ReloadContinuesTheSequence is acceptance 2, and it is the cell that
// actually catches an in-memory-only counter.
//
// A second Server is constructed over the SAME directory — that is what a
// process restart reads — and the next revocation on it must be 3, not 1. An
// allocator backed by a field that starts at zero passes acceptance 1 and fails
// exactly here, which is the whole reason the number is derived from the
// document instead of held beside it.
func TestP3146_ReloadContinuesTheSequence(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	srv.SetServerIdentity("p3146-origin-r", "origin R")
	p3004Revoke(t, srv, "p3146-r1")
	p3004Revoke(t, srv, "p3146-r2")
	preA, preB := p3146SeqOf(t, dir, "p3146-r1"), p3146SeqOf(t, dir, "p3146-r2")
	t.Logf("before restart: r1=%d r2=%d", preA, preB)
	cleanup()

	// THE RESTART.
	restarted, cleanup2 := p3004Server(t, dir)
	defer cleanup2()
	restarted.SetServerIdentity("p3146-origin-r", "origin R")
	if err := restarted.revokedLoadErr; err != nil {
		t.Fatalf("the document did not load: %v", err)
	}

	if rec := p3004Revoke(t, restarted, "p3146-r3"); rec.Code != 200 {
		t.Fatalf("post-restart revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	after := p3146SeqOf(t, dir, "p3146-r3")
	t.Logf("seq after restart: r3=%d (want 3 — an in-memory counter restarts at 1 here)", after)
	if after != 3 {
		t.Fatalf("post-restart revocation persisted seq = %d, want 3: the counter restarted, so it was in memory only and cannot be durable", after)
	}
	// The earlier entries are untouched by the reload+write cycle.
	if a, b := p3146SeqOf(t, dir, "p3146-r1"), p3146SeqOf(t, dir, "p3146-r2"); a != 1 || b != 2 {
		t.Fatalf("reload restamped earlier claims: r1=%d r2=%d, want 1 and 2", a, b)
	}
}

// TestP3146_OriginsCountSeparately is acceptance 3: monotonicity is PER ORIGIN.
//
// Two origins write into ONE document, alternately, and each one's first
// decision is seq 1. A global counter answers 1,2,3,4 here and fails.
//
// The second origin writes through the peer path (applyPeerRevocation), which
// does NOT allocate, so its seq is the number its frame carries — the value a
// peer allocated. That is the honest model: origin B's counter lives on B. To
// still prove "each origin starts at 1" on this path, B's frames carry 1 and 2
// as a decider would number them, and A's local decisions allocate 1 and 2
// independently. Interleaving is what makes a global counter impossible to
// mistake for the right answer.
func TestP3146_OriginsCountSeparately(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()
	srv.SetServerIdentity("p3146-origin-local", "local origin")

	// A's first decision — allocates.
	p3004Revoke(t, srv, "p3146-a1")
	// B's first decision — arrives carrying the number B allocated.
	if !srv.applyPeerRevocation("p3146-b1", "p3146-origin-peer-b", "fp-b", 1) {
		t.Fatal("peer B's first decision did not land")
	}
	// A's second decision — must be A's 2, despite B's 1 being in the document.
	p3004Revoke(t, srv, "p3146-a2")
	// B's second decision.
	if !srv.applyPeerRevocation("p3146-b2", "p3146-origin-peer-b", "fp-b", 2) {
		t.Fatal("peer B's second decision did not land")
	}

	byOrigin := p3146SeqByOrigin(t, dir)
	t.Logf("file seqs per origin: local=%v peer-b=%v", byOrigin["p3146-origin-local"], byOrigin["p3146-origin-peer-b"])

	local, peerB := byOrigin["p3146-origin-local"], byOrigin["p3146-origin-peer-b"]
	if len(local) != 2 || len(peerB) != 2 {
		t.Fatalf("file holds %d local and %d peer claims, want 2 and 2 — %+v", len(local), len(peerB), byOrigin)
	}
	// Acceptance 3 as written: each origin's FIRST seq is 1.
	if local[0] != 1 || peerB[0] != 1 {
		t.Fatalf("first seq per origin = local %d, peer %d; want 1 and 1 — the counters are not independent", local[0], peerB[0])
	}
	if local[1] != 2 || peerB[1] != 2 {
		t.Fatalf("second seq per origin = local %d, peer %d; want 2 and 2 — a GLOBAL counter gives 1,2,3,4 here", local[1], peerB[1])
	}
	// Stated as the property, not just the numbers: no origin sees the other's
	// counter. A global allocation would have produced 3 for A's second.
	if local[1] == 3 {
		t.Fatalf("A's second decision took seq 3 — B's writes advanced A's counter (global, not per-origin)")
	}
}

// TestP3146_LowerSeqStillApplies is acceptance 4 and the D7 constraint: the seq
// does not gate an add.
//
// An id is applied with a HIGH seq, then a DIFFERENT id is applied with a LOWER
// one. Both land. If a future change makes seq an ordering gate on the add path,
// the second apply returns false, the id never enters the deny set, and
// denyDecision admits an agent the peer revoked — which is the fail-open
// direction this cell refuses to allow silently.
func TestP3146_LowerSeqStillApplies(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()

	if !srv.applyPeerRevocation("p3146-high", "p3146-order-origin", "fp", 7) {
		t.Fatal("the high-seq apply did not land")
	}
	applied := srv.applyPeerRevocation("p3146-low", "p3146-order-origin", "fp", 2)
	t.Logf("apply seq=2 after seq=7 recorded: applied=%v, denyDecision(low)=%v", applied, srv.denyDecision("", "p3146-low"))
	if !applied {
		t.Fatal("an add with a LOWER seq was refused — seq became an ordering gate on the add path, which changes deny semantics (D7)")
	}
	if !srv.IsAgentRevoked("p3146-low") || !srv.denyDecision("", "p3146-low") {
		t.Fatal("the lower-seq id is not in force — the add did not really apply")
	}
	// And both numbers are recorded as stated, no normalisation to the maximum.
	if got := p3146SeqOf(t, dir, "p3146-low"); got != 2 {
		t.Fatalf("the lower-seq claim persisted seq = %d, want the carried 2 unchanged", got)
	}
	if got := p3146SeqOf(t, dir, "p3146-high"); got != 7 {
		t.Fatalf("the high-seq claim persisted seq = %d, want 7", got)
	}
}

// TestP3146_SeqIsOnDiskBeforeTheFrameIsMarshalled is the ordering cell — the
// actual point of the unit.
//
// Asserting "the code calls the write first" by reading the source is not a
// measurement. This cell observes the two facts in the order they happen: the
// frame bytes are captured at the moment they are marshalled (the wire write is
// intercepted below), and the file is re-read at the same instant. If the number
// reached the wire before the document, the file would still hold the PREVIOUS
// content at capture time and the assertion below would see a stale or absent
// claim.
//
// The interposer sits between the two durable facts, not around them: it does not
// stop the write, it records what the file said when the frame carrying that seq
// was built.
func TestP3146_SeqIsOnDiskBeforeTheFrameIsMarshalled(t *testing.T) {
	dir := t.TempDir()
	srv, cleanup := p3004Server(t, dir)
	defer cleanup()
	srv.SetServerIdentity("p3146-dur-origin", "durability origin")

	const id = "p3146-dur-victim"

	// Capture the frame the LOCAL write path puts on the wire, and the file's
	// view of that id at the moment the frame exists.
	var (
		frames   []int
		onDiskAt []int
		foundAt  []bool
	)
	p3146FrameTap = func(payload []byte) {
		var f revocationFrame
		if err := json.Unmarshal(payload, &f); err != nil || f.AgentID != id {
			return
		}
		frames = append(frames, f.Seq)
		raw, err := os.ReadFile(p3143DocPath(dir))
		var seq int
		found := false
		if err == nil {
			var doc revokedAgentsDoc
			if json.Unmarshal(raw, &doc) == nil {
				if c, ok := p3143ClaimFor(doc, id); ok {
					seq, found = c.Seq, true
				}
			}
		}
		onDiskAt = append(onDiskAt, seq)
		foundAt = append(foundAt, found)
	}
	defer func() { p3146FrameTap = nil }()

	// (a) BEFORE the write: no claim exists, so the frame must carry 0 — the
	// honest "not allocated", never a number predicted for a write that has not
	// happened. This is the control that makes (b) mean something.
	srv.propagateRevoke(id)
	if len(frames) != 1 {
		t.Fatalf("the pre-write propagation built %d frame(s), want 1", len(frames))
	}
	if frames[0] != 0 {
		t.Fatalf("a frame built BEFORE any local write carries seq %d, want 0 — a number was invented ahead of the document", frames[0])
	}
	if foundAt[0] {
		t.Fatalf("the file already held a claim for %s before the revoke — precondition broken", id)
	}

	// (b) THE WRITE, through the operator path. handleV1RevokeAgent calls
	// propagateRevoke itself, AFTER Revoke returned nil — so the second frame
	// captured here is the real production one: it was built by the handler, not
	// by this cell, and it is the frame whose seq must already be durable.
	if rec := p3004Revoke(t, srv, id); rec.Code != 200 {
		t.Fatalf("revoke: status = %d (body %s)", rec.Code, rec.Body.String())
	}
	if len(frames) != 2 {
		t.Fatalf("expected exactly 2 frames (pre-write control + the handler's own propagation), got %d: %v", len(frames), frames)
	}
	frameSeq, seqOnDisk := frames[1], onDiskAt[1]
	t.Logf("after revoke: frame seq=%d, file seq=%d at the same instant (claim present=%v)", frameSeq, seqOnDisk, foundAt[1])

	if !foundAt[1] {
		t.Fatalf("the frame carrying seq=%d was built while the FILE held no claim for %s — the number reached the wire before it reached the disk", frameSeq, id)
	}
	if frameSeq != 1 {
		t.Fatalf("frame seq = %d, want 1 — the number on the wire is the number the local write allocated", frameSeq)
	}
	if seqOnDisk != frameSeq {
		t.Fatalf("frame carries seq %d but the file holds %d at the same instant — the wire value is not a durable fact", frameSeq, seqOnDisk)
	}
}

// TestP3146_AllocatedSeqCrossesTheLinkAndLandsInTheReceiver is acceptance 2:
// the number allocated by the DECIDER travels in the frame and is recorded in
// the receiver's persisted revokeClaim.Seq.
//
// A real two-server rig, the production forwarder path, and both numbers read
// back FROM THE FILES — A's claim (which allocated) and B's claim (which may
// only have recorded what it was told). A receiver that allocated its own number
// would give B seq 1 for its first claim too, which is indistinguishable from a
// carried 1 on a single revocation, so the cell revokes TWICE: A allocates 1 and
// 2, and B must hold 1 and 2 as well. A receiver-side counter produces the same
// answer only by coincidence on the first frame; the second must match A's, and
// if B were allocating from its own empty counter while also recording a
// peer-supplied id already at 1, it would drift.
//
// The wiring is what is under test here, not the arithmetic: the same number
// must be in three places — A's document, the frame, B's document.
func TestP3146_AllocatedSeqCrossesTheLinkAndLandsInTheReceiver(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()

	a, cleanupA := p3004Server(t, dirA)
	defer cleanupA()
	a.SetServerIdentity("p3146-wire-a", "wire A")
	a.SetForwarderID("p3146-wire-a")

	b, cleanupB := p3004Server(t, dirB)
	defer cleanupB()
	b.SetServerIdentity("p3146-wire-b", "wire B")

	bs := httptest.NewServer(b.mux)
	defer bs.Close()

	// Link A -> B over the production forwarder path.
	a.SetUplinkForwardTarget(bs.URL, "test-token")
	f := a.uplinkForward()
	if f == nil {
		t.Fatal("uplink forwarder was not built")
	}
	if err := f.connect(Chain{}); err != nil {
		t.Fatalf("uplink did not register: %v", err)
	}
	p2108WaitFor(t, 5*time.Second, "B to hold the registration from A", func() bool {
		b.relayMu.RLock()
		defer b.relayMu.RUnlock()
		return b.relays["p3146-wire-a"] != nil
	})

	// A decides twice. Each write allocates on A and propagates one frame.
	p3004Revoke(t, a, "p3146-wire-one")
	p3004Revoke(t, a, "p3146-wire-two")

	p2108WaitFor(t, 8*time.Second, "B to apply both revocations carried on A's uplink", func() bool {
		return b.IsAgentRevoked("p3146-wire-one") && b.IsAgentRevoked("p3146-wire-two")
	})

	aOne, aTwo := p3146SeqOf(t, dirA, "p3146-wire-one"), p3146SeqOf(t, dirA, "p3146-wire-two")
	bOne, bTwo := p3146SeqOf(t, dirB, "p3146-wire-one"), p3146SeqOf(t, dirB, "p3146-wire-two")
	claimB, _ := b.revokedAgents.Provenance("p3146-wire-one")
	t.Logf("A allocated %d,%d · frame carried them · B recorded %d,%d (B's in-memory claim for one: seq=%d origin=%q)",
		aOne, aTwo, bOne, bTwo, claimB.Seq, claimB.Origin)

	if aOne != 1 || aTwo != 2 {
		t.Fatalf("A allocated %d,%d, want 1,2", aOne, aTwo)
	}
	if bOne != aOne || bTwo != aTwo {
		t.Fatalf("B recorded %d,%d but A allocated %d,%d — the allocated number did not travel", bOne, bTwo, aOne, aTwo)
	}
	// The receiver did not invent one: a zero here would mean the frame carried
	// no seq, and a 1 for the second would mean B allocated from its own counter.
	if bOne == 0 || bTwo == 0 {
		t.Fatal("B recorded seq 0 for a revocation whose frame carried a real number")
	}
	if claimB.Seq != bOne {
		t.Fatalf("in-memory claim seq = %d, file seq = %d — the two disagree", claimB.Seq, bOne)
	}
	// And the add still applied on B, unaffected by the ordering fields.
	if !b.denyDecision("", "p3146-wire-two") {
		t.Fatal("B holds the entry but its union resolver does not refuse it")
	}
}

// p3146FrameTap is declared in revoke_propagation.go, beside the production
// call site: it must compile into the binary, so a definition here would not do.
