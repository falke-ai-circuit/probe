package server

// P31-40 — THE SERVER'S UPLINK DIALER HALF.
//
// The defect this file gates: TWO server-to-server uplink paths existed and
// only one sealed. The relay had both halves (internal/relay/l1.go:3, "L1
// SEALING, dialer half"), the server had only the listener half
// (internal/server/l1_sec.go:3). `UplinkForwarder.connect()` dialled with
// websocket.DefaultDialer and immediately wrote relay_register — no
// X-PROBE-Sec, no hello, and no consultation of s.uplinkSecRequires(). At
// 4727552 `grep -c 'runL1DialerHandshake|X-PROBE-Sec|L1Hello'
// internal/server/forward_uplink.go` was 0.
//
// The consequence was an asymmetry an operator could not see: a server running
// --uplink-sec=require refused plaintext INBOUND (l1AdmitListener) and spoke
// plaintext OUTBOUND. The flag was enforced on the side that receives.
//
// These cells are named A1-A6 in the unit brief and each asserts the WIRE, not
// a branch:
//
//	A1  require  → the upgrade carries X-PROBE-Sec and the first frame is an L1
//	               hello, before any relay_register.
//	A2  default  → no marker header, no ?sec=, first frame still relay_register,
//	               asserted on the captured bytes. This is the cell that keeps
//	               the shipped default byte-identical.
//	A3  require  → a peer that answers plainly (or not at all) fails WITH
//	               PEER_SEC_REQUIRED, sends no relay_register, and publishes no
//	               live link.
//	A4  both     → both ends require: the handshake completes and relay_register
//	               travels on the sealed channel.
//	A5  both     → two real Servers: the uplink is reported SEALED BY EACH END's
//	               own posture surface (A's topology edge, B's peer record), not
//	               merely "the dial returned nil".
//
// A6 is the mutation run recorded in the artefact: the hello send is removed and
// A1/A4 must go RED.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/session"
)

// p3140Rig is one real Server over its own store directory, listening on a real
// httptest socket. Nothing is stubbed: the forwarder dials this mux through
// handleWebSocket exactly as it dials a peer, so the listener half under test is
// the shipped one.
type p3140Rig struct {
	srv *Server
	ts  *httptest.Server
	dir string
	url string
}

// p3140Boot starts a server over dir with the posture installed through the
// validated setter (the same path both entrypoints use). The store path is
// derived from the registry path, NOT from PROBE_SERVERS_DB: two servers must
// live in one test (A5), and a process-global env override would give them one
// servers.json — and therefore one K1 and one pin table.
func p3140Boot(t *testing.T, dir, selfID, posture string) *p3140Rig {
	t.Helper()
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
	rig := &p3140Rig{srv: srv, ts: ts, dir: dir, url: "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"}
	t.Cleanup(func() {
		ts.CloseClientConnections()
		ts.Close()
		srv.registry.Stop()
	})
	return rig
}

// p3140WritePeers seeds the operator-intent document the forward path resolves
// its to_id and pin from. The peers API is not the subject of this unit; the
// DOCUMENT is what l1ForwardMaterial reads, so seeding it directly keeps the
// cell about the dialer.
func p3140WritePeers(t *testing.T, dir string, records map[string]string) {
	t.Helper()
	doc := map[string]interface{}{
		"version":       DefaultPeersDocVersion,
		"local":         map[string]interface{}{"id": ""},
		"peers":         map[string]interface{}{},
		"default_peers": map[string]interface{}{},
	}
	dps := doc["default_peers"].(map[string]interface{})
	for id, upstream := range records {
		dps[id] = map[string]interface{}{
			"id":       id,
			"upstream": upstream,
			"enabled":  true,
		}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal servers doc: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "servers.json"), raw, 0o600); err != nil {
		t.Fatalf("write servers.json: %v", err)
	}
}

