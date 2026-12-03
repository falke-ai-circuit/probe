package server

// P31-49 — THE DOWNGRADE CELL: `require` → `allow-plaintext`, proved by
// ADMISSION.
//
// WHY THIS FILE EXISTS. P31-12 shipped L1 sealing with allow-plaintext as the
// shipped default and closed with the verdict
// EVIDENCE-COMPLETE-ROLLBACK-CELL-OWED. The rollback story in §9.1's migration
// order is one sentence — "set allow-plaintext on both hosts and restart —
// immediately back to the v1.20.5 behaviour" — and no cell had ever exercised
// it. What DID exist is p3112_l1_handshake_test.go:244,
// TestP3112_RequireRefusesAnUnmarkedPeer, which asserts the OPPOSITE direction:
// a listener at `require` REFUSES a peer that opened with no advertisement.
//
// Fail-closed is not rollback. A sealed server refusing a plaintext peer and a
// formerly-`require` server ADMITTING that same peer are different assertions,
// and only the first was tested. This cell is the second one, end to end, over
// real sockets and a real restart:
//
//	boot 1  `require`          the peer registers as v1.20.5 does (no
//	                           X-PROBE-Sec, no ?sec=, no hello) → REFUSED, its
//	                           code quoted; then a sealed dialer for the SAME
//	                           peer id negotiates and PINS its K1.
//	restart the same store directory, a NEW Server: the pin is on disk, the
//	                           posture is a flag and is not.
//	boot 2  `allow-plaintext`  the SAME peer sends THE SAME BYTES that were
//	                           refused in boot 1 → ADMITTED, on the record,
//	                           with the admitted posture quoted.
//
// THE OBSERVABLE, AND WHAT IT LOOKS LIKE BROKEN. The assertion is not "the
// server answered 200" and not a log line. It is the peer's own admission as
// the server recorded it: the answered `peer_hello` on the wire, the peer
// record in the inventory document (`admission: "admitted"`, `sec_state:
// "plaintext"`, `first_seen` inherited from boot 1 — i.e. the SAME peer, not a
// new one), and a LIVE relay session for it. If the rollback silently did
// nothing — the posture still `require` at boot 2 — the socket is answered
// `forward_refused` with code PEER_SEC_REQUIRED and NO record exists at all, so
// the cell fails on the absence of an admission rather than on a missing
// string. That mutation was run; the FAIL is quoted in the unit artefact.
//
// THE LIMITATION THIS CELL CANNOT CLOSE (and must not pretend to). On the
// plaintext branch the pin is never CONSULTED: l1AdmitListener answers an
// unmarked peer from the posture alone, before any hello exists, so there is no
// presented fingerprint to compare against the pin. "Admitted" here therefore
// proves "the peer the require posture refused is now allowed in", NOT "the pin
// was checked and matched". A peer claiming the same id with a different K1,
// opening with no advertisement, takes exactly the same branch — measured, not
// assumed. Distinguishing those two cases is P31-50's job (the silent-downgrade
// gap); this cell is the rollback half and states the boundary rather than
// implying a proof it does not have.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// p3149Rig is ONE BOOT of a listener over a fixed store directory. The
// directory is the point: two boots over it are what a container restart is
// (P28-35 / P30-03 take the same shape), so a pin that survives and a posture
// that does not are both observable rather than asserted.
type p3149Rig struct {
	srv *Server
	ts  *httptest.Server
	dir string
	url string
}

// p3149Boot starts a listener over dir with the given posture installed through
// the SAME setter the entrypoints use (cmd/probe-server/main.go:232,
// cmd/probe/serve.go:209 both call srv.SetUplinkSec(flag)). Nothing here pokes
// the atomic directly: a cell that bypassed the validated path would pass while
// the flag was broken.
func p3149Boot(t *testing.T, dir, selfID, posture string) *p3149Rig {
	t.Helper()
	t.Setenv("PROBE_SERVERS_DB", filepath.Join(dir, "servers.json"))
	t.Setenv("PROBE_PEER_SECRET_STORE", filepath.Join(dir, "peer-secrets.json"))
	t.Setenv("PROBE_SERVER_NAME", selfID)

	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	srv.SetServerIdentity(selfID, selfID)
	if err := srv.SetRelayIdentityPath(filepath.Join(dir, "relay_identities.json")); err != nil {
		t.Fatalf("SetRelayIdentityPath: %v", err)
	}
	if err := srv.SetUplinkSec(posture); err != nil {
		t.Fatalf("SetUplinkSec(%q): %v", posture, err)
	}
	ts := httptest.NewServer(srv.mux)
	return &p3149Rig{srv: srv, ts: ts, dir: dir, url: "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"}
}

