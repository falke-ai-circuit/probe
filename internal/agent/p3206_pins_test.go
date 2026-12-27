package agent

// P32-06 — per-candidate pin gate cells.
//
//	1. SWAPPED pins: two candidates, each pinned to the OTHER server's K1 →
//	   no connect on either; the mismatch is a *SealedRefusal PEER_SEC_REQUIRED
//	   (policy) so the walk never reaches candidate 1. Because the swap makes
//	   "borrow the neighbour's pin" succeed, a pass proves the pin used to
//	   verify candidate 0 is candidate 0's own.
//	2. Hop to candidate 1 verifies with candidate 1's pin (dead candidate 0 →
//	   transport hop; sealed session established against pin[1]) and fails when
//	   candidate 1's key mismatches its own pin.
//	3. dual: candidate 0 refuses the sealed offer (then falls back plaintext),
//	   drops, hop to candidate 1 — candidate 1 MUST receive its own sec_hello
//	   and seal against its own pin (the per-candidate unsupportedFor map; the
//	   old process-wide flag left candidate 1 plaintext with its pin unchecked).

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// p3206Identity builds a deterministic Ed25519 identity from a repeated seed.
func p3206Identity(t *testing.T, id string, seed byte) session.Identity {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = seed
	}
	ident, err := session.NewIdentity(id, raw)
	if err != nil {
		t.Fatalf("p3206 identity %s: %v", id, err)
	}
	return ident
}

// p3206SealedPeer is a SERVER-side stub that runs the sealed handshake half
// with a K1 identity the cell chooses.
type p3206SealedPeer struct {
	k1       session.Identity
	serverID string
	hellos   atomic.Int64
	conns    atomic.Int64
	// refuseOnce: answer the FIRST sec_hello with a named refusal error frame
	// and close. Any later connection gets no answer and is dropped, so the
	// client falls back plaintext and then loses the link (a transport drop).
	refuseOnce bool
	refused    atomic.Bool
	// silentOnce (P32-09F F3): answer the FIRST sec_hello by closing without a
	// word — the v1.20.5 peer that ignores the offer. The next plaintext
	// connection is read and dropped, giving the walk a transport reason to
	// move on. Used by the per-candidate `unsupportedFor` cell because a NAMED
	// refusal on a pinned candidate now fails closed under `dual`.
	silentOnce bool
	silenced   atomic.Bool
}

func p3206StartPeer(t *testing.T, k1 session.Identity, serverID string, refuseOnce bool) (*p3206SealedPeer, string) {
	t.Helper()
	p := &p3206SealedPeer{k1: k1, serverID: serverID, refuseOnce: refuseOnce}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		p.conns.Add(1)
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		p3206Serve(conn, p)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return p, "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
}

// p3206Serve reads frames and answers sec_hello with the server half of §4.1.
func p3206Serve(conn *websocket.Conn, p *p3206SealedPeer) {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var env protocol.Envelope
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if env.Type != secFrameHello {
			if p.refuseOnce && p.refused.Load() {
				// plaintext fallback after the refusal: the agent has registered
				// in the clear; drop the link so the walk has a transport reason
				// to move to the next candidate.
				return
			}
			if p.silentOnce && p.silenced.Load() {
				// plaintext after a silent (no answer) offer: drop the link so
				// the walk has a transport reason to move on.
				return
			}
			continue
		}
		p.hellos.Add(1)
		if p.silentOnce {
			// no answer at all: close the socket; the client's offer times out
			// as errSealedNoAnswer and `dual` records the candidate unsupported.
			p.silenced.Store(true)
			return
		}
		if p.refuseOnce && !p.refused.Swap(true) {
			_ = conn.WriteMessage(websocket.TextMessage, mustJSONEnv(protocol.Envelope{
				Type:  "error",
				Error: &protocol.ErrorInfo{Code: protocol.CodePeerAdmittedDenied, Message: "sealed offer refused (p3206 peer)"},
			}))
			// let the client read the refusal then drop the link
			time.Sleep(50 * time.Millisecond)
			return
		}
		if p.refuseOnce {
			// second connection: plaintext fallback — read it, then drop the link
			return
		}
		if err := p3206AnswerHandshake(conn, p, env); err != nil {
			return
		}
	}
}

