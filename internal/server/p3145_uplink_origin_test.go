package server

// P31-45 — the uplink sync carries Origin.
//
// THE GAP THIS CLOSES. (*UplinkForwarder).sendDenyListUpstream marshalled
// revocationSyncFrame with Type/V/AgentIDs/Batch/Batches/At and no Origin. The
// downstream twin (sendDenyListSync) sets it from s.ownServerID(). Two measured
// consequences followed from the empty field:
//
//  1. the receiver's own-echo guard (handleRevocationFrame: `origin != "" &&
//     origin == s.ownServerID()`) could not fire on an uplink sync — a frame
//     coming back to the server that wrote it was indistinguishable from a
//     peer's fact, because `origin != ""` was false by construction;
//  2. every entry an uplink sync applied was recorded under an empty origin —
//     an unattributable deny entry.
//
// Both halves are asserted here on REAL sockets: the frame the forwarder
// actually writes (captured on the wire, quoted as JSON), the origin a real
// receiving server applies, and the echo-back drop WITH a discriminating
// control — the same frame with the pre-P31-45 wire shape (no origin key) is
// APPLIED, so the drop above cannot be attributed to idempotency or to the
// socket. Idempotency alone would make (b) unfalsifiable: the echo names an id
// the originator already holds, so Applied would be 0 either way. The control is
// what makes the guard the reason.

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// p3145Upstream is a raw peer socket standing in for the upstream server: it
// completes the production registration handshake, records every control payload
// it receives, and can write control payloads back down the same socket.
//
// It is deliberately NOT a *Server: the cells that need a real apply use a real
// second server (cell 2). This object exists to observe the exact bytes the
// forwarder writes and to echo them back.
type p3145Upstream struct {
	URL    string
	ln     net.Listener
	srv    *http.Server
	mu     sync.Mutex
	conn   *websocket.Conn
	magic  byte
	got    [][]byte
	closed bool
}

func p3145StartUpstream(t *testing.T, peerID string) *p3145Upstream {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("p3145 upstream listen: %v", err)
	}
	u := &p3145Upstream{ln: ln}
	upgrader := websocket.Upgrader{
		ReadBufferSize:  65536,
		WriteBufferSize: 65536,
		CheckOrigin:     func(*http.Request) bool { return true },
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		// One registration, one answer — the production handshake.
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		magic, chanID, payload, perr := parseRelayFrame(data)
		if perr != nil || chanID != 0 {
			return
		}
		var reg struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(payload, &reg) != nil || reg.Type != "relay_register" {
			return
		}
		u.mu.Lock()
		u.conn = conn
		u.magic = magic
		u.mu.Unlock()
		hello, _ := json.Marshal(map[string]interface{}{
			"type": "peer_hello",
			"peer": map[string]interface{}{"id": peerID, "name": "p3145 upstream", "version": "v-test"},
		})
		if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(magic, 0, hello)); err != nil {
			return
		}
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			_, ch, body, perr := parseRelayFrame(data)
			if perr != nil || ch != 0 {
				continue
			}
			u.mu.Lock()
			u.got = append(u.got, append([]byte(nil), body...))
			u.mu.Unlock()
		}
	})
	u.srv = &http.Server{Handler: mux}
	go func() { _ = u.srv.Serve(ln) }()
	u.URL = "ws://" + ln.Addr().String() + "/ws"
	t.Cleanup(func() {
		u.mu.Lock()
		u.closed = true
		c := u.conn
		u.mu.Unlock()
		if c != nil {
			_ = c.Close()
		}
		_ = u.srv.Close()
	})
	return u
}

// syncFrame waits for the first revocation_sync payload the upstream received
// and returns its raw bytes.
func (u *p3145Upstream) syncFrame(t *testing.T) []byte {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		u.mu.Lock()
		for _, p := range u.got {
			var head struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(p, &head) == nil && head.Type == frameRevocationSync {
				raw := append([]byte(nil), p...)
				u.mu.Unlock()
				return raw
			}
		}
		u.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the forwarder never wrote a revocation_sync upstream")
	return nil
}

// writeControl pushes one control payload DOWN to the dialling forwarder, on the
// same socket the sync was written on — the echo path in both directions.
func (u *p3145Upstream) writeControl(t *testing.T, payload []byte) {
	t.Helper()
	u.mu.Lock()
	c, magic := u.conn, u.magic
	u.mu.Unlock()
	if c == nil {
		t.Fatal("p3145 upstream has no live socket to write on")
	}
	if err := c.WriteMessage(websocket.BinaryMessage, makeRelayFrame(magic, 0, payload)); err != nil {
		t.Fatalf("p3145 upstream write: %v", err)
	}
}