// p3140Dialer points server A at target and returns the forwarder the
// production uplinkForward() builds — the same object a client arrival gets,
// with the same setters. Building it by hand here would test a different link
// from the one the server dials.
func p3140Dialer(t *testing.T, a *p3140Rig, targetURL, ownID string) *UplinkForwarder {
	t.Helper()
	a.srv.SetForwardServerID(ownID)
	a.srv.SetForwarderID("fwd-" + ownID)
	a.srv.SetUplinkForwardTarget(targetURL, "test-token")
	f := a.srv.uplinkForward()
	if f == nil {
		t.Fatalf("uplinkForward() = nil with target %q", targetURL)
	}
	return f
}

// p3140Chain is the chain a first dial uses.
func p3140Chain(t *testing.T, f *UplinkForwarder) Chain {
	t.Helper()
	chain, err := Chain{}.Next(f.LinkID())
	if err != nil {
		t.Fatalf("chain: %v", err)
	}
	return chain
}

// p3140WireUpstream is a bare websocket peer that RECORDS what the dialer sent
// and answers nothing. It is the fixture for A1/A2/A3: the assertions are on the
// captured upgrade headers, query and frame bytes, so a branch that was taken
// without changing the wire cannot pass them.
type p3140Wire struct {
	ts *httptest.Server
	mu sync.Mutex
	// Header is the upgrade request's header block as the peer received it.
	Header http.Header
	// RawQuery is the query string of the dialled URL (?sec=2 under require).
	RawQuery string
	// Frames are the binary frames the dialer sent, in order.
	Frames [][]byte
	// Holds is closed once the first frame has been captured, so a cell can
	// read the capture without sleeping.
	first chan struct{}
	once  sync.Once
}

func p3140NewWire(t *testing.T) *p3140Wire {
	t.Helper()
	w := &p3140Wire{first: make(chan struct{})}
	up := &websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	w.ts = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.Header = r.Header.Clone()
		w.RawQuery = r.URL.RawQuery
		w.mu.Unlock()
		c, err := up.Upgrade(rw, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
			_, data, rerr := c.ReadMessage()
			if rerr != nil {
				return
			}
			w.mu.Lock()
			w.Frames = append(w.Frames, append([]byte(nil), data...))
			w.mu.Unlock()
			w.once.Do(func() { close(w.first) })
			// Deliberately no answer: this peer is a v1.20.5 listener that
			// ignores the hello. That IS A3's plaintext peer.
		}
	}))
	t.Cleanup(w.ts.Close)
	return w
}

func (w *p3140Wire) url() string    { return "ws" + strings.TrimPrefix(w.ts.URL, "http") + "/ws" }
func (w *p3140Wire) waitFirst(t *testing.T) {
	t.Helper()
	select {
	case <-w.first:
	case <-time.After(15 * time.Second):
		t.Fatal("the dialer sent no frame at all — the handshake never started and never registered")
	}
}

// frames waits for at least n captured frames and returns them.
func (w *p3140Wire) frames(t *testing.T, n int) [][]byte {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		got := append([][]byte(nil), w.Frames...)
		w.mu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t.Fatalf("captured %d frame(s), want at least %d", len(w.Frames), n)
	return nil
}

// controlType decodes a framed control message's `type`, or "" when the bytes
// are not a control frame with a JSON body.
func p3140ControlType(t *testing.T, frame []byte) string {
	t.Helper()
	magic, chanID, payload, err := parseRelayFrame(frame)
	if err != nil || chanID != 0 || magic == 0 {
		return ""
	}
	var v struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &v); err != nil {
		return ""
	}
	return v.Type
}

// p3140AwaitPeerState waits, bounded, for B's OBSERVED peer record to reach
// want, and returns it. A record that never arrives is a distinct failure from
// one that arrives with the wrong posture, so the message names both.
func p3140AwaitPeerState(t *testing.T, b *p3140Rig, peerID, want string, timeout time.Duration) peerRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := "<no record>"
	for time.Now().Before(deadline) {
		st := b.srv.inventory()
		st.load()
		st.mu.Lock()
		if rec := st.doc.Peers[peerID]; rec != nil {
			last = fmt.Sprintf("sec_state=%q admission=%q identity_fp=%q", rec.SecState, rec.Admission, rec.IdentityFP)
			if rec.SecState == want {
				out := *rec
				st.mu.Unlock()
				return out
			}
		}
		st.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("B never recorded %q as sec_state=%q within %s; it reads %s", peerID, want, timeout, last)
	return peerRecord{}
}

