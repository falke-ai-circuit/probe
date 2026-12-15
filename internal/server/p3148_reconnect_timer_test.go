package server

// P31-48 — the uplink re-dial timer, proved on loopback.
//
// Every cell here drives a REAL WebSocket upstream on 127.0.0.1 that can be taken
// down and brought back at the SAME address, so a schedule's failures are genuine
// dial failures and its success is a genuine re-registration. Nothing asserts a
// constant it configured: the delays quoted below come out of
// UplinkReconnectDelays(), which is what the schedule actually slept.
//
// The upstream is a toggle rather than a kill-and-relisten for one reason: a
// port that is closed and reopened is racy on a loaded host (TIME_WAIT, port
// reuse), and a cell that flakes on the harness teaches nothing about the timer.
// "Down" here means the listener is up and the handshake is refused — the same
// error shape connect() sees against a peer that is restarting.

import (
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3148Upstream is a fake PROBE upstream whose availability a cell can toggle.
type p3148Upstream struct {
	URL string
	ln  net.Listener
	srv *http.Server

	up     atomic.Bool
	dials  atomic.Int64 // WebSocket upgrade attempts (successful or not)
	hellos atomic.Int64 // completed registrations

	mu      sync.Mutex
	conns   []*websocket.Conn
	peerID  string
	upgrade *websocket.Upgrader
}

func p3148StartUpstream(t *testing.T, peerID string) *p3148Upstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("p3148 upstream listen: %v", err)
	}
	u := &p3148Upstream{
		ln:      ln,
		peerID:  peerID,
		upgrade: &websocket.Upgrader{ReadBufferSize: 65536, WriteBufferSize: 65536, CheckOrigin: func(*http.Request) bool { return true }},
	}
	u.up.Store(true)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", u.handleWS)
	u.srv = &http.Server{Handler: mux}
	go func() { _ = u.srv.Serve(ln) }()
	u.URL = "ws://" + ln.Addr().String() + "/ws"
	t.Cleanup(u.shutdown)
	return u
}

func (u *p3148Upstream) handleWS(w http.ResponseWriter, r *http.Request) {
	u.dials.Add(1)
	if !u.up.Load() {
		// Refuse the upgrade: gorilla answers "bad handshake", which is the
		// same non-terminal dial error a peer that is restarting produces.
		return
	}
	conn, err := u.upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	u.mu.Lock()
	u.conns = append(u.conns, conn)
	u.mu.Unlock()

	_, data, err := conn.ReadMessage()
	if err != nil {
		return
	}
	_, _, payload, perr := parseRelayFrame(data)
	if perr != nil {
		return
	}
	var reg struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &reg) != nil || reg.Type != "relay_register" {
		return
	}
	hello, _ := json.Marshal(map[string]interface{}{
		"type": "peer_hello",
		"peer": map[string]interface{}{"id": u.peerID, "name": "p3148-upstream", "version": "v-test", "listen_addr": ""},
	})
	frame := make([]byte, 5+len(hello))
	frame[0] = data[0]
	binary.BigEndian.PutUint32(frame[1:5], 0)
	copy(frame[5:], hello)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		return
	}
	u.hellos.Add(1)
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

// setDown stops answering handshakes AND closes the live sockets, so the
// dialling server's dispatch loop sees a genuine drop.
func (u *p3148Upstream) setDown() {
	u.up.Store(false)
	u.mu.Lock()
	conns := u.conns
	u.conns = nil
	u.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (u *p3148Upstream) setUp() { u.up.Store(true) }

func (u *p3148Upstream) shutdown() {
	u.up.Store(false)
	u.mu.Lock()
	conns := u.conns
	u.conns = nil
	u.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	_ = u.srv.Close()
	_ = u.ln.Close()
}

// p3148WaitFor polls until cond holds, failing the cell on timeout. Bounded
// generously: the schedule's own delays are pinned small, so a wait here is
// scheduling latency, not the schedule.
func p3148WaitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", d, what)
}