// p3206AnswerHandshake is the server half of §4.1: challenge → verify nothing
// (the client verifies US) → sign the transcript with K1 and answer sec_sealed.
func p3206AnswerHandshake(conn *websocket.Conn, p *p3206SealedPeer, hello protocol.Envelope) error {
	var h struct {
		MinterID string `json:"minter_id"`
		AgentID  string `json:"agent_id"`
		EphA     string `json:"eph_a"`
		CNonce   string `json:"cnonce"`
	}
	if err := json.Unmarshal(hello.Result, &h); err != nil {
		return err
	}
	ephA, err := base64.StdEncoding.DecodeString(h.EphA)
	if err != nil {
		return err
	}
	cnonce, err := base64.StdEncoding.DecodeString(h.CNonce)
	if err != nil {
		return err
	}
	curve := ecdh.X25519()
	ephKey, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	ephS := ephKey.PublicKey().Bytes()
	snonce := make([]byte, 32)
	if _, err := rand.Read(snonce); err != nil {
		return err
	}
	challenge := protocol.Envelope{
		Type: secFrameChallenge,
		Result: mustJSONRaw(map[string]interface{}{
			"type":      secFrameChallenge,
			"v":         1,
			"server_id": p.serverID,
			"eph_s":     base64.StdEncoding.EncodeToString(ephS),
			"snonce":    base64.StdEncoding.EncodeToString(snonce),
		}),
	}
	if err := conn.WriteMessage(websocket.TextMessage, mustJSONEnv(challenge)); err != nil {
		return err
	}
	// read sec_finish
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		return err
	}
	var fin protocol.Envelope
	if json.Unmarshal(raw, &fin) != nil || fin.Type != secFrameFinish {
		return err
	}
	t, err := session.BuildTranscript(session.TranscriptInput{
		MinterID: h.MinterID,
		AgentID:  h.AgentID,
		ServerID: p.serverID,
		EphA:     ephA,
		EphS:     ephS,
		CNonce:   cnonce,
		SNonce:   snonce,
	})
	if err != nil {
		return err
	}
	sigS, err := p.k1.Sign(t)
	if err != nil {
		return err
	}
	ack := protocol.Envelope{
		Type: secFrameSealed,
		Result: mustJSONRaw(map[string]interface{}{
			"type":       secFrameSealed,
			"v":          1,
			"server_id":  p.serverID,
			"server_pub": base64.StdEncoding.EncodeToString(p.k1.Pub),
			"sig_s":      base64.StdEncoding.EncodeToString(sigS),
			"transcript": t.Hex(),
			"kdf":        "hmac-sha256/rfc5869",
			"sec_state":  "sealed",
		}),
	}
	if err := conn.WriteMessage(websocket.TextMessage, mustJSONEnv(ack)); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Time{})
	return nil
}

func mustJSONRaw(v interface{}) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func mustJSONEnv(env protocol.Envelope) []byte {
	b, _ := json.Marshal(env)
	return b
}

// p3206Agent builds an agent over the given candidate URLs with the given pins
// (parallel slices) and posture. StateDir is a temp dir so K2 lives and dies
// with the test.
func p3206Agent(t *testing.T, urls []string, pins []string, posture string) *Agent {
	t.Helper()
	targets := make([]ServerTarget, 0, len(urls))
	for i := range urls {
		targets = append(targets, ServerTarget{URL: urls[i], Pin: pins[i]})
	}
	a := New(Config{
		Mode:           "outbound",
		URL:            urls[0],
		Targets:        targets,
		Token:          "p3206-token",
		Name:           "p3206-agent",
		Permissions:    "full",
		StateDir:       t.TempDir(),
		E2EEnabled:     false,
		AgentSec:       posture,
		AgentSecMinter: "p3206-minter",
		BackoffMin:     10 * time.Millisecond,
		BackoffMax:     20 * time.Millisecond,
	})
	a.candidateDialTimeout = 400 * time.Millisecond
	return a
}

func p3206PinHex(ident session.Identity) string {
	return hexEncode(ident.Pub)
}

