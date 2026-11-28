package server

// P28-01 — flood bound for the refusal logs.
//
// TestP2801_HelloFloodLogBounded drives 10,000 refused plaintext hellos at an
// e2e-active server and asserts BOTH halves of the contract:
//   - every attempt is still refused with E2E_KEY_REQUIRED (count == 10,000),
//   - the refusal log stays constant-order instead of proportional to attempts.
//
// TestP2801_FrameFloodLogBounded does the same for the post-registration
// plaintext-frame refusal on a single registered connection.
//
// TestP2801_ThrottleSemantics pins the throttle itself with a fake clock:
// per-peer dedupe keyed on host (not host:port), suppression, the periodic
// summary carrying the suppressed count + last remote, window rollover, and
// the hard line cap that also bounds the map.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p2801LogCapture counts log lines under the standard logger.
type p2801LogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *p2801LogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *p2801LogCapture) count(needle string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Count(c.buf.String(), needle)
}

func (c *p2801LogCapture) totalLines() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Count(c.buf.String(), "\n")
}

// p2801CaptureLog redirects the standard logger for the duration of a test and
// restores it (and the P28-01 throttles) on cleanup.
func p2801CaptureLog(t *testing.T) *p2801LogCapture {
	t.Helper()
	c := &p2801LogCapture{}
	prevW := log.Writer()
	prevFlags := log.Flags()
	prevPrefix := log.Prefix()
	log.SetOutput(c)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(prevW)
		log.SetFlags(prevFlags)
		log.SetPrefix(prevPrefix)
	})
	return c
}

// p2801ResetThrottles restores production-shaped throttles so a test observes
// only its own refusals.
func p2801ResetThrottles() {
	plaintextHelloRefusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)
	plaintextFrameRefusals = newRefusalLogThrottle(refusalLogWindow, refusalLogMaxLinesPerWindow)
}

// TestP2801_HelloFloodLogBounded — acceptance item 1. 10,000 plaintext hellos
// against an e2e-active server: exactly 10,000 typed refusals, bounded log.
func TestP2801_HelloFloodLogBounded(t *testing.T) {
	const attempts = 10000
	srv, wsURL := p2312StartWSServer(t)

	capture := p2801CaptureLog(t)
	p2801ResetThrottles()

	// plaintext on purpose: this is the refused shape
	info, _ := json.Marshal(protocol.AgentInfo{Name: "p2801-flood", Version: "1", OS: "linux", Arch: "amd64", Mode: "outbound"})
	hello, _ := json.Marshal(protocol.Envelope{ID: "agent-info", Type: "agent_info", Result: info})

	header := http.Header{"Authorization": []string{"Bearer test-token"}}
	dialer := &websocket.Dialer{HandshakeTimeout: 5 * time.Second}

	refused := 0
	start := time.Now()
	for i := 0; i < attempts; i++ {
		conn, _, err := dialer.Dial(wsURL, header)
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
			t.Fatalf("hello write %d: %v", i, err)
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, data, err := conn.ReadMessage()
		conn.Close()
		if err != nil {
			t.Fatalf("refusal read %d: %v", i, err)
		}
		var refusal protocol.Envelope
		if err := json.Unmarshal(data, &refusal); err != nil {
			t.Fatalf("refusal %d not JSON: %v (%q)", i, err, data)
		}
		if refusal.Error == nil || refusal.Error.Code != "E2E_KEY_REQUIRED" {
			t.Fatalf("refusal %d code: got %+v, want E2E_KEY_REQUIRED", i, refusal.Error)
		}
		refused++
	}
	elapsed := time.Since(start)

	if refused != attempts {
		t.Fatalf("refused connections: got %d, want exactly %d", refused, attempts)
	}
	if _, err := srv.registry.GetHealth("p2801-flood"); err == nil {
		t.Fatal("plaintext agent was registered — posture changed, not just logging")
	}

	firstLines := capture.count("refusing plaintext agent hello")
	summaries := capture.count("refused %d") + capture.count("plaintext hello(s) since last report")
	throttledTotal := capture.count("refusing plaintext agent hello") + capture.count("plaintext hello(s) since last report")

	t.Logf("attempts=%d elapsed=%s refused=%d", attempts, elapsed, refused)
	t.Logf("log: first-occurrence lines=%d summary lines=%d throttled-total=%d (pre-fix would be %d)",
		firstLines, summaries, throttledTotal, attempts)
	t.Logf("captured log (%d lines total):\n%s", capture.totalLines(), capture.buf.String())

	if firstLines > refusalLogMaxLinesPerWindow {
		t.Fatalf("first-occurrence lines: got %d, bound is %d (maxLinesPerWindow)", firstLines, refusalLogMaxLinesPerWindow)
	}
	if throttledTotal > refusalLogMaxLinesPerWindow+2 {
		t.Fatalf("throttled hello-refusal log: got %d lines for %d attempts, bound is %d (constant order)", throttledTotal, attempts, refusalLogMaxLinesPerWindow+2)
	}
	if throttledTotal >= attempts/100 {
		t.Fatalf("log lines %d not constant order against %d attempts", throttledTotal, attempts)
	}
}

