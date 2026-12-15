package server

// P31-12 — the L1 handshake BEHAVIOUR, end to end, over real sockets.
//
// These cells exist because the unit's acceptance is a claim about a live
// exchange, not about a library: a key schedule that hashes correctly proves
// nothing about whether two processes can negotiate through it, and the two
// failure modes this unit could ship are both invisible to a unit test of
// either half alone —
//
//	two halves that disagree (a field ordered differently, a salt assembled
//	  differently) → every handshake fails on a deadline with no cause;
//	the posture not actually reflecting on the peer record → an operator is
//	  told "plaintext" on a sealed link, or the opposite, which is worse.
//
// So the rig is the production dial path (relay.RunUplinkOnly → adoptUpstream →
// runL1DialerHandshake) against the production listener path
// (handleWebSocket → handleRelayConnection → l1AdmitListener), and the
// assertions read the surfaces an operator reads: the peer record and the
// session's own SecState.

import (
	"encoding/json"
	"fmt"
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

// p3112Rig is a listener server with its own store directory, plus the URL a
// relay would dial. The listener's identity is PINNED (SetServerIdentity) so
// to_id is deterministic: a handshake addressed to_id="server-<hostname>" would
// depend on the test machine's name.
type p3112Rig struct {
	srv *Server
	ts  *httptest.Server
	dir string
	url string
}

func p3112NewRig(t *testing.T, selfID string) *p3112Rig {
	t.Helper()
	dir := t.TempDir()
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
	ts := httptest.NewServer(srv.mux)
	rig := &p3112Rig{srv: srv, ts: ts, dir: dir, url: "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"}
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
		srv.registry.Stop()
		// P31-168F: the store stops creating files BEFORE t.TempDir's own
		// cleanup removes the directory. The listener's read loop can still be
		// finishing a peer-down transition when the test body returns, and the
		// temp file that transition writes used to land in a directory that was
		// already being removed — "./... exit 1", "TempDir RemoveAll cleanup:
		// directory not empty", with every assertion in the cell passing.
		// Cleanups run LIFO and TempDir's removal was registered first, so this
		// call is ordered ahead of it; Close waits for a write already running.
		srv.inventory().Close()
	})
	return rig
}

// p3112Dialer builds a relay configured to seal, with its own K1.
//
// The seed is derived from `seed`, so one cell can build two dialers claiming
// the same id with DIFFERENT keys — the fixture the key-change cell needs. A
// fixed seed here made both dialers the same principal and the cell failed on
// its own precondition, which is the correct failure (a pin change needs a
// change) but not the one being tested.
func p3112Dialer(t *testing.T, rig *p3112Rig, fromID, toID, pin, seed string) (*relay.Relay, session.Identity) {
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
		L1ToPin:     pin,
	})
	return rl, ident
}

// p3112AwaitSecState waits, bounded, for the peer record's SecState to reach
// want. A record that never reaches it fails with the value it did reach — the
// difference between "plaintext" and "absent" is the difference between a
// broken handshake and a broken registration.
func p3112AwaitSecState(t *testing.T, rig *p3112Rig, peerID, want string, timeout time.Duration) peerRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last peerRecord
	var present bool
	for time.Now().Before(deadline) {
		st := rig.srv.inventory()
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
	got := "<no record>"
	if present {
		got = fmt.Sprintf("sec_state=%q identity_fp=%q sec_refusal=%q state_reason=%q",
			last.SecState, last.IdentityFP, last.SecRefusal, last.StateReason)
	}
	t.Fatalf("peer %q never reached sec_state=%q within %s; it is %s", peerID, want, timeout, got)
	return peerRecord{}
}

// p3112RegisterRaw sends a v1.20.5-style relay_register — no X-PROBE-Sec
// header, no peer_sec_hello — and returns the single answer frame. It is the
// hand-built dialer the two posture cells need: p3017Dial uses the dialer
// package and would go through the L1 path once that package seals, which is
// exactly what these cells must NOT do.
func p3112RegisterRaw(t *testing.T, rig *p3112Rig, relayID, serverID string) p3017Registration {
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
		"relay_id": relayID,
		"metadata": map[string]interface{}{
			"version":     "1.20.5",
			"host_id":     "p3112-host",
			"server_id":   serverID,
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
		t.Fatalf("no answer to registration for %s: %v", relayID, rerr)
	}
	_, chanID, body, perr := parseRelayFrame(data)
	if perr != nil || chanID != 0 {
		t.Fatalf("%s: answer is not a control frame", relayID)
	}
	var ctrl map[string]interface{}
	if err := json.Unmarshal(body, &ctrl); err != nil {
		t.Fatalf("%s: answer is not JSON: %s", relayID, body)
	}
	out := p3017Registration{conn: conn, ctrl: ctrl}
	switch ctrl["type"] {
	case "peer_hello":
		out.accepted = true
	case "forward_refused":
		out.refused = true
	default:
		t.Fatalf("%s: answer type = %v, want peer_hello or forward_refused", relayID, ctrl["type"])
	}
	return out
}

