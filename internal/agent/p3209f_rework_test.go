package agent

// P32-09F — rework cells closing the P32-09 adversarial gate findings.
//
//	F1: a PEER_ADMITTED_DENIED refusal frame on candidate 0 is classified as a
//	    policy refusal (protocol.IsPeerRefusalCode + the policyRefusalLine
//	    branch) and does NOT advance the walk: candidate 1 is never dialled.
//	F2: the refusal latch persists past takePolicyRefused: after a
//	    FORWARD_AGENT_REVOKED refusal on candidate 0, candidate 0 becoming
//	    unreachable (a later transport failure on the SAME candidate) does NOT
//	    advance the walk.
//	F3: dual + a PINNED candidate whose sealed handshake is refused (pin
//	    mismatch) fails closed — no plaintext fallback, candidate 1 never
//	    dialled, the refusal is visible.

import (
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// TestP3209F_F1_PeerRefusalFrameDoesNotHop — candidate 0 upgrades, answers the
// hello with a PEER_ADMITTED_DENIED error frame and closes; candidate 1 holds
// open and MUST never be dialled, no [failover] line, no hop.
func TestP3209F_F1_PeerRefusalFrameDoesNotHop(t *testing.T) {
	const frame = `{"type":"error","error":{"code":"PEER_ADMITTED_DENIED","message":"peer refused admission (p3209f)"}}`
	refuseURL, refuseDials := p3205FrameRefusalServer(t, frame)
	goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)

	a := p3205Agent([]string{refuseURL, goodURL}, 400*time.Millisecond)
	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	_, stop := p3205Run(a)
	time.Sleep(1200 * time.Millisecond)
	stop()

	if refuseDials.Load() < 1 {
		t.Fatalf("candidate 0 never dialled — the cell is not measuring the refusal path")
	}
	if got := goodDials.Load(); got != 0 {
		t.Fatalf("PEER_ADMITTED_DENIED on candidate 0 advanced the walk: candidate 1 dialled %d times, want 0", got)
	}
	if hops := a.FailoverHops(); hops != 0 {
		t.Fatalf("FailoverHops() = %d after a PEER_ADMITTED_DENIED refusal, want 0", hops)
	}
	if code, _ := a.PolicyRefusal(); code != protocol.CodePeerAdmittedDenied {
		t.Fatalf("PolicyRefusal() code = %q, want %q", code, protocol.CodePeerAdmittedDenied)
	}
	if !strings.Contains(cap.String(), "[policy] refusal: PEER_ADMITTED_DENIED") {
		t.Fatalf("the PEER_ADMITTED_DENIED refusal was not named in the log:\n%s", cap.String())
	}
	if strings.Contains(cap.String(), "[failover] hop=") {
		t.Fatalf("a [failover] line was emitted after a PEER_ADMITTED_DENIED refusal:\n%s", cap.String())
	}
	t.Logf("F1: cand0 dials=%d cand1 dials=%d hops=%d PolicyRefusal=%q",
		refuseDials.Load(), goodDials.Load(), a.FailoverHops(), protocol.CodePeerAdmittedDenied)
}

// p3209fRevokeThenGoneServer upgrades one connection, reads the hello, writes
// a FORWARD_AGENT_REVOKED refusal frame and closes. The returned closeListener
// shuts the listener down so subsequent dials fail at transport.
func p3209fRevokeThenGoneServer(t *testing.T) (wsURL string, dials *atomic.Int64, closeListener func()) {
	t.Helper()
	var n atomic.Int64
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage,
			[]byte(`{"type":"error","error":{"code":"FORWARD_AGENT_REVOKED","message":"agent revoked (p3209f)"}}`))
		time.Sleep(50 * time.Millisecond)
	})
	ts := httptest.NewServer(mux)
	var once sync.Once
	closeListener = func() { once.Do(ts.Close) }
	t.Cleanup(func() { once.Do(ts.Close) })
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws", &n, closeListener
}

