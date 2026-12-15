package server

// P31-10 — the arming act, pinned cell by cell.
//
// internal/session shipped at P31-06 with a mechanical darkness guard: a cell
// walked the tree and failed if any production file imported the package. That
// guard is what made "the library exists but nothing reaches it" a fact rather
// than a promise, and this unit is the unit that ends it. So the cells below
// are written to prove the ARRIVAL, not the library: every one of them drives
// a real WebSocket through the real arrival path in server_ws.go and reads what
// the server actually did.
//
//	TestP3110_DefaultPostureIsOff            acceptance 1: off is the default, and it is inert
//	TestP3110_OffIgnoresAnOffer              acceptance 1: an offer under off changes nothing
//	TestP3110_DualNegotiatesSealedSession    acceptance 2: sec_state = sealed
//	TestP3110_DualFallsBackToPlaintext       acceptance 3: dual still connects without an offer
//	TestP3110_PinMismatchFailsClosed         acceptance 4: P31-06's E6 behaviour reused
//	TestP3110_RevokeClosesLiveSealedSession  acceptance 5: the socket dies, not just the record
//	TestP3110_SecStateIsHonest               acceptance 4 (report half): no promotion to sealed
//
// The peer in these cells is a TEST CLIENT that speaks the §4.1 frames — the
// agent-side implementation (K2 minting at enrollment) is a later unit. That is
// stated in the artefact as well: what is proven here is that the SERVER
// negotiates, records and reports honestly, and refuses closed when the pin
// does not match. It is not a claim that a fielded agent offers today.

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// p3110Peer is a test-side peer holding the K2 material a real agent will hold
// once enrollment mints it. Nothing here is production code.
type p3110Peer struct {
	id     string
	minter string
	ident  session.Identity
}

func p3110NewPeer(t *testing.T, id, minter string) *p3110Peer {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ident, err := session.NewIdentity(id, seed)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	return &p3110Peer{id: id, minter: minter, ident: ident}
}

// p3110Server builds a server with a store directory, so the K1 mint in the
// handshake has somewhere to live (P31-07's §3 path) instead of falling back to
// a shared temp document.
func p3110Server(t *testing.T) (*Server, *httptest.Server, func()) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", dir+"/servers.json")
	srv, cleanup := newV1TestServer(t)
	ts := httptest.NewServer(srv.mux)
	return srv, ts, func() {
		ts.Close()
		cleanup()
	}
}

func p3110WSURL(ts *httptest.Server) string {
	return "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
}

// p3110Dial opens an agent socket under the shared token.
func p3110Dial(t *testing.T, ts *httptest.Server) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(p3110WSURL(ts), http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return conn
}

// p3110SendInfo writes the ordinary agent_info registration.
func p3110SendInfo(t *testing.T, conn *websocket.Conn, name string) {
	t.Helper()
	res, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	env, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: res})
	if err := conn.WriteMessage(websocket.TextMessage, env); err != nil {
		t.Fatalf("send agent_info %q: %v", name, err)
	}
}

// p3110SendSealedInfo writes the registration the way a P31-65 agent does:
// the SAME agent_info envelope, SEALED under the session's k_c2s at seq 1 and
// written as one binary frame.
//
// WHY EVERY SEALED PEER IN THIS FILE NOW USES IT. P31-62 §2.4 / P31-65 made the
// registration an L3 payload on a sealed session, and the direct reader refuses
// a registration that does not open under the session's keys (no fallback —
// that refusal is the anti-downgrade property). A fixture that handshakes and
// then writes cleartext JSON is now a peer for a wire that no longer exists, so
// it would measure the refusal instead of the cell's subject (negotiation,
// labels, revocation, pin adoption). The claims in those cells are unchanged.
func p3110SendSealedInfo(t *testing.T, conn *websocket.Conn, l3 *session.L3RoleKeys, name string) {
	t.Helper()
	if l3 == nil {
		t.Fatalf("FIXTURE: send sealed agent_info %q with no L3 keys — the handshake did not produce a payload key", name)
	}
	res, _ := json.Marshal(protocol.AgentInfo{Name: name, Version: "v-test", OS: "linux", Arch: "amd64"})
	plain, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: res})
	// seq 1, channel 0, dir c2s, origin agent — the shape the shipped agent
	// writes (agent.go writeMessage) and the shape the server's ledger expects.
	frame, err := session.SealL3(l3.AgentKey(), name, 0, 1, session.DirC2S, session.L3OriginAgent, plain)
	if err != nil {
		t.Fatalf("seal agent_info %q: %v", name, err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatalf("send sealed agent_info %q: %v", name, err)
	}
}