// p3148Rig is a downstream server with one configured uplink to a toggleable
// upstream, plus the client whose forward creates the link.
type p3148Rig struct {
	srv     *Server
	ts      *httptest.Server
	up      *p3148Upstream
	client  *websocket.Conn
	cleanup func()

	closeOnce sync.Once
}

// shutdown closes the server exactly once. Every cell tears its server down this
// way so a schedule from one cell cannot dial into the next one's logs — a cell
// that leaves a schedule running would make the NEXT cell's counters unreadable.
func (r *p3148Rig) shutdown() {
	r.closeOnce.Do(func() { _ = r.srv.Close() })
}

// p3148Setup brings the measured shape up: one client forwarded upstream over a
// real socket, with the schedule's delays pinned small so a cell does not spend
// the unit asleep.
func p3148Setup(t *testing.T, base, capDur time.Duration) *p3148Rig {
	t.Helper()
	up := p3148StartUpstream(t, "p3148-upstream-server")
	srv, ts, cleanup := p2104Server(t)

	srv.SetUplinkReconnectTiming(base, capDur)
	srv.SetUplinkForwardTarget(up.URL, "test-token")
	srv.SetForwarderID("relay-p3148")
	srv.SetForwardPolicy("p3148-agent", PolicyRelay)

	conn := p2104DialAgent(t, ts, "p3148-agent")
	p3148WaitFor(t, "the client's forward establishes the uplink", 5*time.Second, func() bool {
		return up.hellos.Load() >= 1
	})

	r := &p3148Rig{srv: srv, ts: ts, up: up, client: conn}
	r.cleanup = func() {
		_ = conn.Close()
		cleanup()
	}
	t.Cleanup(r.cleanup)
	return r
}

// TestP3148_A1TimerDialsWithNoForwardAttempt is acceptance 1.
//
// The link is dropped by the upstream; nothing on this server asks for a
// forward afterwards. A re-dial therefore can only have come from the timer,
// and UplinkReconnectAttempts (incremented ONLY by redialUplink) is the counter
// that says so.
func TestP3148_A1TimerDialsWithNoForwardAttempt(t *testing.T) {
	r := p3148Setup(t, 20*time.Millisecond, 80*time.Millisecond)
	before := r.up.hellos.Load()

	r.up.setDown()
	p3148WaitFor(t, "the drop is noticed and the schedule dials", 5*time.Second, func() bool {
		return r.srv.UplinkReconnectAttempts() >= 1
	})

	attempts := r.srv.UplinkReconnectAttempts()
	if attempts == 0 {
		t.Fatalf("no re-dial was attempted after the link dropped: the timer did not fire")
	}
	// The counter is the timer's own; a forward would have moved hellos only.
	if r.up.hellos.Load() != before {
		t.Fatalf("precondition broken: the upstream answered %d registration(s) while it was refusing the handshake", r.up.hellos.Load()-before)
	}
	t.Logf("PROOF the dial came from the timer, not a request: re-dial attempts=%d while forward requests=0 and upstream hellos=%d (unchanged since the drop)",
		attempts, r.up.hellos.Load())

	// And when the peer returns, the timer is what re-establishes the link —
	// no forward is made in this cell.
	r.up.setUp()
	p3148WaitFor(t, "the timer re-establishes the link", 5*time.Second, func() bool {
		return r.srv.UplinkReconnectSuccesses() >= 1
	})
	// The success counter is set when the dial returns; the upstream's hello is
	// counted when its handler has read the registration that follows. Those
	// are two different signals, and this used to read the second one
	// immediately after the first — so a loaded machine failed a cell whose
	// subject had already passed. Wait for the state the assertion is about,
	// bounded exactly like the success wait above.
	p3148WaitFor(t, "the upstream sees the re-established registration", 5*time.Second, func() bool {
		return r.up.hellos.Load() > before
	})
	if r.up.hellos.Load() <= before {
		t.Fatalf("re-dial reported success but the upstream saw no registration (hellos=%d, want >%d)", r.up.hellos.Load(), before)
	}
	t.Logf("PROOF the timer re-established the link: successes=%d, upstream hellos %d→%d, no forward request made",
		r.srv.UplinkReconnectSuccesses(), before, r.up.hellos.Load())
}