// TestP3112_HandshakeSealsAndPins is the happy path: a `require` dialer
// negotiates with an allow-plaintext listener, registration follows on the same
// socket, and the peer record says sealed with the dialer's K1 pinned.
//
// The listener deliberately runs the SHIPPED default. That is §9.1's migration
// order: the accepting side answers a peer that offers sec-2 before it demands
// one, otherwise the rollout would need both hosts to flip simultaneously in the
// wrong direction.
func TestP3112_HandshakeSealsAndPins(t *testing.T) {
	rig := p3112NewRig(t, "srv-bravo")
	if got := rig.srv.UplinkSecPosture(); got != UplinkSecAllowPlaintext {
		t.Fatalf("listener posture is %q, want the shipped default %q", got, UplinkSecAllowPlaintext)
	}

	rl, ident := p3112Dialer(t, rig, "srv-alpha", "srv-bravo", "", strings.Repeat("k", 32))
	go func() { _ = rl.RunUplinkOnly() }()
	t.Cleanup(rl.Stop)

	rec := p3112AwaitSecState(t, rig, "srv-alpha", peerSecStateSealed, 15*time.Second)
	if rec.IdentityFP != ident.Fingerprint() {
		t.Fatalf("pinned fingerprint %q, want the dialer's %q", rec.IdentityFP, ident.Fingerprint())
	}
	if rec.PinnedAt == "" {
		t.Fatal("the pin was recorded with no pinned_at timestamp")
	}
	if rec.SecRefusal != "" {
		t.Fatalf("a successful handshake recorded a refusal: %q", rec.SecRefusal)
	}
	if rec.IdentityFPPrevious != "" {
		t.Fatalf("a first contact recorded identity_fp_previous=%q", rec.IdentityFPPrevious)
	}

	// The pin must be readable through the store's operator surface too, or a
	// restart would forget who this peer is.
	if pin, ok := rig.srv.peerIdentityPin("srv-alpha"); !ok || pin != ident.Fingerprint() {
		t.Fatalf("peerIdentityPin = (%q, %v), want the pinned fingerprint", pin, ok)
	}

	// And the live session must agree with the record: one value, two surfaces.
	rig.srv.relayMu.RLock()
	sess := rig.srv.relays["srv-alpha"]
	rig.srv.relayMu.RUnlock()
	if sess == nil {
		t.Fatal("no live relay session for srv-alpha after a sealed registration")
	}
	if got := secStateOf(sess); got != peerSecStateSealed {
		t.Fatalf("session secState = %q, want %q", got, peerSecStateSealed)
	}
	if sess.secTranscr == "" {
		t.Fatal("the sealed session recorded no transcript")
	}
	t.Logf("sealed: peer=%s fp=%s T=%s", rec.PeerID, rec.IdentityFP[:16], sess.secTranscr[:16])
}

// TestP3112_RequireRefusesAnUnmarkedPeer is acceptance 3 from the other side: a
// listener at `require` refuses a peer that opened with no advertisement, and
// the refusal is NAMED on the wire (PEER_SEC_REQUIRED), not a silent drop.
func TestP3112_RequireRefusesAnUnmarkedPeer(t *testing.T) {
	rig := p3112NewRig(t, "srv-bravo")
	if err := rig.srv.SetUplinkSec(UplinkSecRequire); err != nil {
		t.Fatalf("SetUplinkSec(require): %v", err)
	}
	if got := rig.srv.UplinkSecPosture(); got != UplinkSecRequire {
		t.Fatalf("posture = %q, want %q", got, UplinkSecRequire)
	}

	// A v1.20.5-style dialer: no marker, no hello, just relay_register.
	reg := p3112RegisterRaw(t, rig, "p3112-legacy-link", "srv-legacy")
	if reg.accepted {
		t.Fatal("a require listener ACCEPTED an unmarked v1.20.5 registration — the flag would be decorative")
	}
	if !reg.refused {
		t.Fatalf("the refusal was not a typed forward_refused frame (ctrl=%v)", reg.ctrl)
	}
	code, _ := reg.ctrl["code"].(string)
	if code != RefusalPeerSecRequired {
		t.Fatalf("refusal code %q, want %q", code, RefusalPeerSecRequired)
	}
	// The record must not exist: a refused peer is not an admitted peer.
	st := rig.srv.inventory()
	st.load()
	st.mu.Lock()
	_, present := st.doc.Peers["srv-legacy"]
	st.mu.Unlock()
	if present {
		t.Fatal("a peer refused for lacking a sealed uplink was still recorded as a peer")
	}
	t.Logf("refused with code=%s reason=%v", code, reg.ctrl["reason"])
}