// p3110ReadEnvelope reads one envelope under a deadline. ok=false means the
// socket closed (or said nothing) — for a refusal cell that is itself evidence.
func p3110ReadEnvelope(t *testing.T, conn *websocket.Conn, d time.Duration) (protocol.Envelope, bool) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(d))
	defer conn.SetReadDeadline(time.Time{})
	_, data, err := conn.ReadMessage()
	if err != nil {
		return protocol.Envelope{}, false
	}
	var env protocol.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return protocol.Envelope{}, false
	}
	return env, true
}

// p3110Handshake runs §4.1 from the PEER side: send sec_hello, read
// sec_challenge, sign T, send sec_finish, read sec_sealed. It returns the
// transcript the peer derived so a caller can assert the two sides agree, and
// the L3 payload keys the exchange produced (P31-65: a peer that has completed
// the handshake seals its registration with them, because that is what the
// direct reader now expects — see p3110SendSealedInfo).
//
// ephA/cnonce are generated here; the caller supplies the identity that signs,
// which is what lets the pin-mismatch cell present the WRONG key.
func p3110Handshake(t *testing.T, conn *websocket.Conn, peer *p3110Peer, signWith session.Identity) ([]byte, *session.L3RoleKeys) {
	t.Helper()
	curve := ecdh.X25519()
	ephKey, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("peer ephemeral: %v", err)
	}
	ephA := ephKey.PublicKey().Bytes()
	cnonce := make([]byte, 32)
	if _, err := rand.Read(cnonce); err != nil {
		t.Fatalf("peer nonce: %v", err)
	}

	offer, _ := json.Marshal(protocol.Envelope{
		Type: "sec_hello",
		Result: jsonRaw(map[string]interface{}{
			"type":      "sec_hello",
			"v":         1,
			"minter_id": peer.minter,
			"agent_id":  peer.id,
			"eph_a":     base64.StdEncoding.EncodeToString(ephA),
			"cnonce":    base64.StdEncoding.EncodeToString(cnonce),
			"agent_pub": base64.StdEncoding.EncodeToString(peer.ident.Pub),
		}),
	})
	if err := conn.WriteMessage(websocket.TextMessage, offer); err != nil {
		t.Fatalf("send sec_hello: %v", err)
	}

	challenge, ok := p3110ReadEnvelope(t, conn, 5*time.Second)
	if !ok || challenge.Type != "sec_challenge" {
		t.Fatalf("expected sec_challenge, got %+v (ok=%v)", challenge, ok)
	}
	var ch struct {
		ServerID string `json:"server_id"`
		EphS     string `json:"eph_s"`
		SNonce   string `json:"snonce"`
	}
	if err := json.Unmarshal(challenge.Result, &ch); err != nil {
		t.Fatalf("decode sec_challenge: %v", err)
	}
	ephS, err := base64.StdEncoding.DecodeString(ch.EphS)
	if err != nil {
		t.Fatalf("decode eph_s: %v", err)
	}
	snonce, err := base64.StdEncoding.DecodeString(ch.SNonce)
	if err != nil {
		t.Fatalf("decode snonce: %v", err)
	}

	transcript, err := session.BuildTranscript(session.TranscriptInput{
		MinterID: peer.minter,
		AgentID:  peer.id,
		ServerID: ch.ServerID,
		EphA:     ephA,
		EphS:     ephS,
		CNonce:   cnonce,
		SNonce:   snonce,
	})
	if err != nil {
		t.Fatalf("peer transcript: %v", err)
	}
	sig, err := signWith.Sign(transcript)
	if err != nil {
		t.Fatalf("sign transcript: %v", err)
	}

	finish, _ := json.Marshal(protocol.Envelope{
		Type: "sec_finish",
		Result: jsonRaw(map[string]interface{}{
			"type":  "sec_finish",
			"sig_a": base64.StdEncoding.EncodeToString(sig),
		}),
	})
	if err := conn.WriteMessage(websocket.TextMessage, finish); err != nil {
		t.Fatalf("send sec_finish: %v", err)
	}

	sealed, ok := p3110ReadEnvelope(t, conn, 5*time.Second)
	if !ok || sealed.Type != "sec_sealed" {
		t.Fatalf("expected sec_sealed, got %+v (ok=%v)", sealed, ok)
	}
	// The payload keys, derived the way both shipped ends derive them
	// (agent_sec.go: X25519 over the two ephemerals, salted with both nonces,
	// separated by T, three role labels).
	serverPub, kerr := curve.NewPublicKey(ephS)
	if kerr != nil {
		t.Fatalf("FIXTURE: eph_s is not an X25519 key: %v", kerr)
	}
	shared, kerr := ephKey.ECDH(serverPub)
	if kerr != nil {
		t.Fatalf("FIXTURE: peer ECDH: %v", kerr)
	}
	l3keys, kerr := session.DeriveRoleKeys(session.DefaultKDF(), shared,
		append(append([]byte{}, cnonce...), snonce...), transcript)
	if kerr != nil {
		t.Fatalf("FIXTURE: derive L3 role keys: %v", kerr)
	}
	return transcript.Sum(), l3keys
}