// TestP2801_FrameFloodLogBounded — acceptance item 1 for the second emitter
// site: a registered agent that sends plaintext in a loop gets one typed
// refusal per frame and a bounded log.
func TestP2801_FrameFloodLogBounded(t *testing.T) {
	const attempts = 10000
	srv, wsURL := p2312StartWSServer(t)

	capture := p2801CaptureLog(t)
	p2801ResetThrottles()

	conn := p2314Dial(t, wsURL)
	mgr := crypto.NewManager("test-token", true)
	info, _ := json.Marshal(protocol.AgentInfo{Name: "p2801-frame", Version: "1", OS: "linux", Arch: "amd64", Mode: "outbound"})
	hello, _ := json.Marshal(protocol.Envelope{ID: "agent-info", Type: "agent_info", Result: info})
	sealed, err := mgr.Encrypt(hello)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, sealed); err != nil {
		t.Fatalf("sealed hello: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !registered(srv, "p2801-frame") {
		if time.Now().After(deadline) {
			t.Fatal("sealed hello never registered")
		}
		time.Sleep(10 * time.Millisecond)
	}

	refused := 0
	start := time.Now()
	for i := 0; i < attempts; i++ {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"id":"p","type":"ping"}`)); err != nil {
			t.Fatalf("plaintext frame %d: %v", i, err)
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("refusal read %d: %v", i, err)
		}
		var refusal protocol.Envelope
		if err := json.Unmarshal(data, &refusal); err != nil {
			t.Fatalf("refusal %d not JSON: %v (%q)", i, err, data)
		}
		if refusal.Error == nil || !strings.Contains(refusal.Error.Code, "E2E_KEY_REQUIRED") {
			t.Fatalf("refusal %d code: got %+v", i, refusal.Error)
		}
		refused++
	}

	firstLines := capture.count("plaintext frame from")
	throttledTotal := firstLines + capture.count("plaintext frame(s) since last report")
	t.Logf("attempts=%d elapsed=%s refused=%d first-lines=%d throttled-total=%d",
		attempts, time.Since(start), refused, firstLines, throttledTotal)

	if refused != attempts {
		t.Fatalf("refused frames: got %d, want exactly %d", refused, attempts)
	}
	if firstLines > refusalLogMaxLinesPerWindow {
		t.Fatalf("frame refusal first-occurrence lines: got %d, bound %d", firstLines, refusalLogMaxLinesPerWindow)
	}
	if throttledTotal > refusalLogMaxLinesPerWindow+2 {
		t.Fatalf("throttled frame-refusal log: got %d lines, bound %d", throttledTotal, refusalLogMaxLinesPerWindow+2)
	}
}

// TestP2801_ThrottleSemantics pins the mechanics with a fake clock.
func TestP2801_ThrottleSemantics(t *testing.T) {
	now := time.Unix(1700000000, 0)
	th := newRefusalLogThrottle(30*time.Second, 2)
	th.now = func() time.Time { return now }
	var lines []string
	th.logf = func(format string, args ...interface{}) {
		if strings.Contains(format, "%") {
			lines = append(lines, fmt.Sprintf(format, args...))
			return
		}
		lines = append(lines, format)
	}

	c := helloRefusalClass
	// 1. first occurrence from peer A: one line, carries the full remote addr.
	th.refused(c, "10.0.0.1:1000")
	// 2. same host, new ephemeral port (reconnect loop): suppressed.
	th.refused(c, "10.0.0.1:1001")
	th.refused(c, "10.0.0.1:1002")
	if len(lines) != 1 {
		t.Fatalf("after 3 refusals from one host: got %d lines, want 1: %q", len(lines), lines)
	}
	if !strings.Contains(lines[0], "remote=10.0.0.1:1000") {
		t.Fatalf("first line must carry the remote addr: %q", lines[0])
	}
	// 3. second peer: second line (cap is 2).
	th.refused(c, "10.0.0.2:2000")
	if len(lines) != 2 {
		t.Fatalf("second peer: got %d lines, want 2: %q", len(lines), lines)
	}
	// 4. third peer: cap reached, suppressed into the summary counter.
	th.refused(c, "10.0.0.3:3000")
	if len(lines) != 2 {
		t.Fatalf("cap must hold: got %d lines, want 2: %q", len(lines), lines)
	}
	if len(th.seen) > th.maxLines {
		t.Fatalf("dedupe map grew past the line cap: %d entries", len(th.seen))
	}
	// 5. window rollover: one summary carrying suppressed count + last remote,
	//    then a fresh first-occurrence line for the still-broken peer.
	now = now.Add(31 * time.Second)
	th.refused(c, "10.0.0.3:3001")
	if len(lines) != 4 {
		t.Fatalf("rollover: got %d lines, want 4 (2 + summary + first): %q", len(lines), lines)
	}
	if !strings.Contains(lines[2], "refused 3 plaintext hello(s) since last report") {
		t.Fatalf("summary line must carry the suppressed count: %q", lines[2])
	}
	if !strings.Contains(lines[2], "last remote=10.0.0.3:3000") {
		t.Fatalf("summary line must carry the last suppressed remote: %q", lines[2])
	}
	if !strings.Contains(lines[3], "remote=10.0.0.3:3001") {
		t.Fatalf("post-rollover line must be the first occurrence again: %q", lines[3])
	}
	if len(th.seen) != 1 {
		t.Fatalf("map must reset at rollover: %d entries", len(th.seen))
	}
	// 6. no unbounded growth: 10k distinct hosts against maxLines=2 keep the
	//    map at <= 2 entries, the rest is suppressed.
	for i := 0; i < 10000; i++ {
		th.refused(c, fmt.Sprintf("10.1.%d.%d:9", (i/250)%250, i%250))
	}
	if len(th.seen) > th.maxLines {
		t.Fatalf("hostile key churn grew the map: %d entries", len(th.seen))
	}
	if th.suppressed == 0 {
		t.Fatal("expected suppressions counted, got none")
	}
}