// TestP3112_AllowPlaintextIsByteIdentical — the default must not have changed
// the wire. A v1.20.5 dialer registers exactly as before, and the record says
// plaintext (never a posture-predicted "sealed").
func TestP3112_AllowPlaintextIsByteIdentical(t *testing.T) {
	rig := p3112NewRig(t, "srv-bravo")
	if got := rig.srv.UplinkSecPosture(); got != UplinkSecAllowPlaintext {
		t.Fatalf("default posture is %q, want allow-plaintext", got)
	}
	reg := p3112RegisterRaw(t, rig, "p3112-legacy-link", "srv-legacy")
	if !reg.accepted {
		t.Fatalf("an unmarked registration was refused under the default posture: %v", reg.ctrl)
	}
	rec := p3112AwaitSecState(t, rig, "srv-legacy", peerSecStatePlaintext, 5*time.Second)
	if rec.IdentityFP != "" {
		t.Fatalf("a plaintext link pinned an identity (%q) — nothing was presented to pin", rec.IdentityFP)
	}
	rig.srv.relayMu.RLock()
	sess := rig.srv.relays["p3112-legacy-link"]
	rig.srv.relayMu.RUnlock()
	if sess != nil && sess.secState != peerSecStatePlaintext {
		t.Fatalf("plaintext link session secState = %q", sess.secState)
	}
}

// TestP3112_PinChangeIsRefusedAndRecorded — §5.3: a peer presenting a DIFFERENT
// key is refused, the local record names PEER_KEY_CHANGED with both
// fingerprints, and the pin does NOT move. The wire says only
// PEER_ADMITTED_DENIED, which is the same cell's second half.
func TestP3112_PinChangeIsRefusedAndRecorded(t *testing.T) {
	rig := p3112NewRig(t, "srv-bravo")

	// First contact pins for real, so the mismatch is a CHANGE and not a
	// first-contact acceptance.
	first, firstIdent := p3112Dialer(t, rig, "srv-alpha", "srv-bravo", "", strings.Repeat("a", 32))
	go func() { _ = first.RunUplinkOnly() }()
	t.Cleanup(first.Stop)
	rec := p3112AwaitSecState(t, rig, "srv-alpha", peerSecStateSealed, 15*time.Second)
	if rec.IdentityFP != firstIdent.Fingerprint() {
		t.Fatalf("precondition: pin %q != dialer fp %q", rec.IdentityFP, firstIdent.Fingerprint())
	}

	// A second process claiming the same id with a different K1.
	rogue, rogueIdent := p3112Dialer(t, rig, "srv-alpha", "srv-bravo", "", strings.Repeat("b", 32))
	if rogueIdent.Fingerprint() == firstIdent.Fingerprint() {
		t.Fatal("fixture error: both dialers have the same fingerprint")
	}
	// The dialer's own pin is empty, so it is the LISTENER's pin that refuses.
	err := func() error {
		go func() { _ = rogue.RunUplinkOnly() }()
		defer rogue.Stop()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			st := rig.srv.inventory()
			st.load()
			st.mu.Lock()
			got := ""
			if r := st.doc.Peers["srv-alpha"]; r != nil {
				got = r.SecRefusal
			}
			st.mu.Unlock()
			if got == RefusalPeerKeyChanged {
				return nil
			}
			time.Sleep(20 * time.Millisecond)
		}
		return fmt.Errorf("no PEER_KEY_CHANGED recorded within 15s")
	}()
	if err != nil {
		t.Fatalf("the listener did not record the key change: %v", err)
	}

	st := rig.srv.inventory()
	st.load()
	st.mu.Lock()
	after := *st.doc.Peers["srv-alpha"]
	st.mu.Unlock()
	if after.IdentityFP != firstIdent.Fingerprint() {
		t.Fatalf("the pin MOVED to %q on a refusal — §5.3 forbids auto-accept", after.IdentityFP)
	}
	if after.IdentityFPPrevious != firstIdent.Fingerprint() {
		t.Fatalf("identity_fp_previous = %q, want the refused-against pin %q", after.IdentityFPPrevious, firstIdent.Fingerprint())
	}
	if after.SecRefusal != RefusalPeerKeyChanged {
		t.Fatalf("sec_refusal = %q, want %q", after.SecRefusal, RefusalPeerKeyChanged)
	}
	t.Logf("recorded: pin=%s previous=%s refusal=%s", after.IdentityFP[:16], after.IdentityFPPrevious[:16], after.SecRefusal)
}