// hexEncode is a tiny local helper so the test does not import encoding/hex
// only for one call site... it does anyway; kept for readability.
func hexEncode(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&0x0f])
	}
	return string(out)
}

// Cell 1 — SWAPPED pins: cand0 pinned to K1B, cand1 pinned to K1A, server 0
// signs with K1A. Borrowing the neighbour's pin would succeed; the client must
// refuse with a *SealedRefusal PEER_SEC_REQUIRED and never dial candidate 1.
func TestP3206_SwappedPinsNoConnectOnEither(t *testing.T) {
	p3110aShortWait(t)
	k1a := p3206Identity(t, "srv-a", 1)
	k1b := p3206Identity(t, "srv-b", 2)
	peerA, urlA := p3206StartPeer(t, k1a, "p3206-srv-a", false)
	peerB, urlB := p3206StartPeer(t, k1b, "p3206-srv-b", false)

	a := p3206Agent(t,
		[]string{urlA, urlB},
		[]string{p3206PinHex(k1b), p3206PinHex(k1a)}, // swapped
		AgentSecRequire)
	done, _ := p3205Run(a)
	var err error
	select {
	case err = <-done:
	case <-time.After(6 * time.Second):
		a.Stop()
		t.Fatal("require-posture agent did not exit after a pin verification failure on candidate 0")
	}
	if err == nil {
		t.Fatal("runOutbound returned nil: the sealed handshake verified against the WRONG candidate's pin")
	}
	code, ok := IsSealedRefusal(err)
	if !ok {
		t.Fatalf("error = %v (%T), want a typed *SealedRefusal", err, err)
	}
	if code != protocol.CodePeerSecRequired {
		t.Fatalf("refusal code = %q, want %q", code, protocol.CodePeerSecRequired)
	}
	if !strings.Contains(err.Error(), "does not verify against the pinned K1") {
		t.Fatalf("refusal does not name the pin verification failure: %v", err)
	}
	if got := peerB.conns.Load(); got != 0 {
		t.Fatalf("candidate 1 was dialled %d times after a POLICY refusal on candidate 0; the walk must not advance past a pin mismatch", got)
	}
	if got := peerA.hellos.Load(); got != 1 {
		t.Fatalf("candidate 0 received %d sec_hello offers, want exactly 1 (no retry loop over a posture answer)", got)
	}
	if got := a.SecState(); got != agentSecStatePlaintext {
		t.Fatalf("SecState = %q after a refused handshake, want plaintext", got)
	}
	t.Logf("swapped pins: refusal %s (%v); cand0 hellos=%d, cand1 conns=%d", code, err, peerA.hellos.Load(), peerB.conns.Load())
}

// Cell 2 — a transport hop to candidate 1 verifies with CANDIDATE 1's pin: a
// dead candidate 0, candidate 1 seals with its own K1 which is its own pin.
func TestP3206_HopVerifiesWithCandidate1Pin(t *testing.T) {
	deadURL, _ := p3205DeadListener(t)
	k1a := p3206Identity(t, "srv-a", 3)
	k1b := p3206Identity(t, "srv-b", 4)
	peerB, urlB := p3206StartPeer(t, k1b, "p3206-srv-b", false)

	a := p3206Agent(t,
		[]string{deadURL, urlB},
		[]string{p3206PinHex(k1a), p3206PinHex(k1b)},
		AgentSecRequire)
	_, stop := p3205Run(a)
	defer stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && a.SecState() != agentSecStateSealed {
		time.Sleep(10 * time.Millisecond)
	}
	if got := a.SecState(); got != agentSecStateSealed {
		t.Fatalf("SecState = %q after hopping to candidate 1 whose key matches its own pin, want sealed; states=%v", got, a.CandidateStates())
	}
	if got := peerB.hellos.Load(); got < 1 {
		t.Fatalf("candidate 1 received no sec_hello")
	}
	if hops := a.FailoverHops(); hops < 1 {
		t.Fatalf("FailoverHops() = %d, want >= 1 (a transport hop to candidate 1)", hops)
	}
	t.Logf("hop pin: cand1 sealed, hellos=%d hops=%d states=%v", peerB.hellos.Load(), a.FailoverHops(), a.CandidateStates())
}