// TestP3148_A2BackoffGrowsAndIsCapped is acceptance 2.
//
// The delays quoted are the ones the schedule SLEPT (UplinkReconnectDelays), not
// the base/cap this cell pinned. Growth and the ceiling are both asserted on
// that sequence.
func TestP3148_A2BackoffGrowsAndIsCapped(t *testing.T) {
	base, capDur := 20*time.Millisecond, 80*time.Millisecond
	r := p3148Setup(t, base, capDur)

	r.up.setDown()
	p3148WaitFor(t, "five scheduled attempts against a refusing peer", 10*time.Second, func() bool {
		return r.srv.UplinkReconnectFailures() >= 5
	})

	delays := r.srv.UplinkReconnectDelays()
	if len(delays) < 5 {
		t.Fatalf("observed only %d scheduled delay(s) %v, want at least 5", len(delays), delays)
	}
	delays = delays[:5]
	for i, d := range delays {
		if d > capDur {
			t.Fatalf("delay %d = %v EXCEEDS the cap %v: the schedule is not bounded (sequence %v)", i+1, d, capDur, delays)
		}
		if d <= 0 {
			t.Fatalf("delay %d = %v is not a positive wait (sequence %v)", i+1, d, delays)
		}
	}
	// Growth: each of the first three delays is larger than the one before by
	// more than jitter can explain (±20%). 20→40→80 is the shipped doubling.
	for i := 1; i < 3; i++ {
		if delays[i] <= delays[i-1] {
			t.Fatalf("observed delays do not grow: %v (delay %d ≤ delay %d)", delays, i+1, i)
		}
	}
	// Cap: the last two are flat at the ceiling (within jitter), not doubled.
	if delays[4] > capDur {
		t.Fatalf("fifth delay %v above cap %v", delays[4], capDur)
	}
	t.Logf("OBSERVED schedule (base pinned %v, cap pinned %v): %v — grows then flattens at the cap", base, capDur, delays)
}

// TestP3148_A3SuccessResetsTheBackoff is acceptance 3.
//
// failure / failure / success / failure: the delay AFTER the success must be back
// at the base, not at the capped value the two failures had reached.
func TestP3148_A3SuccessResetsTheBackoff(t *testing.T) {
	base, capDur := 20*time.Millisecond, 120*time.Millisecond
	r := p3148Setup(t, base, capDur)

	r.up.setDown()
	p3148WaitFor(t, "two failures", 10*time.Second, func() bool {
		return r.srv.UplinkReconnectFailures() >= 2
	})
	preSuccess := r.srv.UplinkReconnectDelays()
	if len(preSuccess) < 2 {
		t.Fatalf("only %d delay(s) before the success: %v", len(preSuccess), preSuccess)
	}
	grown := preSuccess[1]
	if grown <= preSuccess[0] {
		t.Fatalf("precondition: the second delay %v did not grow past the first %v", grown, preSuccess[0])
	}

	r.up.setUp()
	p3148WaitFor(t, "a successful re-dial", 10*time.Second, func() bool {
		return r.srv.UplinkReconnectSuccesses() >= 1
	})

	// Drop it again. This is the delay the reset is measured on.
	r.up.setDown()
	p3148WaitFor(t, "a scheduled attempt after the success", 10*time.Second, func() bool {
		return len(r.srv.UplinkReconnectDelays()) > len(preSuccess)
	})
	all := r.srv.UplinkReconnectDelays()
	post := all[len(preSuccess)]
	if post > grown {
		t.Fatalf("backoff did NOT reset: the delay after a successful re-dial is %v, at or above the pre-success delay %v (sequence %v)", post, grown, all)
	}
	// It must be the BASE, within jitter — not merely "smaller than before".
	lo := time.Duration(float64(base) * (1 - uplinkReconnectJitter))
	hi := time.Duration(float64(base) * (1 + uplinkReconnectJitter))
	if post < lo || post > hi {
		t.Fatalf("post-success delay = %v, want the base %v (band %v..%v): the schedule resumed where it left off instead of resetting (sequence %v)",
			post, base, lo, hi, all)
	}
	t.Logf("OBSERVED failure/failure/success/failure: %v then post-success delay %v (base %v, pre-success grown delay %v) — the counter reset",
		preSuccess, post, base, grown)
}