// p3145Log replaces the global logger for the duration of one cell and returns
// the captured text plus a restore function. Reads are mutex-guarded because the
// writer is a server goroutine.
type p3145Log struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *p3145Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *p3145Log) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// p3145OriginOf returns the origin the apply path recorded for one name, read
// out of the log line applyPeerRevocation writes. There is no counter for the
// applied origin (P31-45 deliberately adds none: the brief is one field, not a
// new observation surface), and the deny set is a set of names only, so the log
// line IS the record of attribution on this path.
func p3145OriginOf(t *testing.T, logs *p3145Log, name string) string {
	t.Helper()
	marker := "peer revocation applied: agent " + name + " (origin "
	for _, line := range strings.Split(logs.text(), "\n") {
		if i := strings.Index(line, marker); i >= 0 {
			rest := line[i+len(marker):]
			if j := strings.Index(rest, ")"); j >= 0 {
				return strings.Trim(strings.TrimSpace(rest[:j]), `"`)
			}
		}
	}
	return ""
}

// p3145RevokedLocally pins a name in a server's deny set the way an operator
// write does, before any link exists — the state a link-establishment sync is
// meant to converge.
func p3145RevokedLocally(t *testing.T, srv *Server, name string) {
	t.Helper()
	if err := srv.revokedAgents.Revoke(name); err != nil {
		t.Fatalf("precondition: local revoke of %s failed: %v", name, err)
	}
	if !srv.IsAgentRevoked(name) {
		t.Fatalf("precondition: %s is not in the deny set after Revoke", name)
	}
}

// TestP3145_UplinkSyncFrameCarriesOrigin is acceptance 2: the frame the
// forwarder actually puts on the wire has an Origin field, and it is populated
// from this server's own identity.
//
// The "before" side is the same struct with the field left empty — that is
// byte-for-byte the pre-P31-45 wire shape (json:"origin,omitempty" drops the key
// entirely), which is why the receiver's `origin != ""` guard could never fire.
func TestP3145_UplinkSyncFrameCarriesOrigin(t *testing.T) {
	a, _, cleanup := p2104Server(t)
	defer cleanup()
	a.SetServerIdentity("p3145-wire-a", "server A")
	a.SetForwarderID("p3145-wire-a")

	const victim = "p3145-wire-victim"
	p3145RevokedLocally(t, a, victim)

	u := p3145StartUpstream(t, "p3145-upstream")
	a.SetUplinkForwardTarget(u.URL, "test-token")
	f := a.uplinkForward()
	if f == nil {
		t.Fatal("uplink forwarder was not built")
	}
	if err := f.connect(Chain{}); err != nil {
		t.Fatalf("uplink did not register: %v", err)
	}

	raw := u.syncFrame(t)
	t.Logf("BEFORE (pre-P31-45 shape, Origin left empty): %s",
		string(p3145MarshalWithoutOrigin(t, victim)))
	t.Logf("AFTER  (frame on the wire at this HEAD):      %s", string(raw))

	var wire map[string]interface{}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("captured sync frame is not JSON: %v (%s)", err, string(raw))
	}
	origin, present := wire["origin"]
	if !present {
		t.Fatalf("the uplink sync frame carries NO origin key: %s", string(raw))
	}
	got, _ := origin.(string)
	if got != "p3145-wire-a" {
		t.Fatalf("uplink sync origin = %q, want this server's own identity %q (%s)", got, "p3145-wire-a", string(raw))
	}

	// The batching model is unchanged: one small list is one frame, batch 0/1,
	// and both fields still describe the chunk the receiver is told it got.
	var frame revocationSyncFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("captured frame does not parse into revocationSyncFrame: %v", err)
	}
	if frame.Type != frameRevocationSync || frame.V != revocationFrameVersion {
		t.Fatalf("frame type/version = %q/%d, want %q/%d", frame.Type, frame.V, frameRevocationSync, revocationFrameVersion)
	}
	if frame.Batch != 0 || frame.Batches != 1 {
		t.Fatalf("batching changed: batch=%d batches=%d, want 0/1 for one small list", frame.Batch, frame.Batches)
	}
	if len(frame.AgentIDs) != 1 || frame.AgentIDs[0] != victim {
		t.Fatalf("agent_ids = %v, want [%s]", frame.AgentIDs, victim)
	}
	if frame.Origin != "p3145-wire-a" {
		t.Fatalf("parsed Origin = %q, want %q", frame.Origin, "p3145-wire-a")
	}
}