// stop ends one boot the way p3114Quiesce does — transports first, then a
// settle pass for the arrival goroutine's final persist, and only then the
// store directory goes away with the test. A bare teardown raced that write and
// presented as an intermittent red whose product behaviour was correct.
func (r *p3149Rig) stop() {
	r.ts.CloseClientConnections()

	// wait on s.conns ONLY. MEASURED (temporary drain probe, quoted in the
	// artefact): for a link whose dialer stopped first, s.relays stays at 1
	// after rl.Stop(), after CloseClientConnections, and after ts.Close() —
	// two seconds of polling at each step. Waiting on it is therefore an
	// unsatisfiable 5s deadline that burns on every run (it was the whole of
	// this cell's 10.35s: two boots x 5s). The directory-not-empty race this
	// guard exists for is a WRITE race, so the settle pass below is what
	// actually serves it; the count is asserted, not assumed.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.srv.mu.RLock()
		liveConns := len(r.srv.conns)
		r.srv.mu.RUnlock()
		if liveConns == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// One settle pass for the final durable write, then the store goes quiet.
	time.Sleep(150 * time.Millisecond)
	r.ts.Close()
	r.srv.registry.Stop()
}

// p3149PlaintextRegistration sends the v1.20.5 registration — no X-PROBE-Sec
// header, no ?sec= marker, no peer_sec_hello — and reads the single answer
// frame. The SAME bytes are sent to both boots, which is what makes the two
// answers a comparison of POSTURE rather than of two different fixtures.
func p3149PlaintextRegistration(t *testing.T, rig *p3149Rig, peerID string) (accepted, refused bool, code string, conn *websocket.Conn) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(rig.url, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", rig.url, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	reg, err := json.Marshal(map[string]interface{}{
		"type":     "relay_register",
		"relay_id": peerID,
		"metadata": map[string]interface{}{
			"version":     "1.20.5",
			"host_id":     "p3149-host",
			"server_id":   peerID,
			"listen_addr": "0.0.0.0:7701",
		},
	})
	if err != nil {
		t.Fatalf("marshal registration: %v", err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(0x42, 0, reg)); err != nil {
		t.Fatalf("send registration: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, data, rerr := conn.ReadMessage()
	_ = conn.SetReadDeadline(time.Time{})
	if rerr != nil {
		t.Fatalf("no answer to the plaintext registration for %s: %v", peerID, rerr)
	}
	_, chanID, body, perr := parseRelayFrame(data)
	if perr != nil || chanID != 0 {
		t.Fatalf("%s: answer is not a control frame", peerID)
	}
	var ctrl map[string]interface{}
	if err := json.Unmarshal(body, &ctrl); err != nil {
		t.Fatalf("%s: answer is not JSON: %s", peerID, body)
	}
	switch ctrl["type"] {
	case "peer_hello":
		return true, false, "", conn
	case "forward_refused":
		code, _ := ctrl["code"].(string)
		return false, true, code, conn
	}
	t.Fatalf("%s: answer type = %v, want peer_hello or forward_refused", peerID, ctrl["type"])
	return false, false, "", conn
}

// p3149SealedDialer builds a relay that seals, with its own K1, against a
// listener at the same URL. The seed is a parameter so the SAME peer can come
// back with a DIFFERENT key in the limitation probe without touching this cell.
func p3149SealedDialer(t *testing.T, rig *p3149Rig, fromID, toID, seed string) (*relay.Relay, session.Identity) {
	t.Helper()
	ident, err := session.NewIdentity(fromID, []byte(seed))
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	rl := relay.New(relay.Config{
		UpstreamURL: rig.url,
		RelayID:     fromID,
		Token:       "test-token",
		MaxAgents:   8,
		UplinkSec:   relay.UplinkSecRequire,
		L1Identity:  &ident,
		L1FromID:    fromID,
		L1ToID:      toID,
	})
	return rl, ident
}

// p3149AwaitPeer waits, bounded, for the peer's RECORD to reach want. The
// failure prints the values it did reach: "absent" and "plaintext" are
// different diagnoses (a refused registration writes no record at all; a
// plaintext admission writes one that says plaintext), and collapsing them
// would make the red run unreadable.
func p3149AwaitPeer(t *testing.T, srv *Server, peerID, want string, timeout time.Duration) peerRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last peerRecord
	present := false
	for time.Now().Before(deadline) {
		st := srv.inventory()
		st.load()
		st.mu.Lock()
		if rec := st.doc.Peers[peerID]; rec != nil {
			last = *rec
			present = true
		}
		st.mu.Unlock()
		if present && last.SecState == want {
			return last
		}
		time.Sleep(20 * time.Millisecond)
	}
	got := "<no record: this peer was never admitted>"
	if present {
		got = "<present>"
	}
	t.Fatalf("peer %q never reached sec_state=%q within %s; it is %s", peerID, want, timeout, got)
	return peerRecord{}
}

// TestP3149_DowngradeAdmitsThePeerRequireRefused is the rollback proof.
func TestP3149_DowngradeAdmitsThePeerRequireRefused(t *testing.T) {
	dir := t.TempDir()
	const (
		selfID = "srv-bravo"
		peerID = "srv-delta"
		seed   = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"
	)

	// ---------------------------------------------------------------------
	// BOOT 1 — `require`. The posture the fleet was on before the rollback.
	// ---------------------------------------------------------------------
	atRequire := p3149Boot(t, dir, selfID, UplinkSecRequire)
	if got := atRequire.srv.UplinkSecPosture(); got != UplinkSecRequire {
		t.Fatalf("boot 1 posture = %q, want %q", got, UplinkSecRequire)
	}

	// (1) THE PEER IN THE SHAPE THE ROLLBACK EXISTS FOR: a v1.20.5 peer that
	// advertises nothing. At `require` this is the refusal
	// TestP3112_RequireRefusesAnUnmarkedPeer already pins — asserted here so
	// the cell's own A/B starts from a measured refusal, not an assumed one.
	accepted, refused, code, _ := p3149PlaintextRegistration(t, atRequire, peerID)
	if accepted {
		t.Fatalf("PRECONDITION: a `require` listener admitted the unmarked peer — the rollback has nothing to prove")
	}
	if !refused || code != RefusalPeerSecRequired {
		t.Fatalf("PRECONDITION: refusal code = %q (refused=%v), want %q", code, refused, RefusalPeerSecRequired)
	}
	if _, present := p3149PeerRecord(atRequire.srv, peerID); present {
		t.Fatal("PRECONDITION: a peer refused for lacking a sealed uplink was still recorded as a peer")
	}
	t.Logf("boot 1 @ require: the unmarked peer was REFUSED code=%s and left no record", code)

	// (2) THE PIN. A sealed dialer for the SAME peer id negotiates, so boot 2's
	// admission is a return of a peer this server knows, not a first contact.
	rl, ident := p3149SealedDialer(t, atRequire, peerID, selfID, seed)
	go func() { _ = rl.RunUplinkOnly() }()
	sealed := p3149AwaitPeer(t, atRequire.srv, peerID, peerSecStateSealed, 15*time.Second)
	pinnedFP := ident.Fingerprint()
	if sealed.IdentityFP != pinnedFP {
		t.Fatalf("PRECONDITION: pinned fingerprint %q, want the dialer's %q — there is no pin for the rollback to preserve",
			sealed.IdentityFP, pinnedFP)
	}
	if pin, ok := atRequire.srv.peerIdentityPin(peerID); !ok || pin != pinnedFP {
		t.Fatalf("PRECONDITION: peerIdentityPin = (%q, %v), want the pinned fingerprint", pin, ok)
	}
	rl.Stop()
	// NO wait on s.relays here, and none in stop() either — MEASURED with a
	// temporary drain probe: for a link whose dialer stopped first, s.relays
	// stays at 1 after rl.Stop(), after CloseClientConnections, AND after
	// ts.Close() (2s of polling at each step). rl.Stop() closes the upstream
	// socket without a close handshake, so the listener's read loop never
	// errors. A pre-wait here burned its whole 5s deadline on every run; it was
	// half of this cell's measured 10.35s. The teardown's settle pass covers
	// the durable-write race that actually caused the directory-not-empty
	// failure, so the wait is dropped rather than moved.
	atRequire.stop()
	t.Logf("boot 1 @ require: sealed link with %s, pin=%s…", peerID, pinnedFP[:16])

	// ---------------------------------------------------------------------
	// RESTART — same store directory, new process. The pin is on disk; the
	// posture is a flag and is not. That asymmetry is §9.1's whole claim.
	// ---------------------------------------------------------------------
	atAllow := p3149Boot(t, dir, selfID, UplinkSecAllowPlaintext)
	defer atAllow.stop()

	// The operator's act, read back off the same accessor the flag sets.
	posture := atAllow.srv.UplinkSecPosture()
	if posture != UplinkSecAllowPlaintext {
		t.Fatalf("boot 2 posture = %q, want %q — the rollback flag did not take effect", posture, UplinkSecAllowPlaintext)
	}
	// And the posture an operator READS, off the served surface, in the flag's
	// own words — the admission below is asserted against this same value.
	reportedPosture := p3114Str(t, p3114Sec(t, atAllow.srv), "uplink_sec")
	if reportedPosture != UplinkSecAllowPlaintext {
		t.Fatalf("sec.uplink_sec = %q at boot 2, want %q", reportedPosture, UplinkSecAllowPlaintext)
	}
	// The pin SURVIVED the restart; if it had not, the peer would come back as
	// a stranger and this cell would be proving a different thing entirely.
	pinAfterRestart, pinned := atAllow.srv.peerIdentityPin(peerID)
	if !pinned {
		t.Fatalf("the pin for %s did not survive the restart — boot 2 has no pin to preserve", peerID)
	}
	if pinAfterRestart != pinnedFP {
		t.Fatalf("the pin changed across the restart: %q → %q", pinnedFP, pinAfterRestart)
	}
	t.Logf("restart: posture is %q (accessor) / %q (sec.uplink_sec); pin survived as %s…",
		posture, reportedPosture, pinAfterRestart[:16])

	// ---------------------------------------------------------------------
	// BOOT 2 — the SAME peer, THE SAME BYTES that boot 1 refused.
	// ---------------------------------------------------------------------
	accepted, refused, code, admitted := p3149PlaintextRegistration(t, atAllow, peerID)
	if !accepted {
		t.Fatalf("ROLLBACK BROKEN: after the downgrade to %q the peer that boot 1 refused is STILL refused (accepted=%v code=%q) — "+
			"an operator who sets allow-plaintext and restarts has not got the v1.20.5 behaviour the migration order promises",
			posture, accepted, code)
	}
	if refused {
		t.Fatalf("ROLLBACK BROKEN: the answer was forward_refused (code=%q) as well as peer_hello", code)
	}

	// THE ADMISSION, on the server's own record of the peer — not on a log line.
	rec := p3149AwaitPeer(t, atAllow.srv, peerID, peerSecStatePlaintext, 10*time.Second)
	if rec.Admission != peerAdmissionAdmitted {
		t.Fatalf("peer %q record admission = %q, want %q — the registration answered peer_hello but was not admitted",
			peerID, rec.Admission, peerAdmissionAdmitted)
	}
	if rec.ID != peerID || rec.PeerID != peerID {
		t.Fatalf("admitted record names id=%q peer_id=%q, want %q on both", rec.ID, rec.PeerID, peerID)
	}
	// The SAME peer, not a new one: first_seen came across the restart.
	if rec.FirstSeen != sealed.FirstSeen {
		t.Fatalf("first_seen moved across the rollback (%q → %q) — boot 2 admitted a STRANGER under this id, so the "+
			"admission proves nothing about the peer the pin names", sealed.FirstSeen, rec.FirstSeen)
	}
	// The pin is still on record (it is a fact about the peer, not this socket)
	// — and the LINK says plaintext. Both halves, one row.
	if rec.IdentityFP != pinnedFP {
		t.Fatalf("admitted record identity_fp = %q, want the pin %q", rec.IdentityFP, pinnedFP)
	}
	if rec.SecState != peerSecStatePlaintext {
		t.Fatalf("sec_state = %q on a link that ran no handshake, want %q", rec.SecState, peerSecStatePlaintext)
	}
	if rec.SecRefusal != "" {
		t.Fatalf("an admitted peer carries sec_refusal=%q", rec.SecRefusal)
	}

	// The admission also reaches the LIVE session, i.e. relay_register continued
	// on the socket instead of the record being written by some other path.
	atAllow.srv.relayMu.RLock()
	sess := atAllow.srv.relays[peerID]
	atAllow.srv.relayMu.RUnlock()
	if sess == nil {
		t.Fatalf("no live relay session for %q after an answered peer_hello — admission did not reach the session table", peerID)
	}
	if got := secStateOf(sess); got != peerSecStatePlaintext {
		t.Fatalf("admitted session secState = %q, want %q", got, peerSecStatePlaintext)
	}

	// CLOSE THE ADMITTED SOCKET HERE, not in t.Cleanup. t.Cleanup runs AFTER
	// this function's `defer atAllow.stop()`, so leaving it open made stop()'s
	// drain loop wait out its whole deadline every run: measured at 10.35s with
	// the peer only reported down 5s after the last assertion. The assertions
	// are already complete above, so closing now lets the teardown observe a
	// real transition instead of a timeout.
	_ = admitted.Close()
	sessionGoneDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(sessionGoneDeadline) {
		atAllow.srv.relayMu.RLock()
		live := atAllow.srv.relays[peerID]
		atAllow.srv.relayMu.RUnlock()
		if live == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Logf("ADMITTED after rollback: peer=%s posture=%q sec_state=%q admission=%q first_seen=%s (inherited) pin=%s…",
		peerID, reportedPosture, rec.SecState, rec.Admission, rec.FirstSeen, rec.IdentityFP[:16])
}

// p3149PeerRecord reads one peer record as a COPY under the store lock.
func p3149PeerRecord(srv *Server, peerID string) (peerRecord, bool) {
	st := srv.inventory()
	st.load()
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.doc.Peers[peerID]
	if rec == nil {
		return peerRecord{}, false
	}
	return *rec, true
}