// p3140UplinkEdge returns A's published uplink edge — the operator surface A5
// reads on A's end.
func p3140UplinkEdge(t *testing.T, a *p3140Rig) map[string]interface{} {
	t.Helper()
	for _, e := range p2103TopologyEdges(t, a.srv) {
		if e["type"] == "uplink" {
			return e
		}
	}
	t.Fatal("A published no uplink edge at all")
	return nil
}

// ---------------------------------------------------------------------------
// A1
// ---------------------------------------------------------------------------

// TestP3140_RequireSendsMarkerAndHello — under require the upgrade carries the
// version marker and the FIRST frame is an L1 hello, before any relay_register.
//
// The peer here answers nothing (a v1.20.5 listener), so the dial fails closed
// afterwards; that failure is A3's subject. This cell is about the ORDER and the
// PRESENCE of the two things the defect said were missing.
func TestP3140_RequireSendsMarkerAndHello(t *testing.T) {
	wire := p3140NewWire(t)
	dir := t.TempDir()
	p3140WritePeers(t, dir, map[string]string{"peer-cap": wire.url()})

	a := p3140Boot(t, dir, "srv-p3140-a1", UplinkSecRequire)
	f := p3140Dialer(t, a, wire.url(), "srv-p3140-a1")

	done := make(chan error, 1)
	go func() { done <- f.connect(p3140Chain(t, f)) }()

	wire.waitFirst(t)
	frames := wire.frames(t, 1)
	first := p3140ControlType(t, frames[0])
	if first != session.L1FrameHello {
		t.Fatalf("first frame type = %q, want %q — the hello must precede relay_register (frames=%d)",
			first, session.L1FrameHello, len(frames))
	}

	wire.mu.Lock()
	marker := wire.Header.Get(relay.SecHeader)
	query := wire.RawQuery
	wire.mu.Unlock()
	if marker != fmt.Sprintf("%d", session.L1Version) {
		t.Fatalf("upgrade %s = %q, want %q", relay.SecHeader, marker, fmt.Sprintf("%d", session.L1Version))
	}
	if !strings.Contains(query, relay.SecQuery+"="+fmt.Sprintf("%d", session.L1Version)) {
		t.Fatalf("dialled query = %q, want it to carry %s=%d", query, relay.SecQuery, session.L1Version)
	}

	// No registration may have been sent on this (unanswered) link.
	wire.mu.Lock()
	captured := append([][]byte(nil), wire.Frames...)
	wire.mu.Unlock()
	for i, fr := range captured {
		if got := p3140ControlType(t, fr); got == "relay_register" {
			t.Fatalf("frame %d is relay_register on a link that never sealed — the registration must wait for the handshake", i)
		}
	}

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("connect returned nil against a peer that answered nothing")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("connect hung instead of failing closed")
	}
	t.Logf("A1: marker=%s query=%q first_frame=%s frames=%d", marker, query, first, len(captured))
}

// ---------------------------------------------------------------------------
// A2
// ---------------------------------------------------------------------------

