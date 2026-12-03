package server

// P31-50 — THE SILENT DOWNGRADE HAS TO SAY SOMETHING.
//
// WHY THIS FILE EXISTS. `l1AdmitListener` (l1_sec.go:174) decides the plaintext
// branch BEFORE any hello exists, so a peer that IS PINNED — peerIdentityPin
// returns (fp, true) — was admitted with the pin never consulted and nothing
// recorded that it happened. P31-49 measured the consequence with a throwaway
// probe and closed with that limitation named. This cell pins the fix: the
// admission is unchanged (it IS the v1.20.5 rollback behaviour P31-49 proves)
// and it now leaves TWO marks — a named log line and a counter on the existing
// sec surface.
//
// THE CONSTRAINT, WHICH IS THE WHOLE POINT: this unit must NOT refuse the peer.
// TestP3149_DowngradeAdmitsThePeerRequireRefused is run alongside this cell for
// exactly that reason; if a refusal had been added here, that cell goes red.
//
// BOTH DIRECTIONS ARE CELLS, because the direction that keeps the signal honest
// is B:
//
//	A  pin in force + plaintext admission  → log line PRESENT, counter +1,
//	                                          and the peer is still ADMITTED.
//	B  no pin       + plaintext admission  → log line ABSENT, counter unchanged.
//
// A signal that fires on every plaintext admission is noise an operator filters
// out, which is indistinguishable from the silence this unit removes.

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3150LogCapture is a mutex-guarded log sink. The signal is written from the
// arrival goroutine while the test reads it, so an unguarded bytes.Buffer would
// be a data race in the cell itself.
type p3150LogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *p3150LogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *p3150LogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// p3150Capture installs the sink for the duration of the cell and returns it.
func p3150Capture(t *testing.T) *p3150LogCapture {
	t.Helper()
	c := &p3150LogCapture{}
	prev := log.Writer()
	log.SetOutput(c)
	t.Cleanup(func() { log.SetOutput(prev) })
	return c
}

// p3150AwaitSignal waits, bounded, for a needle to appear (want=true) or for a
// settle window to pass without it (want=false). The negative arm cannot prove
// absence by polling forever, so it waits a bounded window and then asserts on
// the whole captured log — and the cell states that limit rather than claiming
// an infinite proof.
func p3150AwaitSignal(t *testing.T, c *p3150LogCapture, needle string, want bool, what string) string {
	t.Helper()
	if want {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if s := c.String(); bytes.Contains([]byte(s), []byte(needle)) {
				return s
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s: %q never appeared in the log; log=%q", what, needle, c.String())
	}
	// Negative arm: give the arrival path time to log if it were going to
	// (registration has already answered by the time the caller gets here).
	time.Sleep(150 * time.Millisecond)
	s := c.String()
	if bytes.Contains([]byte(s), []byte(needle)) {
		t.Fatalf("%s: %q appeared for a peer with NO pin — the signal is noise, not a signal; log=%q",
			what, needle, s)
	}
	return s
}

// p3150Register sends a v1.20.5 registration (no hello, no X-PROBE-Sec, no
// ?sec=) and returns whether it was admitted, the refusal code if not, and the
// RAW answer bytes — the oracle check needs the bytes, not a decoded shape.
func p3150Register(t *testing.T, rig *p3149Rig, peerID string) (accepted bool, code string, raw []byte, conn *websocket.Conn) {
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
			"version": "1.20.5",
			// host_id is per-peer on purpose: P30-17's one-uplink-per-host
			// guard refuses a second registration claiming a host already held,
			// so a shared value here would refuse the second peer for a reason
			// that has nothing to do with the admission under test.
			"host_id":     "p3150-host-" + peerID,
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
		return true, "", body, conn
	case "forward_refused":
		c, _ := ctrl["code"].(string)
		return false, c, body, conn
	}
	t.Fatalf("%s: answer type = %v, want peer_hello or forward_refused", peerID, ctrl["type"])
	return false, "", nil, conn
}