// TestP3209F_F2_RefusalLatchPersistsOverLaterTransportFailure — cand0 sends
// FORWARD_AGENT_REVOKED, then its listener is closed: the next dial fails at
// transport. The walk must stay on cand0 (latch persists) — cand1 dials == 0,
// hop count == 0 — even though takePolicyRefused already cleared the momentary
// latch on the previous loop iteration.
func TestP3209F_F2_RefusalLatchPersistsOverLaterTransportFailure(t *testing.T) {
	revokeURL, revokeDials, closeListener := p3209fRevokeThenGoneServer(t)
	goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)

	a := p3205Agent([]string{revokeURL, goodURL}, 400*time.Millisecond)
	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	_, stop := p3205Run(a)

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if code, _ := a.PolicyRefusal(); code == "FORWARD_AGENT_REVOKED" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if code, _ := a.PolicyRefusal(); code != "FORWARD_AGENT_REVOKED" {
		stop()
		t.Fatalf("refusal frame never classified before the listener close (PolicyRefusal=%q)", code)
	}
	// The refusing candidate now becomes unreachable: the very next dial fails
	// at transport (connection refused), the F2 path.
	closeListener()
	time.Sleep(1200 * time.Millisecond)
	stop()

	if got := goodDials.Load(); got != 0 {
		t.Fatalf("after FORWARD_AGENT_REVOKED + candidate 0 unreachable, candidate 1 dialled %d times, want 0 (the refusal latch did not persist)", got)
	}
	if hops := a.FailoverHops(); hops != 0 {
		t.Fatalf("FailoverHops() = %d, want 0 (a refusal on candidate 0 ends the walk at candidate 0)", hops)
	}
	if !strings.Contains(cap.String(), "connection refused") {
		t.Fatalf("the cell never exercised a transport failure after the refusal (no 'connection refused' in the log):\n%s", cap.String())
	}
	if strings.Contains(cap.String(), "[failover] hop=") {
		t.Fatalf("a [failover] line was emitted after the refusal latch was supposed to persist:\n%s", cap.String())
	}
	t.Logf("F2: cand0 refusal dials=%d, cand1 dials=%d, hops=%d", revokeDials.Load(), goodDials.Load(), a.FailoverHops())
}

// TestP3209F_F3_DualPinnedRefusalFailsClosed — dual posture, candidate 0 is
// PINNED to k1a but answers the sealed handshake with k1b (pin mismatch → a
// named PEER_SEC_REQUIRED refusal). The agent must NOT fall back plaintext
// (conns stays 1), must not dial candidate 1, and the refusal must be visible.
func TestP3209F_F3_DualPinnedRefusalFailsClosed(t *testing.T) {
	p3110aShortWait(t)
	pinK1 := p3206Identity(t, "srv-a", 21)
	wrongK1 := p3206Identity(t, "srv-b", 22)
	goodPin := p3206Identity(t, "srv-c", 23)
	peerA, urlA := p3206StartPeer(t, wrongK1, "p3209f-srv-0", false)
	peerB, urlB := p3206StartPeer(t, goodPin, "p3209f-srv-1", false)

	a := p3206Agent(t,
		[]string{urlA, urlB},
		[]string{p3206PinHex(pinK1), p3206PinHex(goodPin)},
		AgentSecDual)

	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	done, stop := p3205Run(a)
	defer stop()
	var err error
	select {
	case err = <-done:
	case <-time.After(6 * time.Second):
		t.Fatalf("dual + pinned + pin mismatch did not fail closed (agent kept running); cand0 conns=%d cand1 conns=%d log:\n%s",
			peerA.conns.Load(), peerB.conns.Load(), cap.String())
	}
	if err == nil {
		t.Fatal("runOutbound returned nil: a pinned candidate fell back to plaintext after a refused sealed handshake")
	}
	code, ok := IsSealedRefusal(err)
	if !ok {
		t.Fatalf("error = %v (%T), want a typed *SealedRefusal", err, err)
	}
	if code != protocol.CodePeerSecRequired {
		t.Fatalf("refusal code = %q, want %q", code, protocol.CodePeerSecRequired)
	}
	if got := peerA.conns.Load(); got != 1 {
		t.Fatalf("candidate 0 conns = %d, want 1 (the refusal must not be followed by a plaintext dial)", got)
	}
	if got := peerB.conns.Load(); got != 0 {
		t.Fatalf("candidate 1 dialled %d times after the pin refusal on candidate 0, want 0", got)
	}
	if got := a.SecState(); got != agentSecStatePlaintext {
		t.Fatalf("SecState = %q, want plaintext (no sealed session was established)", got)
	}
	if !strings.Contains(cap.String(), "FAIL CLOSED (PEER_SEC_REQUIRED)") {
		t.Fatalf("the refusal is not visible as a FAIL CLOSED line:\n%s", cap.String())
	}
	t.Logf("F3: dual + pinned + pin mismatch -> %s conns=%d, cand1 conns=%d, err=%v",
		code, peerA.conns.Load(), peerB.conns.Load(), err)
}
