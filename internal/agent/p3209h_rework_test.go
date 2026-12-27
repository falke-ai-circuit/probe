package agent

// P32-09H — rework closing the P32-09G residual F1: the walk-ending latch
// (refusalEndsWalk) must be lifted ONLY on evidence that the peer ADMITTED the
// session, never merely because a connection returned without a refusal frame.
//
//	Cell 1 (F1): cand0 sends FORWARD_AGENT_REVOKED, then accepts the next dial
//	    and closes it at once with no frame (not an admission) — the walk must
//	    stay on cand0: cand1 dials == 0, hops == 0, no [failover] hop= line.
//	Cell 2 (clear is admission-driven): cand0 sends FORWARD_AGENT_REVOKED, then
//	    ADMITS the next session (reads registration, sends a benign frame), then
//	    drops it — that admitted session lifts the latch, so the transport drop
//	    moves the walk to cand1. This is the cell that reddens when the clear
//	    is removed (M_CLEAR).

import (
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3209hPeer is cand0 for both cells: the FIRST connection answers the hello
// with a FORWARD_AGENT_REVOKED refusal frame and closes. Later connections
// either close at once with no frame (admitFrames == "") or read the
// registration, send one benign server frame, then close (admitted).
func p3209hPeer(t *testing.T, admitFrame string) (wsURL string, dials *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	var refused atomic.Bool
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
		if refused.CompareAndSwap(false, true) {
			_ = conn.WriteMessage(websocket.TextMessage,
				[]byte(`{"type":"error","error":{"code":"FORWARD_AGENT_REVOKED","message":"agent revoked (p3209h)"}}`))
			time.Sleep(50 * time.Millisecond)
			return
		}
		if admitFrame != "" {
			// This session is ADMITTED: the peer sends a benign server frame
			// (not a refusal), then drops the link.
			_ = conn.WriteMessage(websocket.TextMessage, []byte(admitFrame))
			time.Sleep(80 * time.Millisecond)
		}
		// no frame at all (or after the admitted frame): close with no error
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws", &n
}

// TestP3209H_F1_NonAdmittedSessionDoesNotLiftLatch — after a refusal on cand0,
// cand0 accepts the next dial and closes it without a frame. That is NOT an
// admission, so the latch holds: cand1 is never dialled and no hop is logged.
func TestP3209H_F1_NonAdmittedSessionDoesNotLiftLatch(t *testing.T) {
	revokeURL, revokeDials := p3209hPeer(t, "")
	goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)

	a := p3205Agent([]string{revokeURL, goodURL}, 400*time.Millisecond)
	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	_, stop := p3205Run(a)
	time.Sleep(1500 * time.Millisecond)
	stop()

	if got := revokeDials.Load(); got < 2 {
		t.Fatalf("candidate 0 dialled %d times, want >= 2 (refusal, then a half-closed dial) — the cell did not exercise the non-admitted path", got)
	}
	if got := goodDials.Load(); got != 0 {
		t.Fatalf("a non-admitted (no-frame) session on candidate 0 lifted the refusal latch: candidate 1 dialled %d times, want 0", got)
	}
	if hops := a.FailoverHops(); hops != 0 {
		t.Fatalf("FailoverHops() = %d, want 0 (the refusal on candidate 0 ends the walk at candidate 0)", hops)
	}
	if code, _ := a.PolicyRefusal(); code != "FORWARD_AGENT_REVOKED" {
		t.Fatalf("PolicyRefusal() code = %q, want FORWARD_AGENT_REVOKED", code)
	}
	if strings.Contains(cap.String(), "[failover] hop=") {
		t.Fatalf("a [failover] hop line was emitted after a non-admitted session on the refusing candidate:\n%s", cap.String())
	}
	t.Logf("F1(H): cand0 dials=%d cand1 dials=%d hops=%d", revokeDials.Load(), goodDials.Load(), a.FailoverHops())
}

// TestP3209H_AdmittedSessionLiftsLatch — the latch is lifted by an ADMITTED
// session on cand0 (a server frame read on the registered socket), so the
// following transport drop is allowed to move the walk to cand1. Removing the
// admission-driven clear (M_CLEAR) leaves the walk stuck on cand0 and reddens
// this cell.
func TestP3209H_AdmittedSessionLiftsLatch(t *testing.T) {
	revokeURL, revokeDials := p3209hPeer(t, `{"type":"ping","id":"p3209h-ping"}`)
	goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)

	a := p3205Agent([]string{revokeURL, goodURL}, 400*time.Millisecond)
	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	_, stop := p3205Run(a)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && goodDials.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	stop()

	if got := revokeDials.Load(); got < 2 {
		t.Fatalf("candidate 0 dialled %d times, want >= 2 (refusal, then the admitted session)", got)
	}
	if got := goodDials.Load(); got == 0 {
		t.Fatalf("after an ADMITTED session on candidate 0 dropped, the walk never advanced to candidate 1 (hops=%d); the admission clear is not wired:\n%s",
			a.FailoverHops(), cap.String())
	}
	if hops := a.FailoverHops(); hops == 0 {
		t.Fatalf("candidate 1 dialled but FailoverHops() = 0 (hop counter not incremented)")
	}
	t.Logf("admitted-lift: cand0 dials=%d cand1 dials=%d hops=%d", revokeDials.Load(), goodDials.Load(), a.FailoverHops())
}