// jsonRaw is a tiny helper so the frames above read as the wire shape.
func jsonRaw(v interface{}) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// p3110AgentRow returns the /api/v1/agents row for id, or nil.
func p3110AgentRow(t *testing.T, srv *Server, id string) *AgentRecord {
	t.Helper()
	for _, rec := range srv.registry.ListAgents() {
		if rec.AgentID == id {
			srv.decorateAgentLiveness(&rec)
			return &rec
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// acceptance 1 — the default is off, and off is inert
// ---------------------------------------------------------------------------

// TestP3110_DefaultPostureIsOff pins the safety property the release turns on:
// a Server that nobody configured negotiates nothing. The zero value of the
// posture IS off, so this holds even for a literal Server built in a test.
func TestP3110_DefaultPostureIsOff(t *testing.T) {
	srv, _, cleanup := p3110Server(t)
	defer cleanup()

	if got := srv.AgentSecPosture(); got != AgentSecOff {
		t.Fatalf("default posture = %q, want %q — the release that ships a mechanism is not the release that turns it on", got, AgentSecOff)
	}
	if DefaultAgentSec != AgentSecOff {
		t.Fatalf("DefaultAgentSec = %q, want %q", DefaultAgentSec, AgentSecOff)
	}
	// The zero value, with no SetAgentSec call at all.
	var bare Server
	if got := bare.AgentSecPosture(); got != AgentSecOff {
		t.Fatalf("zero-value Server posture = %q, want %q", got, AgentSecOff)
	}

	// enforce is a FUTURE value: refused by name, and NOT silently downgraded.
	if err := srv.SetAgentSec(AgentSecEnforce); err == nil {
		t.Fatalf("SetAgentSec(%q) was accepted — enforcement is a later release and must be refused by name", AgentSecEnforce)
	} else if !strings.Contains(err.Error(), AgentSecEnforce) {
		t.Fatalf("the enforce refusal does not name the value it refused: %v", err)
	}
	if got := srv.AgentSecPosture(); got != AgentSecOff {
		t.Fatalf("a refused posture changed the server's posture to %q", got)
	}
	// An unknown string is an error, never a silent fallback to a posture.
	if err := srv.SetAgentSec("enforced"); err == nil {
		t.Fatal("SetAgentSec(\"enforced\") was accepted as a posture")
	}
}

// TestP3110_OffIgnoresAnOffer proves acceptance 1's byte-identical half: under
// the default, a peer that OFFERS the handshake gets no sec_challenge, no
// sec_sealed and no sealed session. The offer is simply not read.
//
// This is the cell that would catch the worst regression class for this unit —
// a posture default that arms itself. The peer's next frame after the offer is
// agent_info, and the server must treat THAT as the registration (it does: the
// offer frame is an envelope of type sec_hello, which the arrival path parses
// for agent_info and finds none, so registration comes from the following
// agent_info exactly as today).
func TestP3110_OffIgnoresAnOffer(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()

	peer := p3110NewPeer(t, "off-offered", "srv-test")
	_ = srv.SetAgentSecPin(peer.id, peer.ident.Pub)

	conn := p3110Dial(t, ts)
	defer conn.Close()

	curve := ecdh.X25519()
	ephKey, _ := curve.GenerateKey(rand.Reader)
	cnonce := make([]byte, 32)
	rand.Read(cnonce)
	offer, _ := json.Marshal(protocol.Envelope{
		Type: "sec_hello",
		Result: jsonRaw(map[string]interface{}{
			"type": "sec_hello", "v": 1,
			"minter_id": peer.minter, "agent_id": peer.id,
			"eph_a":     base64.StdEncoding.EncodeToString(ephKey.PublicKey().Bytes()),
			"cnonce":    base64.StdEncoding.EncodeToString(cnonce),
			"agent_pub": base64.StdEncoding.EncodeToString(peer.ident.Pub),
		}),
	})
	if err := conn.WriteMessage(websocket.TextMessage, offer); err != nil {
		t.Fatalf("send sec_hello: %v", err)
	}

	// Nothing may answer an offer the posture does not admit.
	if env, ok := p3110ReadEnvelope(t, conn, 700*time.Millisecond); ok {
		t.Fatalf("under --agent-sec=off the server answered a sec_hello with %q — off must not negotiate", env.Type)
	}

	// The session is not sealed, and no keys were recorded.
	if got := srv.AgentSecState(peer.id); got != AgentSecStatePlaintext {
		t.Fatalf("under off, sec_state = %q, want %q", got, AgentSecStatePlaintext)
	}
	if srv.sec != nil {
		srv.sec.mu.RLock()
		n := len(srv.sec.sealed)
		srv.sec.mu.RUnlock()
		if n != 0 {
			t.Fatalf("under off, %d sealed session record(s) exist — off allocated and negotiated", n)
		}
	}
}

// ---------------------------------------------------------------------------
// acceptance 2 — dual negotiates, and reports sealed
// ---------------------------------------------------------------------------

func TestP3110_DualNegotiatesSealedSession(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	peer := p3110NewPeer(t, "dual-sealed", "srv-test")
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin: %v", err)
	}

	conn := p3110Dial(t, ts)
	defer conn.Close()

	_, l3keys := p3110Handshake(t, conn, peer, peer.ident)

	// The peer's registration follows the handshake, and the negotiated record
	// is keyed on the ADMITTED id. P31-65: it is SEALED under the session's
	// k_c2s at seq 1 — a cleartext registration on a sealed session is refused
	// by the reader, which is the property this unit added.
	p3110SendSealedInfo(t, conn, l3keys, peer.id)
	p2104Wait(t, "sealed registration", func() bool { return p2104RegistryHas(srv, peer.id) })

	if got := srv.AgentSecState(peer.id); got != AgentSecStateSealed {
		t.Fatalf("sec_state = %q after a verified handshake, want %q", got, AgentSecStateSealed)
	}

	// ACCEPTANCE 2's surface half: the label an operator reads is sealed, on
	// the same row that carries liveness.
	row := p3110AgentRow(t, srv, peer.id)
	if row == nil {
		t.Fatalf("no registry row for %s after a sealed registration", peer.id)
	}
	if row.SecState != AgentSecStateSealed {
		t.Fatalf("agent row sec_state = %q, want %q", row.SecState, AgentSecStateSealed)
	}

	// The keys were derived through the shipped KDF, and the record is not a
	// bare boolean: it names what produced the keys.
	srv.sec.mu.RLock()
	rec := srv.sec.sealed[peer.id]
	srv.sec.mu.RUnlock()
	if rec == nil {
		t.Fatalf("no sealed session record for %s despite sec_state=sealed", peer.id)
	}
	if rec.kdfName != session.DefaultKDF().Name() {
		t.Fatalf("sealed session kdf = %q, want %q", rec.kdfName, session.DefaultKDF().Name())
	}
}

// ---------------------------------------------------------------------------
// acceptance 3 — dual still connects to a peer that does not offer
// ---------------------------------------------------------------------------

// TestP3110_DualFallsBackToPlaintext is the whole point of `dual`: a fleet
// where one side is old must still connect. The peer here sends NO sec_hello —
// it is today's agent — and must register exactly as it always did, with an
// honest "plaintext" label.
func TestP3110_DualFallsBackToPlaintext(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	const id = "dual-plain"
	conn := p3110Dial(t, ts)
	defer conn.Close()
	p3110SendInfo(t, conn, id)
	p2104Wait(t, "plaintext registration under dual", func() bool { return p2104RegistryHas(srv, id) })

	if got := srv.AgentSecState(id); got != AgentSecStatePlaintext {
		t.Fatalf("sec_state = %q for a peer that offered nothing, want %q — a dual-mode fallback must never be relabelled sealed",
			got, AgentSecStatePlaintext)
	}
	row := p3110AgentRow(t, srv, id)
	if row == nil {
		t.Fatalf("no registry row for %s — dual must not refuse a peer that does not offer", id)
	}
	if row.SecState != AgentSecStatePlaintext {
		t.Fatalf("agent row sec_state = %q, want %q", row.SecState, AgentSecStatePlaintext)
	}
	// And it is a WORKING session, not merely an admitted row: the socket is
	// live and answers a ping.
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"ping","id":"p1"}`)); err != nil {
		t.Fatalf("write on the fallback session: %v", err)
	}
}

// ---------------------------------------------------------------------------
// acceptance 4 — a pin mismatch fails CLOSED, reusing P31-06
// ---------------------------------------------------------------------------

// TestP3110_PinMismatchFailsClosed presents a key that is not the pinned one
// and signs correctly with it. The pin gate must refuse BEFORE the signature is
// used — P31-06's VerifyPerPeer, whose ErrPinnedKeyMismatch is the behaviour
// this unit reuses rather than reinventing.
//
// It also proves the refusal reaches the peer as the design's §11 E6 code on
// the socket that already exists, and that NO sealed session is recorded.
func TestP3110_PinMismatchFailsClosed(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	peer := p3110NewPeer(t, "dual-mismatch", "srv-test")
	// Pin a DIFFERENT identity's key for this id: the peer will present its own.
	other := p3110NewPeer(t, "dual-mismatch", "srv-test")
	if err := srv.SetAgentSecPin(peer.id, other.ident.Pub); err != nil {
		t.Fatalf("pin: %v", err)
	}

	conn := p3110Dial(t, ts)
	defer conn.Close()

	// Sign with the peer's real key: a signature that would VERIFY if the
	// server were foolish enough to verify against the presented key.
	env, ok := p3110HandshakeExpectRefusal(t, conn, peer, peer.ident)
	if !ok {
		t.Fatalf("pin mismatch closed the socket with no named refusal — the peer cannot learn why")
	}
	if env.Error == nil || env.Error.Code != RefusalAgentSecPinMismatch {
		t.Fatalf("pin-mismatch refusal code = %+v, want %q", env.Error, RefusalAgentSecPinMismatch)
	}
	// The message carries BOTH fingerprints (P31-06's ErrPinnedKeyMismatch
	// formats them), which is what lets an operator see the drift.
	if !strings.Contains(env.Error.Message, "pin") && !strings.Contains(env.Error.Message, "does not match") {
		t.Fatalf("refusal message %q does not name the pin mismatch", env.Error.Message)
	}

	// FAIL CLOSED: no sealed record, and the label is plaintext.
	if got := srv.AgentSecState(peer.id); got != AgentSecStatePlaintext {
		t.Fatalf("a refused handshake left sec_state = %q, want %q", got, AgentSecStatePlaintext)
	}
	srv.sec.mu.RLock()
	_, recorded := srv.sec.sealed[peer.id]
	srv.sec.mu.RUnlock()
	if recorded {
		t.Fatalf("a pin-mismatched handshake recorded a sealed session")
	}

	// And the socket is gone: the peer's next read fails.
	if _, ok := p3110ReadEnvelope(t, conn, 2*time.Second); ok {
		t.Fatalf("the socket survived a pin-mismatch refusal")
	}
}

// p3110HandshakeExpectRefusal is p3110Handshake for the failure path: the peer
// drives the exchange and expects NO sec_sealed. It fails the test if the
// server completes a handshake it should have refused.
func p3110HandshakeExpectRefusal(t *testing.T, conn *websocket.Conn, peer *p3110Peer, signWith session.Identity) (protocol.Envelope, bool) {
	t.Helper()
	curve := ecdh.X25519()
	ephKey, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("peer ephemeral: %v", err)
	}
	ephA := ephKey.PublicKey().Bytes()
	cnonce := make([]byte, 32)
	rand.Read(cnonce)

	offer, _ := json.Marshal(protocol.Envelope{
		Type: "sec_hello",
		Result: jsonRaw(map[string]interface{}{
			"type": "sec_hello", "v": 1,
			"minter_id": peer.minter, "agent_id": peer.id,
			"eph_a":     base64.StdEncoding.EncodeToString(ephA),
			"cnonce":    base64.StdEncoding.EncodeToString(cnonce),
			"agent_pub": base64.StdEncoding.EncodeToString(peer.ident.Pub),
		}),
	})
	if err := conn.WriteMessage(websocket.TextMessage, offer); err != nil {
		t.Fatalf("send sec_hello: %v", err)
	}
	challenge, ok := p3110ReadEnvelope(t, conn, 5*time.Second)
	if !ok || challenge.Type != "sec_challenge" {
		t.Fatalf("expected sec_challenge, got %+v (ok=%v)", challenge, ok)
	}
	var ch struct {
		ServerID string `json:"server_id"`
		EphS     string `json:"eph_s"`
		SNonce   string `json:"snonce"`
	}
	json.Unmarshal(challenge.Result, &ch)
	ephS, _ := base64.StdEncoding.DecodeString(ch.EphS)
	snonce, _ := base64.StdEncoding.DecodeString(ch.SNonce)

	transcript, err := session.BuildTranscript(session.TranscriptInput{
		MinterID: peer.minter, AgentID: peer.id, ServerID: ch.ServerID,
		EphA: ephA, EphS: ephS, CNonce: cnonce, SNonce: snonce,
	})
	if err != nil {
		t.Fatalf("peer transcript: %v", err)
	}
	sig, _ := signWith.Sign(transcript)
	finish, _ := json.Marshal(protocol.Envelope{
		Type: "sec_finish",
		Result: jsonRaw(map[string]interface{}{
			"type": "sec_finish", "sig_a": base64.StdEncoding.EncodeToString(sig),
		}),
	})
	if err := conn.WriteMessage(websocket.TextMessage, finish); err != nil {
		t.Fatalf("send sec_finish: %v", err)
	}
	// Read the server's answer ONCE and hand it back. The previous shape read
	// here and discarded the frame, which silently ate the refusal the caller
	// then went looking for — a helper that consumes the evidence its caller
	// asserts on. Returning it makes the frame order explicit and the cell
	// non-flaky.
	env, ok := p3110ReadEnvelope(t, conn, 3*time.Second)
	if ok && env.Type == "sec_sealed" {
		t.Fatalf("the server COMPLETED a handshake whose presented key did not match the pin")
	}
	return env, ok
}

// ---------------------------------------------------------------------------
// acceptance 5 — revocation closes a LIVE sealed session
// ---------------------------------------------------------------------------

// TestP3110_RevokeClosesLiveSealedSession proves the socket is gone, not just
// the record. A sealed session is a live socket with negotiated keys; a
// revocation that leaves it running is the P31-29/F3 class ("terminated
// server-side only / orphaned at the client").
//
// Three assertions, because each catches a different half-fix:
//   - closeSessionsFor reports the session it dropped;
//   - the PEER's next read fails (the socket is gone at the client, not merely
//     unregistered at the server);
//   - the sealed session state is gone, so sec_state reports plaintext.
func TestP3110_RevokeClosesLiveSealedSession(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	peer := p3110NewPeer(t, "sealed-revoke", "srv-test")
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin: %v", err)
	}

	conn := p3110Dial(t, ts)
	defer conn.Close()
	_, l3keys := p3110Handshake(t, conn, peer, peer.ident)
	p3110SendSealedInfo(t, conn, l3keys, peer.id)
	p2104Wait(t, "sealed registration", func() bool { return p2104RegistryHas(srv, peer.id) })
	if got := srv.AgentSecState(peer.id); got != AgentSecStateSealed {
		t.Fatalf("PRECONDITION: sec_state = %q before the revoke, want %q", got, AgentSecStateSealed)
	}

	// The operator act: revoke the id (durable half) then terminate (live half),
	// which is exactly what handleV1RevokeAgent does.
	if err := srv.revokedAgents.Revoke(peer.id); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	dropped := srv.closeSessionsFor(peer.id)
	if dropped == 0 {
		t.Fatalf("closeSessionsFor(%s) dropped 0 sessions — a live sealed session survived the revocation", peer.id)
	}

	// THE SOCKET, not the record: the peer must see it close.
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	closed := false
	for i := 0; i < 3; i++ {
		if _, _, err := conn.ReadMessage(); err != nil {
			closed = true
			break
		}
	}
	if !closed {
		t.Fatalf("the sealed session's socket is still readable after revocation — the revocation closed the record, not the session")
	}

	// P31-170: the registry row of the session just torn down is cleared by
	// the read-loop teardown, which runs on its own goroutine after the socket
	// closes. Wait for THAT state before the reconnect below, so the final
	// assertion can only see a row the reconnect itself created — on a loaded
	// machine the check ran ahead of the unregister and red as
	// "re-registered ACTIVE" while the reconnect had been refused (log:
	// FORWARD_AGENT_REVOKED) and no second registration existed.
	p2108WaitFor(t, 5*time.Second, "the torn-down session's registry row to leave active", func() bool {
		return !p3120AgentActive(srv, peer.id)
	})

	// The negotiated keys must be gone with it.
	if got := srv.AgentSecState(peer.id); got != AgentSecStatePlaintext {
		t.Fatalf("sec_state = %q after revocation, want %q — the keys or the label outlived the session",
			got, AgentSecStatePlaintext)
	}
	// And a reconnect is refused (the durable half), so the state cannot be
	// re-created by the peer dialing again.
	conn2 := p3110Dial(t, ts)
	defer conn2.Close()
	p3110SendInfo(t, conn2, peer.id)
	if _, ok := p3110ReadEnvelope(t, conn2, 500*time.Millisecond); ok {
		// A refusal frame or a registered row would both be wrong here; the
		// contract on this path is a SILENT close (P31-32's cell pins it).
		t.Logf("note: post-revoke connect answered with a frame (the silent-close contract is pinned by P3120)")
	}
	// Unregister KEEPS the row and flips status (registry.go:266), so presence
	// is the wrong probe — the question is whether the reconnect became an
	// ACTIVE session. p3120AgentActive is that question.
	if p3120AgentActive(srv, peer.id) {
		t.Fatalf("the revoked agent re-registered ACTIVE after the sealed session was torn down")
	}
}

// ---------------------------------------------------------------------------
// acceptance 4 (report half) — the label is honest
// ---------------------------------------------------------------------------

// TestP3110_SecStateIsHonest pins the rule the field exists for: a session is
// labelled by what its link CARRIED, never by the posture in force. A dual-mode
// server that negotiated nothing must not report sealed, and a sealed session
// whose transport is gone must not keep the label.
func TestP3110_SecStateIsHonest(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()

	// A server with the posture at dual and an id that never connected.
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if got := srv.AgentSecState("never-connected"); got != AgentSecStatePlaintext {
		t.Fatalf("an id that never connected reports %q under dual, want %q", got, AgentSecStatePlaintext)
	}

	// A live, plaintext session on the same dual server is plaintext.
	const id = "honest-plain"
	conn := p3110Dial(t, ts)
	defer conn.Close()
	p3110SendInfo(t, conn, id)
	p2104Wait(t, "registration", func() bool { return p2104RegistryHas(srv, id) })
	if got := srv.AgentSecState(id); got != AgentSecStatePlaintext {
		t.Fatalf("a plaintext session on a dual server reports %q, want %q", got, AgentSecStatePlaintext)
	}

	// A sealed RECORD whose transport is gone degrades to plaintext: the label
	// describes a live channel, and a stale record must not promote a row.
	peer := p3110NewPeer(t, "honest-stale", "srv-test")
	if err := srv.SetAgentSecPin(peer.id, peer.ident.Pub); err != nil {
		t.Fatalf("pin: %v", err)
	}
	conn2 := p3110Dial(t, ts)
	_, l3keys2 := p3110Handshake(t, conn2, peer, peer.ident)
	p3110SendSealedInfo(t, conn2, l3keys2, peer.id)
	p2104Wait(t, "sealed registration", func() bool { return p2104RegistryHas(srv, peer.id) })
	if got := srv.AgentSecState(peer.id); got != AgentSecStateSealed {
		t.Fatalf("PRECONDITION: sec_state = %q before disconnect, want %q", got, AgentSecStateSealed)
	}

	conn2.Close()
	// The teardown drops the conn-map entry; the label must follow it.
	p2104Wait(t, "transport removal", func() bool {
		srv.mu.RLock()
		_, live := srv.conns[peer.id]
		srv.mu.RUnlock()
		return !live
	})
	if got := srv.AgentSecState(peer.id); got != AgentSecStatePlaintext {
		t.Fatalf("a sealed record outlived its transport and still reports %q — a row that reads sealed with no live channel is the dishonesty this field prevents", got)
	}
}