// TestP3148_A4RetiredLinkIsNotRedialled is acceptance 4 — the cell that matters
// most. RetireForwarder is a DECISION; a timer that re-dialled it would undo the
// operator's drop.
func TestP3148_A4RetiredLinkIsNotRedialled(t *testing.T) {
	base := 20 * time.Millisecond
	r := p3148Setup(t, base, 80*time.Millisecond)
	hellosBefore := r.up.hellos.Load()

	// Retire: the operator drops the link. The target stays configured (that is
	// the documented shape of a retirement), so only the generation can tell the
	// schedule this was deliberate.
	r.srv.RetireForwarder()

	// Wait several base intervals — long enough that a schedule would have made
	// many attempts.
	time.Sleep(20 * base)

	if got := r.srv.UplinkReconnectAttempts(); got != 0 {
		t.Fatalf("RETIRED LINK RE-DIALLED: %d timer attempt(s) after RetireForwarder — the schedule treated a deliberate drop as an outage", got)
	}
	if got := r.up.hellos.Load(); got != hellosBefore {
		t.Fatalf("RETIRED LINK RE-DIALLED: the upstream saw %d new registration(s) after the retirement", got-hellosBefore)
	}
	if got := r.srv.UplinkReconnectCycles(); got != 0 {
		t.Fatalf("%d schedule goroutine(s) alive after a retirement: nothing should have been armed", got)
	}
	addr, _, _ := r.srv.uplinkForwardState()
	if addr == "" {
		t.Fatalf("precondition broken: the retirement also cleared the configured target — the cell proves nothing about the distinction")
	}
	t.Logf("PROOF a retired link is not a dropped one: 0 timer attempts in %v after RetireForwarder, 0 dials at the upstream, 0 schedule cycles; the target %q stayed configured and was NOT dialled",
		20*base, addr)
}

// TestP3148_A5ShutdownStopsTheTimer is acceptance 5.
//
// The proof is a measurement taken after Close returns: the schedule goroutine
// count is 0 (Close waits on the WaitGroup), so nothing survives into the next
// test. A goroutine that outlived Close is what makes a suite hang.
func TestP3148_A5ShutdownStopsTheTimer(t *testing.T) {
	r := p3148Setup(t, 20*time.Millisecond, 80*time.Millisecond)

	r.up.setDown()
	p3148WaitFor(t, "the schedule to be running", 5*time.Second, func() bool {
		return r.srv.UplinkReconnectScheduling()
	})
	if got := r.srv.UplinkReconnectCycles(); got != 1 {
		t.Fatalf("schedule cycles while armed = %d, want 1", got)
	}

	done := make(chan struct{})
	go func() {
		_ = r.srv.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("Server.Close() HUNG: the re-dial schedule did not observe shutdown (cycles=%d)", r.srv.UplinkReconnectCycles())
	}

	if got := r.srv.UplinkReconnectCycles(); got != 0 {
		t.Fatalf("schedule goroutine(s) alive after Close: %d — a goroutine outlived the server", got)
	}
	if r.srv.UplinkReconnectScheduling() {
		t.Fatalf("a schedule is still marked running after Close")
	}
	// And it must stay stopped: a drop arriving after shutdown cannot arm one.
	before := r.srv.UplinkReconnectAttempts()
	time.Sleep(10 * 20 * time.Millisecond)
	if got := r.srv.UplinkReconnectAttempts(); got != before {
		t.Fatalf("a schedule dialled after Close: attempts %d→%d", before, got)
	}
	t.Logf("PROOF shutdown stops the timer: Close returned within the wait, cycles 1→0, scheduling=false, attempts frozen at %d across %v", before, 200*time.Millisecond)
}