// p3145MarshalWithoutOrigin renders the pre-P31-45 frame for the log: the same
// struct, origin not set. omitempty drops the key, so this is the exact shape a
// receiver used to get.
func p3145MarshalWithoutOrigin(t *testing.T, victim string) []byte {
	t.Helper()
	out, err := json.Marshal(revocationSyncFrame{
		Type:     frameRevocationSync,
		V:        revocationFrameVersion,
		AgentIDs: []string{victim},
		Batch:    0,
		Batches:  1,
		At:       "2026-12-03T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("marshal pre-P31-45 frame: %v", err)
	}
	return out
}

// TestP3145_UplinkSyncAppliedWithSenderOrigin is acceptance 1(a): a sync that
// crosses the uplink at link establishment is applied on the RECEIVING server
// and the applied entry carries the SENDER's origin, non-empty.
//
// The receiver is a second real server on its own port, linked by the production
// forwarder path, so "applied" means what it means in production: denyDecision
// refuses the name afterwards.
func TestP3145_UplinkSyncAppliedWithSenderOrigin(t *testing.T) {
	nodes := p3144Rig(t, "p3145-a", "p3145-b")
	a, b := nodes[0], nodes[1]

	const victim = "p3145-sync-victim"
	// Revoked on A while there is no link yet: the entry can only reach B in
	// the link-establishment sync.
	p3145RevokedLocally(t, a.srv, victim)
	if b.srv.IsAgentRevoked(victim) {
		t.Fatal("precondition: B already holds the id before any link exists")
	}

	logs := &p3145Log{}
	prev := logOutputSwap(logs)
	defer prev()

	p3144Link(t, a, b)

	p2108WaitFor(t, 8*time.Second, "B to apply the sync that arrived on A's uplink", func() bool {
		return b.srv.IsAgentRevoked(victim)
	})
	if !b.srv.denyDecision("", victim) {
		t.Fatal("B holds the entry but its union resolver does not refuse it")
	}

	origin := p3145OriginOf(t, logs, victim)
	t.Logf("applied on B with origin %q (A's declared identity is %q)", origin, "p3145-a")
	if origin == "" {
		t.Fatalf("B applied %s under an EMPTY origin — the uplink sync is still unattributable (log excerpt follows)\n%s",
			victim, p3145LinesWith(logs.text(), "peer revocation"))
	}
	if origin != "p3145-a" {
		t.Fatalf("B applied %s under origin %q, want the sender's identity %q", victim, origin, "p3145-a")
	}

	// Attributed AND measured: exactly one apply, and the entry is the only one
	// that arrived (a second, unattributed copy would show as a second apply
	// with origin "" — the pre-P31-45 reading).
	st := b.srv.PropagationStats()
	if st.Applied != 1 {
		t.Fatalf("B applied %d entries, want exactly 1 (%+v)", st.Applied, st)
	}
	if got := p3144DenyCount(b, victim); got != 1 {
		t.Fatalf("B's deny list holds %d entries for %s, want 1", got, victim)
	}
}

// TestP3145_EchoOfOwnSyncIsDroppedAtOriginator is acceptance 1(b) — the half
// that could not fire before this unit.
//
// The originator's OWN sync bytes are written back down the socket it wrote them
// on, so the frame is literally its own echo, origin and all. It must be dropped
// by the origin guard: received, not applied, and the log must name the echo.
//
// The drop needs a control, because idempotency would produce Applied==0 for the
// echo no matter what the guard did (the echoed id is already in force here).
// Two controls, both over the same socket and the same code path:
//
//	fresh id + origin == this server   -> dropped by the guard (never applied)
//	fresh id + NO origin key (pre-fix) -> APPLIED
//
// The second is the pre-P31-45 wire shape: same code, same socket, no origin, so
// the guard cannot fire. That is what makes the first drop attributable to
// Origin rather than to the id being a duplicate.
func TestP3145_EchoOfOwnSyncIsDroppedAtOriginator(t *testing.T) {
	a, _, cleanup := p2104Server(t)
	defer cleanup()
	a.SetServerIdentity("p3145-echo-a", "server A")
	a.SetForwarderID("p3145-echo-a")

	const victim = "p3145-echo-victim"
	p3145RevokedLocally(t, a, victim)

	u := p3145StartUpstream(t, "p3145-upstream")
	a.SetUplinkForwardTarget(u.URL, "test-token")
	f := a.uplinkForward()
	if f == nil {
		t.Fatal("uplink forwarder was not built")
	}

	logs := &p3145Log{}
	prev := logOutputSwap(logs)
	defer prev()

	if err := f.connect(Chain{}); err != nil {
		t.Fatalf("uplink did not register: %v", err)
	}
	own := u.syncFrame(t)
	if !strings.Contains(string(own), `"origin":"p3145-echo-a"`) {
		t.Fatalf("the frame this cell echoes does not carry the originator's id — (b) would be a test of nothing: %s", string(own))
	}

	// (b) THE ECHO: the exact bytes this server wrote, written back to it.
	before := a.PropagationStats()
	u.writeControl(t, own)
	p2108WaitFor(t, 5*time.Second, "the originator to receive its own echoed sync", func() bool {
		return a.PropagationStats().Received > before.Received
	})
	afterEcho := a.PropagationStats()
	if afterEcho.Applied != before.Applied {
		t.Fatalf("the originator APPLIED its own echoed sync: applied %d -> %d (%+v)",
			before.Applied, afterEcho.Applied, afterEcho)
	}

	// Control A: a fresh id carrying this server's own origin. The guard, not
	// idempotency, is what must stop it — the id is not in the set.
	const freshOwn = "p3145-echo-sameorigin-fresh"
	frameFresh, _ := json.Marshal(revocationSyncFrame{
		Type:     frameRevocationSync,
		V:        revocationFrameVersion,
		AgentIDs: []string{freshOwn},
		Batch:    0,
		Batches:  1,
		Origin:   "p3145-echo-a",
	})
	u.writeControl(t, frameFresh)
	p2108WaitFor(t, 5*time.Second, "the own-origin frame to be received", func() bool {
		return a.PropagationStats().Received >= afterEcho.Received+1
	})
	if a.IsAgentRevoked(freshOwn) {
		t.Fatalf("%s was applied although its origin is this server's own id — the echo guard did not fire", freshOwn)
	}

	// Control B: the SAME frame with no origin key at all — the pre-P31-45 wire
	// shape. It MUST be applied, or the guard is being credited for something
	// that never happened.
	const legacy = "p3145-echo-noorigin-fresh"
	frameLegacy, _ := json.Marshal(revocationSyncFrame{
		Type:     frameRevocationSync,
		V:        revocationFrameVersion,
		AgentIDs: []string{legacy},
		Batch:    0,
		Batches:  1,
	})
	if strings.Contains(string(frameLegacy), `"origin"`) {
		t.Fatalf("the pre-P31-45 control unexpectedly carries an origin key: %s", string(frameLegacy))
	}
	u.writeControl(t, frameLegacy)
	p2108WaitFor(t, 5*time.Second, "the origin-less (pre-P31-45 shape) frame to be applied", func() bool {
		return a.IsAgentRevoked(legacy)
	})
	if got := p3145OriginOf(t, logs, legacy); got != "" {
		t.Fatalf("the origin-less control was attributed to %q — it carries no origin on the wire", got)
	}

	// The guard's own line, counted: one for the echoed bytes, one for control A.
	echoes := strings.Count(logs.text(), "is this server (echo)")
	t.Logf("origin-guard drops recorded: %d (echo of own sync + own-origin fresh id)", echoes)
	if echoes < 2 {
		t.Fatalf("the origin guard fired %d time(s), want at least 2 (the echoed sync and control A) — log excerpt:\n%s",
			echoes, p3145LinesWith(logs.text(), "peer revocation"))
	}
	// And the discriminator is stated in one line: the frame with an origin was
	// dropped, the frame without one was applied.
	if !a.IsAgentRevoked(legacy) || a.IsAgentRevoked(freshOwn) {
		t.Fatalf("discrimination failed: origin-less applied=%v own-origin applied=%v",
			a.IsAgentRevoked(legacy), a.IsAgentRevoked(freshOwn))
	}
	t.Logf("discriminator: origin=%q -> dropped, origin absent -> applied (%s)",
		"p3145-echo-a", legacy)
}

// logOutputSwap points the standard logger at w and returns a restore func. The
// apply path writes through the package-level logger, so this is the only
// observation surface for the applied origin (see p3145OriginOf).
func logOutputSwap(w *p3145Log) func() {
	prev := log.Writer()
	log.SetOutput(w)
	return func() { log.SetOutput(prev) }
}

// p3145LinesWith returns the captured lines containing needle, for a failure
// message that shows the evidence instead of describing it.
func p3145LinesWith(text, needle string) string {
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, needle) {
			keep = append(keep, line)
		}
	}
	if len(keep) == 0 {
		return "(no lines containing " + needle + ")"
	}
	return strings.Join(keep, "\n")
}