// p3150SetPin records a pin for a peer the way an OPERATOR does — POST
// /api/v1/peers with identity_fp (§5.3's D14 act), not by poking the store.
// enabled:false so no dialer is spawned: this cell is about the LISTENER
// admitting an inbound registration, and a live connector to a dummy URL would
// only add noise to the log the cell is reading.
func p3150SetPin(t *testing.T, rig *p3149Rig, peerID, fp string) {
	t.Helper()
	body, err := json.Marshal(map[string]interface{}{
		"id":          peerID,
		"upstream":    "ws://127.0.0.1:9/ws",
		"token":       "test-token",
		"enabled":     false,
		"identity_fp": fp,
	})
	if err != nil {
		t.Fatalf("marshal peer body: %v", err)
	}
	rec := doJSON(rig.srv, "POST", "/api/v1/peers", json.RawMessage(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/peers: status %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	// The pin must be IN FORCE for the assertion below to mean anything.
	got, ok := rig.srv.peerIdentityPin(peerID)
	if !ok || got != fp {
		t.Fatalf("precondition: peerIdentityPin(%q) = (%q, %v), want (%q, true)", peerID, got, ok, fp)
	}
}

// TestP3150_PinnedPeerAdmittedUnsealedIsSignalled — DIRECTION A.
//
// A pinned peer arrives with no advertisement. The server ADMITS it (unchanged
// rollback behaviour), and says so in two places: the named log line carrying
// the peer id and the pin, and a counter on the surface an operator reads.
func TestP3150_PinnedPeerAdmittedUnsealedIsSignalled(t *testing.T) {
	logs := p3150Capture(t)

	const (
		selfID = "srv-p3150-listener"
		peerID = "srv-p3150-pinned"
		// The pin this cell SETS. A value nobody presented: the whole point is
		// that on this branch nothing is presented to compare it with.
		pin = "00000000000000000000000000000000000000000000000000000000000000ff"
	)

	rig := p3149Boot(t, t.TempDir(), selfID, UplinkSecAllowPlaintext)
	defer rig.stop()

	p3150SetPin(t, rig, peerID, pin)

	before := rig.srv.SecCounters().L1Listener.PinnedUnsealedAdmitted
	if before != 0 {
		t.Fatalf("precondition: counter starts at %d, want 0", before)
	}

	accepted, code, _, conn := p3150Register(t, rig, peerID)
	if !accepted {
		t.Fatalf("THE CONSTRAINT IS BROKEN: the pinned peer was REFUSED (code=%q) — this unit must make the "+
			"downgrade audible, never stricter; P31-49's rollback cell depends on this admission", code)
	}

	// (1) THE LOG LINE — in words an operator can grep, naming the peer, the
	// pin it holds, and the fact that the admission negotiated nothing.
	line := l1DowngradeSignal + " peer=" + peerID + " pin=" + pin
	logsOut := p3150AwaitSignal(t, logs, line, true, "direction A")
	t.Logf("A/LOG: %s", l1DowngradeSignal+" peer=… pin=… present in the captured log")
	t.Logf("A/LOG-CONTEXT: %s", p3150LineWith(logsOut, l1DowngradeSignal))

	// (2) THE COUNTER — accessor and the operator's surface, same number.
	after := rig.srv.SecCounters().L1Listener.PinnedUnsealedAdmitted
	if after != before+1 {
		t.Fatalf("counter = %d after one pinned unsealed admission, want %d — the log said it happened and the "+
			"number did not move, so the fact is a string nobody counts", after, before+1)
	}
	httpVal := p3114Num(t, p3114Sec(t, rig.srv), "l1_listener", "pinned_unsealed_admitted")
	if httpVal != after {
		t.Fatalf("HTTP sec.l1_listener.pinned_unsealed_admitted = %d but SecCounters() = %d — the handler is "+
			"reading something other than the accessor", httpVal, after)
	}

	// (3) THE ADMISSION STILL STANDS, on the record — this is the half that
	// proves the signal did not become a refusal.
	rec := p3149AwaitPeer(t, rig.srv, peerID, peerSecStatePlaintext, 10*time.Second)
	if rec.Admission != peerAdmissionAdmitted {
		t.Fatalf("record admission = %q, want %q", rec.Admission, peerAdmissionAdmitted)
	}
	// THE PIN IS STILL IN FORCE, and the record still says nothing was
	// presented. Both halves are the measured shape of the gap: the pin lives
	// in default_peers (operator intent), so peerIdentityPin answers it, while
	// identity_fp on the OBSERVED record stays empty because this link carried
	// no identity at all. Asserting the empty field keeps the cell honest about
	// what the downgrade leaves behind.
	if got, ok := rig.srv.peerIdentityPin(peerID); !ok || got != pin {
		t.Fatalf("peerIdentityPin(%q) = (%q, %v) after the admission, want the pin %q still in force", peerID, got, ok, pin)
	}
	if rec.IdentityFP != "" {
		t.Fatalf("observed record identity_fp = %q on a link that presented nothing, want empty — a value here "+
			"would mean the pin had been consulted on a branch where no key exists", rec.IdentityFP)
	}
	if rec.SecRefusal != "" {
		t.Fatalf("an ADMITTED peer carries sec_refusal=%q — the signal must not read as a refusal", rec.SecRefusal)
	}
	rig.srv.relayMu.RLock()
	sess := rig.srv.relays[peerID]
	rig.srv.relayMu.RUnlock()
	if sess == nil {
		t.Fatalf("no live relay session for %q — the registration answered but did not reach the session table", peerID)
	}
	if got := secStateOf(sess); got != peerSecStatePlaintext {
		t.Fatalf("session secState = %q, want %q", got, peerSecStatePlaintext)
	}
	_ = conn.Close()

	t.Logf("A: pinned peer %s ADMITTED unsealed — log line present, counter %d→%d, "+
		"sec.l1_listener.pinned_unsealed_admitted=%d, record admission=%q sec_state=%q",
		peerID, before, after, httpVal, rec.Admission, rec.SecState)
}

// TestP3150_UnpinnedPeerAdmittedUnsealedIsSilent — DIRECTION B.
//
// The same arrival with NO pin must leave no mark: no log line, no counter
// movement. This is the direction that keeps direction A honest.
func TestP3150_UnpinnedPeerAdmittedUnsealedIsSilent(t *testing.T) {
	logs := p3150Capture(t)

	const (
		selfID = "srv-p3150-listener-b"
		peerID = "srv-p3150-unpinned"
	)

	rig := p3149Boot(t, t.TempDir(), selfID, UplinkSecAllowPlaintext)
	defer rig.stop()

	// PRECONDITION: genuinely no pin — neither the observed record nor an
	// operator default_peers entry.
	if pin, ok := rig.srv.peerIdentityPin(peerID); ok {
		t.Fatalf("precondition: a pin is already in force (%q) — this cell would be direction A", pin)
	}

	before := rig.srv.SecCounters().L1Listener.PinnedUnsealedAdmitted

	accepted, code, _, conn := p3150Register(t, rig, peerID)
	if !accepted {
		t.Fatalf("an unpinned plaintext peer was refused (code=%q) under allow-plaintext", code)
	}

	// The signal must be ABSENT — for this peer id specifically, and for the
	// named token at all.
	p3150AwaitSignal(t, logs, l1DowngradeSignal, false, "direction B")
	p3150AwaitSignal(t, logs, "peer="+peerID+" pin=", false, "direction B")

	after := rig.srv.SecCounters().L1Listener.PinnedUnsealedAdmitted
	if after != before {
		t.Fatalf("counter moved %d→%d for a peer with NO pin — the signal fires on every plaintext admission, "+
			"which is noise an operator filters out (indistinguishable from the silence this unit fixes)",
			before, after)
	}
	httpVal := p3114Num(t, p3114Sec(t, rig.srv), "l1_listener", "pinned_unsealed_admitted")
	if httpVal != 0 {
		t.Fatalf("HTTP sec.l1_listener.pinned_unsealed_admitted = %d for an unpinned arrival, want 0", httpVal)
	}

	rec := p3149AwaitPeer(t, rig.srv, peerID, peerSecStatePlaintext, 10*time.Second)
	if rec.Admission != peerAdmissionAdmitted {
		t.Fatalf("record admission = %q, want %q", rec.Admission, peerAdmissionAdmitted)
	}
	if rec.IdentityFP != "" {
		t.Fatalf("an unsealed, unpinned arrival pinned an identity (%q) — nothing was presented to pin", rec.IdentityFP)
	}
	_ = conn.Close()

	t.Logf("B: unpinned peer %s ADMITTED unsealed — no %s line, counter stayed %d (HTTP %d), record identity_fp empty",
		peerID, l1DowngradeSignal, after, httpVal)
}

// TestP3150_SignalIsNotAWireOracle — acceptance 4, MEASURED on the bytes.
//
// The answer a pinned peer receives must be byte-identical to the answer an
// unpinned peer receives on the same server: nothing on the wire tells the peer
// it was admitted while pinned, reveals the pin, or distinguishes it from any
// other plaintext admission.
func TestP3150_SignalIsNotAWireOracle(t *testing.T) {
	_ = p3150Capture(t) // the log is not the subject here; keep the sink consistent

	const (
		selfID  = "srv-p3150-listener-c"
		pinned  = "srv-p3150-oracle-pinned"
		plain   = "srv-p3150-oracle-plain"
		pin     = "11111111111111111111111111111111111111111111111111111111111111aa"
	)

	rig := p3149Boot(t, t.TempDir(), selfID, UplinkSecAllowPlaintext)
	defer rig.stop()

	p3150SetPin(t, rig, pinned, pin)

	accepted1, _, rawPinned, c1 := p3150Register(t, rig, pinned)
	if !accepted1 {
		t.Fatalf("the pinned peer was refused — this cell needs the admission to compare answers")
	}
	accepted2, _, rawPlain, c2 := p3150Register(t, rig, plain)
	if !accepted2 {
		t.Fatalf("the unpinned peer was refused")
	}
	_ = c1.Close()
	_ = c2.Close()

	if !bytes.Equal(rawPinned, rawPlain) {
		t.Fatalf("the answer to a PINNED peer differs from the answer to an UNPINNED one — that difference is an "+
			"oracle a prober can read:\n pinned: %s\n plain : %s", rawPinned, rawPlain)
	}
	if bytes.Contains(rawPinned, []byte(pin)) || bytes.Contains(rawPinned, []byte(l1DowngradeSignal)) {
		t.Fatalf("the answer frame carries the pin or the signal name: %s", rawPinned)
	}
	t.Logf("oracle check: %d-byte answer identical for both peers; contains neither the pin nor %q: %s",
		len(rawPinned), l1DowngradeSignal, rawPinned)
}

// p3150LineWith returns the log line carrying needle, for quoting in the cell's
// output. Reading the line back is what makes "the log says it" a quoted fact
// in the artefact rather than a claim about the format string.
func p3150LineWith(s, needle string) string {
	for _, line := range bytes.Split([]byte(s), []byte("\n")) {
		if bytes.Contains(line, []byte(needle)) {
			return string(line)
		}
	}
	return "<no line carrying " + needle + ">"
}