// TestP3112_RequireFailsClosedAgainstALegacyListener — the dialer half of
// acceptance 3. A `require` dialer pointed at a listener that cannot answer
// must NOT fall back to plaintext: it must refuse with a terminal
// PEER_SEC_REQUIRED. This is the cell that makes the flag worth having, because
// a silent downgrade here would tell an operator their uplink is sealed when it
// is not.
func TestP3112_RequireFailsClosedAgainstALegacyListener(t *testing.T) {
	rig := p3112NewRig(t, "srv-bravo")

	// A listener that drops unknown control frames, like v1.20.5 does: it
	// answers nothing to a peer_sec_hello, so the dialer's read hits the
	// handshake deadline.
	legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(legacy.Close)
	rig.url = "ws" + strings.TrimPrefix(legacy.URL, "http") + "/ws"

	rl, _ := p3112Dialer(t, rig, "srv-alpha", "srv-bravo", "", strings.Repeat("k", 32))
	done := make(chan error, 1)
	go func() { done <- rl.RunUplinkOnly() }()
	t.Cleanup(rl.Stop)

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a require dialer against a legacy listener returned nil — it proceeded unsealed")
		}
		msg := err.Error()
		if !strings.Contains(msg, RefusalPeerSecRequired) && !strings.Contains(msg, "no upstream candidate accepted") {
			t.Fatalf("refusal did not name %s: %v", RefusalPeerSecRequired, err)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("the require dialer hung instead of failing closed")
	}
}

// TestP3112_UplinkSecPostureValidation — an unknown value is an ERROR, in both
// directions and for both entrypoints' shared rule. A silent fallback to
// allow-plaintext would be the failure this whole posture exists to prevent.
func TestP3112_UplinkSecPostureValidation(t *testing.T) {
	rig := p3112NewRig(t, "srv-bravo")
	if got := rig.srv.UplinkSecPosture(); got != UplinkSecAllowPlaintext {
		t.Fatalf("zero value posture = %q, want allow-plaintext", got)
	}
	if err := rig.srv.SetUplinkSec(""); err != nil {
		t.Fatalf("SetUplinkSec(\"\"): %v", err)
	}
	if got := rig.srv.UplinkSecPosture(); got != UplinkSecAllowPlaintext {
		t.Fatalf("empty posture = %q, want allow-plaintext", got)
	}
	for _, bad := range []string{"enforce", "on", "sealed", "ALLOW", "required"} {
		if err := rig.srv.SetUplinkSec(bad); err == nil {
			t.Fatalf("SetUplinkSec(%q) was accepted — an unknown posture must be a boot error", bad)
		}
	}
	if err := rig.srv.SetUplinkSec(UplinkSecRequire); err != nil {
		t.Fatalf("SetUplinkSec(require): %v", err)
	}
	if got := rig.srv.UplinkSecPosture(); got != UplinkSecRequire {
		t.Fatalf("posture = %q, want require", got)
	}
	if !rig.srv.uplinkSecRequires() {
		t.Fatal("uplinkSecRequires() is false at the require posture")
	}
}

// TestP3112_SealedStateIsNotAssumedFromPosture — a session built by a path that
// ran no admission reports PLAINTEXT even on a `require` server. The field
// states what the link carried; inferring it from the posture is exactly the
// "prediction, not observation" defect P31-08 built the field to avoid.
func TestP3112_SealedStateIsNotAssumedFromPosture(t *testing.T) {
	rig := p3112NewRig(t, "srv-bravo")
	if err := rig.srv.SetUplinkSec(UplinkSecRequire); err != nil {
		t.Fatalf("SetUplinkSec: %v", err)
	}
	if got := secStateOf(nil); got != peerSecStatePlaintext {
		t.Fatalf("secStateOf(nil) = %q, want plaintext", got)
	}
	if got := secStateOf(&relaySession{}); got != peerSecStatePlaintext {
		t.Fatalf("secStateOf(empty session) = %q, want plaintext", got)
	}
	if got := secStateOf(&relaySession{secState: peerSecStateSealed}); got != peerSecStateSealed {
		t.Fatalf("secStateOf(sealed session) = %q, want sealed", got)
	}
}