// Cell 2b — candidate 1's key mismatches ITS OWN pin: refusal, not a sealed
// session (and never candidate 0's pin verifying it — pin[0] is K1A and
// candidate 1 signs with K1B).
func TestP3206_HopCandidate1PinMismatchRefused(t *testing.T) {
	p3110aShortWait(t)
	deadURL, _ := p3205DeadListener(t)
	k1a := p3206Identity(t, "srv-a", 5)
	k1b := p3206Identity(t, "srv-b", 6)
	peerB, urlB := p3206StartPeer(t, k1b, "p3206-srv-b", false)

	a := p3206Agent(t,
		[]string{deadURL, urlB},
		[]string{p3206PinHex(k1a), p3206PinHex(k1a)}, // cand1 pinned to cand0's key
		AgentSecRequire)
	done, _ := p3205Run(a)
	var err error
	select {
	case err = <-done:
	case <-time.After(6 * time.Second):
		a.Stop()
		t.Fatal("agent did not exit after candidate 1's pin mismatch")
	}
	code, ok := IsSealedRefusal(err)
	if !ok {
		t.Fatalf("error = %v (%T), want a typed *SealedRefusal", err, err)
	}
	if code != protocol.CodePeerSecRequired {
		t.Fatalf("refusal code = %q, want %q", code, protocol.CodePeerSecRequired)
	}
	if got := a.SecState(); got != agentSecStatePlaintext {
		t.Fatalf("SecState = %q, want plaintext", got)
	}
	t.Logf("hop pin mismatch: %s %v (cand1 hellos=%d)", code, err, peerB.hellos.Load())
}

// Cell 3 — dual: candidate 0 does not answer the sealed offer (the old-server
// case), falls back plaintext, then the link drops → hop to candidate 1, which
// MUST get its own sec_hello and seal against its own pin. Fails on a
// process-wide `unsupported` bool (candidate 1 would be skipped and register
// plaintext with its pin unchecked).
//
// P32-09F F3 changed the NAMED-refusal half of this rig: a peer that answers
// the offer with a refusal on a PINNED candidate now fails closed under dual
// (never falls back plaintext) — that is TestP3209F_F3_DualPinnedRefusalFailsClosed.
// The per-candidate `unsupportedFor` map is measured here through the
// silent-peer path, which still falls back for `dual`.
func TestP3206_DualRefusalDoesNotLeakAcrossCandidates(t *testing.T) {
	p3110aShortWait(t)
	k1a := p3206Identity(t, "srv-a", 7)
	k1b := p3206Identity(t, "srv-b", 8)
	peerA, urlA := p3206StartPeer(t, k1a, "p3206-srv-a", false)
	peerA.silentOnce = true
	peerB, urlB := p3206StartPeer(t, k1b, "p3206-srv-b", false)

	a := p3206Agent(t,
		[]string{urlA, urlB},
		[]string{p3206PinHex(k1a), p3206PinHex(k1b)},
		AgentSecDual)
	a.candCooldown = 30 * time.Second
	_, stop := p3205Run(a)
	defer stop()

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if a.SecState() == agentSecStateSealed && peerB.hellos.Load() >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := peerB.hellos.Load(); got < 1 {
		t.Fatalf("candidate 1 received %d sec_hello offers: a dual refusal on candidate 0 suppressed the sealed offer on candidate 1 (process-wide unsupported instead of per-candidate)", got)
	}
	if got := a.SecState(); got != agentSecStateSealed {
		t.Fatalf("SecState = %q after candidate 1 answered the sealed offer, want sealed; cand states=%v", got, a.CandidateStates())
	}
	if got := peerA.hellos.Load(); got != 1 {
		t.Fatalf("candidate 0 received %d sec_hello offers, want 1 (its refusal is remembered per candidate)", got)
	}
	t.Logf("dual per-candidate: cand0 hellos=%d, cand1 hellos=%d, SecState=%s, hops=%d",
		peerA.hellos.Load(), peerB.hellos.Load(), a.SecState(), a.FailoverHops())
}