// TestP3140_AllowPlaintextIsByteIdentical — under the shipped default the wire
// does not change: no marker header, no ?sec=, and the first frame is still
// relay_register.
//
// Asserted on the CAPTURED bytes. A cell that only checked "the seal branch was
// not taken" would pass on a build that sent an empty marker header or a query
// fragment, which is exactly the class of silent wire change this gate exists
// for.
func TestP3140_AllowPlaintextIsByteIdentical(t *testing.T) {
	wire := p3140NewWire(t)
	dir := t.TempDir()
	p3140WritePeers(t, dir, map[string]string{"peer-cap": wire.url()})

	a := p3140Boot(t, dir, "srv-p3140-a2", UplinkSecAllowPlaintext)
	if got := a.srv.UplinkSecPosture(); got != DefaultUplinkSec {
		t.Fatalf("posture = %q, want the shipped default %q", got, DefaultUplinkSec)
	}
	f := p3140Dialer(t, a, wire.url(), "srv-p3140-a2")

	done := make(chan error, 1)
	go func() { done <- f.connect(p3140Chain(t, f)) }()

	wire.waitFirst(t)
	frames := wire.frames(t, 1)

	wire.mu.Lock()
	hdr, query, all := wire.Header.Clone(), wire.RawQuery, append([][]byte(nil), wire.Frames...)
	wire.mu.Unlock()

	if v := hdr.Get(relay.SecHeader); v != "" {
		t.Fatalf("allow-plaintext set %s = %q — the default's upgrade must be untouched", relay.SecHeader, v)
	}
	if query != "" {
		t.Fatalf("allow-plaintext dialled with query %q — the default appends nothing", query)
	}

	first := p3140ControlType(t, frames[0])
	if first != "relay_register" {
		t.Fatalf("first frame type = %q, want relay_register — the default sends no hello", first)
	}
	for i, fr := range all {
		if got := p3140ControlType(t, fr); got == session.L1FrameHello {
			t.Fatalf("frame %d is %s under allow-plaintext — the default must send no hello", i, session.L1FrameHello)
		}
	}
	// The frame's identity fields are the pre-unit ones: same magic byte the
	// forwarder embeds its channel ids in, control channel 0, and a body that
	// is the registration and nothing else.
	magic, chanID, payload, perr := parseRelayFrame(frames[0])
	if perr != nil {
		t.Fatalf("registration frame unparseable: %v", perr)
	}
	if magic != f.magic || chanID != 0 {
		t.Fatalf("registration frame magic=%#x chan=%d, want %#x / 0", magic, chanID, f.magic)
	}
	var body struct {
		Type     string `json:"type"`
		RelayID  string `json:"relay_id"`
		Metadata struct {
			Upstream string `json:"upstream"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("registration payload is not JSON: %v (%s)", err, payload)
	}
	if body.Type != "relay_register" || body.RelayID != f.LinkID() {
		t.Fatalf("registration payload = %+v, want type=relay_register relay_id=%s", body, f.LinkID())
	}

	<-done // the unanswered wire closes the link; the dial's error is not the subject here
	t.Logf("A2: no %s, query=%q, first_frame=%s, bytes=%d", relay.SecHeader, query, first, len(frames[0]))
}

// ---------------------------------------------------------------------------
// A3
// ---------------------------------------------------------------------------

// TestP3140_RequireFailsClosedWhenPeerIsPlaintext — a require server dialling a
// peer that answers plainly must fail with the NAMED code, send no
// relay_register, and publish no live link.
//
// This is the cell that makes the outbound leg worth enforcing: without it, a
// `require` server that dialled OUT would keep a plaintext link and tell its own
// topology it had one.
func TestP3140_RequireFailsClosedWhenPeerIsPlaintext(t *testing.T) {
	wire := p3140NewWire(t)
	dir := t.TempDir()
	p3140WritePeers(t, dir, map[string]string{"peer-cap": wire.url()})

	a := p3140Boot(t, dir, "srv-p3140-a3", UplinkSecRequire)
	f := p3140Dialer(t, a, wire.url(), "srv-p3140-a3")

	done := make(chan error, 1)
	go func() { done <- f.connect(p3140Chain(t, f)) }()

	wire.waitFirst(t)

	var err error
	select {
	case err = <-done:
	case <-time.After(25 * time.Second):
		t.Fatal("connect hung instead of failing closed")
	}
	if err == nil {
		t.Fatal("connect returned nil against a peer that never answered the handshake — it proceeded unsealed")
	}
	code, ok := isForwardRefusal(err)
	if !ok {
		t.Fatalf("failure is not a typed refusal: %v", err)
	}
	if code != RefusalPeerSecRequired {
		t.Fatalf("refusal code = %q, want %q", code, RefusalPeerSecRequired)
	}

	wire.mu.Lock()
	captured := append([][]byte(nil), wire.Frames...)
	wire.mu.Unlock()
	for i, fr := range captured {
		if got := p3140ControlType(t, fr); got == "relay_register" {
			t.Fatalf("frame %d is relay_register after a REFUSED handshake — a plaintext registration escaped", i)
		}
	}

	// No link published: the forwarder holds no socket and reports the failure.
	up, _, _, lastErr, _ := f.selfUplinkReading()
	if up {
		t.Fatal("the forwarder reports its link UP after a refused handshake")
	}
	if lastErr == "" {
		t.Fatal("the refused link published no state reason")
	}
	t.Logf("A3: code=%s frames=%d up=%v reason=%q", code, len(captured), up, lastErr)
}

// ---------------------------------------------------------------------------
// A4
// ---------------------------------------------------------------------------

// TestP3140_RequireSealsWhenPeerRequires — both ends require. The handshake
// completes and relay_register is admitted only after it: B records the link as
// sealed, which can only happen if the registration arrived on a negotiated
// socket.
func TestP3140_RequireSealsWhenPeerRequires(t *testing.T) {
	b := p3140Boot(t, t.TempDir(), "srv-p3140-b4", UplinkSecRequire)
	aDir := t.TempDir()
	p3140WritePeers(t, aDir, map[string]string{"srv-p3140-b4": b.url})

	a := p3140Boot(t, aDir, "srv-p3140-a4", UplinkSecRequire)
	f := p3140Dialer(t, a, b.url, "srv-p3140-a4")

	if err := f.connect(p3140Chain(t, f)); err != nil {
		t.Fatalf("sealed dial between two `require` servers failed: %v", err)
	}

	rec := p3140AwaitPeerState(t, b, "srv-p3140-a4", peerSecStateSealed, 15*time.Second)
	if rec.IdentityFP == "" {
		t.Fatal("B recorded a sealed link with no pinned fingerprint — the exchange left no identity")
	}
	state, peerFP, transcript := f.upstreamSecReading()
	if state != peerSecStateSealed {
		t.Fatalf("A's own reading of the link = %q, want %q", state, peerSecStateSealed)
	}
	if transcript == "" || peerFP == "" {
		t.Fatalf("A recorded sealed with peer_fp=%q transcript=%q — both are required evidence", peerFP, transcript)
	}
	t.Logf("A4: B sec_state=%s fp=%s; A peer_fp=%s T=%s", rec.SecState, rec.IdentityFP[:16], peerFP[:16], transcript[:16])
}

// ---------------------------------------------------------------------------
// A5
// ---------------------------------------------------------------------------

// TestP3140_TwoServersSealedUplinkRoundTrip — two real Server instances, A
// requires and dials B. The assertion is the POSTURE READING EACH SIDE
// PUBLISHES, not the dial's return value: A's topology edge must say sealed and
// B's peer record must say sealed. A cell that only checked `connect() == nil`
// would pass on a link that negotiated nothing, which is the defect's own shape.
func TestP3140_TwoServersSealedUplinkRoundTrip(t *testing.T) {
	b := p3140Boot(t, t.TempDir(), "srv-p3140-b5", UplinkSecRequire)
	aDir := t.TempDir()
	p3140WritePeers(t, aDir, map[string]string{"srv-p3140-b5": b.url})

	a := p3140Boot(t, aDir, "srv-p3140-a5", UplinkSecRequire)

	// A real client arrival would build this link; the setters are the ones the
	// server's own wiring uses (SetForwardServerID + SetUplinkForwardTarget).
	f := p3140Dialer(t, a, b.url, "srv-p3140-a5")
	if err := f.connect(p3140Chain(t, f)); err != nil {
		t.Fatalf("A could not establish the sealed uplink to B: %v", err)
	}

	// B's own published reading.
	bRec := p3140AwaitPeerState(t, b, "srv-p3140-a5", peerSecStateSealed, 15*time.Second)

	// A's own published reading — the topology edge an operator sees.
	edge := p3140UplinkEdge(t, a)
	if got, _ := edge["sec_state"].(string); got != peerSecStateSealed {
		t.Fatalf("A's uplink edge sec_state = %q, want %q — the dial succeeded but A does not publish a sealed link",
			got, peerSecStateSealed)
	}
	if state, _ := edge["state"].(string); state != "up" {
		t.Fatalf("A's uplink edge state = %q, want up", state)
	}
	if got, _ := edge["upstream"].(string); normalizeUpstreamURL(got) != normalizeUpstreamURL(b.url) {
		t.Fatalf("A's uplink edge upstream = %q, want %q", got, b.url)
	}

	if bRec.SecState != edge["sec_state"] {
		t.Fatalf("the two ends disagree: B says %q, A says %v", bRec.SecState, edge["sec_state"])
	}
	t.Logf("A5: A edge sec_state=%v state=%v upstream=%v; B peer sec_state=%s fp=%s",
		edge["sec_state"], edge["state"], edge["upstream"], bRec.SecState, bRec.IdentityFP[:16])
}

// p3140CorruptK1 writes a 5-byte server_identity.key into the store directory.
// This is the degraded state P31-140F is about: a short/truncated key file. The
// store refuses it rather than minting over it (session.readSeed), so the server
// has NO identity to seal with while its posture says it must seal.
func p3140CorruptK1(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, session.ServerIdentityFileName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatalf("write corrupt %s: %v", path, err)
	}
}

// frameCount reads the captured frame count without waiting.
func (w *p3140Wire) frameCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.Frames)
}

// ---------------------------------------------------------------------------
// B1 — the gate must be the POSTURE, not the material
// ---------------------------------------------------------------------------

// TestP3140_RequireCorruptK1RefusesByName — `--uplink-sec=require` with a
// corrupt (5-byte) server_identity.key and an allow-plaintext peer must REFUSE
// with the typed PEER_SEC_REQUIRED code, send ZERO relay_register frames, keep
// the link down, and admit nothing on the peer.
//
// This is the cell that kills the fail-open. The defect measured at e15c277:
// sealPosture() asked "did an identity load?" — the one state `require` exists
// to refuse is exactly the state where no identity loads, so seal went false,
// the handshake never ran, and connect() wrote relay_register on a plaintext
// socket while the log claimed the dial "will be refused by name". Here the
// same bytes must produce a named refusal and an empty wire.
func TestP3140_RequireCorruptK1RefusesByName(t *testing.T) {
	// Half 1 — a real allow-plaintext server as the peer: it must admit nothing.
	b := p3140Boot(t, t.TempDir(), "srv-p3140-b1", UplinkSecAllowPlaintext)

	aDir := t.TempDir()
	p3140WritePeers(t, aDir, map[string]string{"srv-p3140-b1": b.url})
	p3140CorruptK1(t, aDir)

	a := p3140Boot(t, aDir, "srv-p3140-a1c", UplinkSecRequire)
	f := p3140Dialer(t, a, b.url, "srv-p3140-a1c")

	err := f.connect(p3140Chain(t, f))
	if err == nil {
		t.Fatal("connect returned nil with a corrupt K1 under --uplink-sec=require — the dial went out unsealed")
	}
	code, ok := isForwardRefusal(err)
	if !ok {
		t.Fatalf("failure is not a typed refusal: %v", err)
	}
	if code != RefusalPeerSecRequired {
		t.Fatalf("refusal code = %q, want %q — the handshake's own first check is the named refusal", code, RefusalPeerSecRequired)
	}
	if up, _, _, _, _ := f.selfUplinkReading(); up {
		t.Fatal("the forwarder reports its link UP after a corrupt-K1 refusal")
	}

	// Half 1's second assertion: B admitted nothing. A plaintext admission here
	// is the exact measurement the gate took (peer srv-p3141-a, admission
	// "admitted", sec_state "plaintext") and it must be impossible now.
	st := b.srv.inventory()
	st.load()
	st.mu.Lock()
	rec := st.doc.Peers["srv-p3140-a1c"]
	var admission, secState string
	if rec != nil {
		admission, secState = rec.Admission, rec.SecState
	}
	st.mu.Unlock()
	if rec != nil && admission == peerAdmissionAdmitted {
		t.Fatalf("B ADMITTED the corrupt-K1 dialer: admission=%q sec_state=%q — a require server registered plaintext", admission, secState)
	}

	// Half 2 — a recording wire as the peer: the frame-level claim. Zero frames
	// means no hello, no registration, nothing at all was written after the
	// upgrade; the marker on the upgrade itself is still present, because the
	// posture was never in doubt.
	wire := p3140NewWire(t)
	wDir := t.TempDir()
	p3140WritePeers(t, wDir, map[string]string{"peer-cap": wire.url()})
	p3140CorruptK1(t, wDir)
	aw := p3140Boot(t, wDir, "srv-p3140-a1w", UplinkSecRequire)
	fw := p3140Dialer(t, aw, wire.url(), "srv-p3140-a1w")

	if err := fw.connect(p3140Chain(t, fw)); err == nil {
		t.Fatal("connect returned nil against the recording wire with a corrupt K1")
	} else if code, _ := isForwardRefusal(err); code != RefusalPeerSecRequired {
		t.Fatalf("wire-half refusal code = %q, want %q", code, RefusalPeerSecRequired)
	}

	// Let any late write land, then assert the wire stayed empty.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && wire.frameCount() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if n := wire.frameCount(); n != 0 {
		wire.mu.Lock()
		first := ""
		if n > 0 {
			first = p3140ControlType(t, wire.Frames[0])
		}
		total := len(wire.Frames)
		wire.mu.Unlock()
		t.Fatalf("the corrupt-K1 dial wrote %d frame(s) (first=%q of %d) — a require server must write NOTHING it cannot seal", n, first, total)
	}
	wire.mu.Lock()
	marker := wire.Header.Get(relay.SecHeader)
	wire.mu.Unlock()
	if marker == "" {
		t.Fatal("the upgrade carried no marker — the posture was read as plaintext, which is the defect this cell exists for")
	}
	t.Logf("B1: code=%s frames=%d marker=%s B_admission=%q B_sec_state=%q", code, wire.frameCount(), marker, admission, secState)
}

// TestP3140_RequireNoMatchingPeerRefuses — the gate's untested cell: a require
// server whose forward target matches NO peer record has no to_id to name, and
// the handshake refuses it by name rather than dialling with an empty to_id.
// Zero frames on the wire, link down.
func TestP3140_RequireNoMatchingPeerRefuses(t *testing.T) {
	wire := p3140NewWire(t)
	dir := t.TempDir()
	// A peer record exists, but for a DIFFERENT upstream than the one dialled.
	p3140WritePeers(t, dir, map[string]string{"peer-elsewhere": "ws://127.0.0.1:1/ws"})

	a := p3140Boot(t, dir, "srv-p3140-a6", UplinkSecRequire)
	if id, _ := a.srv.forwardPeerIdentity(); id != "" {
		t.Fatalf("forwardPeerIdentity resolved %q for an address no record names — the fixture is wrong", id)
	}
	f := p3140Dialer(t, a, wire.url(), "srv-p3140-a6")

	err := f.connect(p3140Chain(t, f))
	if err == nil {
		t.Fatal("connect returned nil with no matching peer record under `require` — an unnamed to_id reached the wire")
	}
	code, ok := isForwardRefusal(err)
	if !ok {
		t.Fatalf("failure is not a typed refusal: %v", err)
	}
	if code != RefusalPeerSecRequired {
		t.Fatalf("refusal code = %q, want %q", code, RefusalPeerSecRequired)
	}
	if up, _, _, _, _ := f.selfUplinkReading(); up {
		t.Fatal("the forwarder reports its link UP after a no-matching-peer refusal")
	}
	// The refusal is a to_id refusal: it happens BEFORE the hello, so the wire
	// sees the upgrade and nothing else.
	time.Sleep(300 * time.Millisecond)
	if n := wire.frameCount(); n != 0 {
		t.Fatalf("the no-matching-peer dial wrote %d frame(s) — the refusal must precede the hello", n)
	}
	t.Logf("B1b: code=%s frames=%d up=false", code, wire.frameCount())
}

// ---------------------------------------------------------------------------
// B2 — the dialer-side pin must actually be written
// ---------------------------------------------------------------------------

// TestP3140_DialerSidePinAfterSealedDial — both ends `require`, the dial
// completes sealed, and A's DURABLE peer record for B must carry the
// fingerprint the handshake negotiated, readable back through peerIdentityPin.
//
// The defect measured at e15c277: SetOnSealed was registered and never invoked
// (onSealedNow had zero callers, f.onSealed was never dereferenced), so A
// negotiated B's fingerprint and threw it away — ToPin stayed empty forever and
// the outbound leg was permanently trust-on-first-use. This cell asserts the
// pin on the RECORD, not on the callback: a callback that fires into nothing
// still passes a counter.
func TestP3140_DialerSidePinAfterSealedDial(t *testing.T) {
	const bID = "srv-p3140-b7"
	b := p3140Boot(t, t.TempDir(), bID, UplinkSecRequire)
	aDir := t.TempDir()
	p3140WritePeers(t, aDir, map[string]string{bID: b.url})

	a := p3140Boot(t, aDir, "srv-p3140-a7", UplinkSecRequire)
	f := p3140Dialer(t, a, b.url, "srv-p3140-a7")

	// Before the dial: no pin for B exists on A.
	if pin, ok := a.srv.peerIdentityPin(bID); ok {
		t.Fatalf("A already held pin %q for %s before any sealed contact — the fixture is wrong", pin, bID)
	}

	if err := f.connect(p3140Chain(t, f)); err != nil {
		t.Fatalf("sealed dial failed: %v", err)
	}
	state, sealedFP, _ := f.upstreamSecReading()
	if state != peerSecStateSealed || sealedFP == "" {
		t.Fatalf("dial did not complete sealed: state=%q fp=%q", state, sealedFP)
	}

	// The durable record: observed peer row carries it...
	deadline := time.Now().Add(5 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		st := a.srv.inventory()
		st.load()
		st.mu.Lock()
		if rec := st.doc.Peers[bID]; rec != nil {
			got = rec.IdentityFP
		}
		st.mu.Unlock()
		if got != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got == "" {
		t.Fatalf("A's peer record for %s carries no identity_fp after a sealed dial (negotiated %q) — the pin callback was never invoked", bID, sealedFP)
	}
	if got != sealedFP {
		t.Fatalf("A pinned %q but negotiated %q", got, sealedFP)
	}

	// ...and the accessor the next dial reads answers with it.
	pin, ok := a.srv.peerIdentityPin(bID)
	if !ok || pin != sealedFP {
		t.Fatalf("peerIdentityPin(%s) = (%q,%v), want (%q,true) — the next dial would still be trust-on-first-use", bID, pin, ok, sealedFP)
	}

	// ...and it is on DISK, not only in the in-memory doc: an operator reading
	// servers.json must see the fingerprint. The write is a forced write, but
	// the check is bounded rather than assumed.
	raw := filepath.Join(aDir, "servers.json")
	fpOnDisk := false
	diskDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(diskDeadline) {
		if bts, err := os.ReadFile(raw); err == nil && strings.Contains(string(bts), sealedFP) {
			fpOnDisk = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !fpOnDisk {
		t.Fatalf("servers.json at %s never carried the negotiated fp %q — the pin is not durable", raw, sealedFP)
	}
	t.Logf("B2: sealed fp=%s; A record identity_fp=%s; peerIdentityPin ok=%v; on disk=true", sealedFP, got, ok)
}
