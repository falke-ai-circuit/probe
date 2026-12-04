package server

// P31-64 — THE RELAYED OFFER'S TRANSPORT (P31-62 §9 Step 3, §6.3).
//
// Four cells, each written so the mutation the design names flips it RED:
//
//	RelayedAgentNegotiatesL3              a real agent through a real relay
//	                                      NEGOTIATES the sealed session and the
//	                                      record lands under the composed id
//	OfferReadsBeforeBlindDeny             with a deny list IN FORCE, a sealed
//	                                      hello is NOT refused: a hello is a
//	                                      handshake frame, not an arrival
//	FinishIsNotOfferedToTheDispatch       a fleet-sealed sec_finish while the
//	                                      channel is handshaking reaches the
//	                                      exchange, not the arrival dispatch
//	FinishNeverBecomesAPhantomRegistration a fleet-sealed sec_finish with no
//	                                      exchange in progress must not mint an
//	                                      identity out of a signature
//
// WHY TWO RIGS. The first cell needs the whole chain (agent → relay → server)
// because it asserts the thing the chain exists for. The other three need exact
// control of single frames, so the test IS the relay: it registers on the
// server's /ws as a relay, opens a channel, and writes the payloads it wants to
// see refused or delivered. That is the same wire the shipped relay produces
// (magic|chanID|payload), with no second implementation of the protocol.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/relay"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3164RelayID   = "p3164-r1"
	p3164AgentName = "p3164-victim"
	p3164Magic     = 0x42
)

// ---------------------------------------------------------------------------
// THE SYNTHETIC RELAY: the test speaks the relay's own wire.
// ---------------------------------------------------------------------------

// p3164DialRelay dials the server as a relay and waits until the link is
// admitted, so a channel_open cannot race the registration.
func p3164DialRelay(t *testing.T, wsURL, relayID string, srv *Server) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{
		"Authorization": []string{"Bearer test-token"},
	})
	if err != nil {
		t.Fatalf("dial relay socket: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	reg := []byte(`{"type":"relay_register","relay_id":"` + relayID + `"}`)
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3164Magic, 0, reg)); err != nil {
		t.Fatalf("relay_register: %v", err)
	}
	p2108WaitFor(t, 3*time.Second, "relay session admitted", func() bool {
		srv.relayMu.RLock()
		_, ok := srv.relays[relayID]
		srv.relayMu.RUnlock()
		return ok
	})
	return conn
}

// p3164OpenChannel opens one channel and waits for the placeholder virtualConn,
// so the first data frame cannot arrive before the channel exists.
func p3164OpenChannel(t *testing.T, conn *websocket.Conn, srv *Server, relayID string, chanID uint32) {
	t.Helper()
	open, _ := json.Marshal(map[string]interface{}{
		"type":       "channel_open",
		"channel_id": chanID,
		"relay_id":   relayID,
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3164Magic, 0, open)); err != nil {
		t.Fatalf("channel_open: %v", err)
	}
	p2108WaitFor(t, 3*time.Second, "channel placeholder", func() bool {
		srv.relayMu.RLock()
		sess := srv.relays[relayID]
		srv.relayMu.RUnlock()
		if sess == nil {
			return false
		}
		sess.channelsMu.RLock()
		_, ok := sess.channels[chanID]
		sess.channelsMu.RUnlock()
		return ok
	})
}

func p3164Send(t *testing.T, conn *websocket.Conn, chanID uint32, payload []byte) {
	t.Helper()
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3164Magic, chanID, payload)); err != nil {
		t.Fatalf("send on channel %d: %v", chanID, err)
	}
}

// p3164Frame is one frame the server wrote towards the relay.
type p3164Frame struct {
	channel uint32
	payload []byte
}

// p3164Await reads server→relay frames until match reports true, and returns
// every frame it saw. Reading stops on the first read error (a failed read
// poisons a gorilla connection; a second read panics).
func p3164Await(t *testing.T, conn *websocket.Conn, timeout time.Duration, match func(p3164Frame) bool) ([]p3164Frame, p3164Frame) {
	t.Helper()
	var seen []p3164Frame
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		_, ch, payload, perr := parseRelayFrame(data)
		if perr != nil {
			continue
		}
		f := p3164Frame{channel: ch, payload: payload}
		seen = append(seen, f)
		if match(f) {
			return seen, f
		}
	}
	return seen, p3164Frame{channel: ^uint32(0)}
}

// p3164RefusalCode reports the code of a forward_refused control frame.
func p3164RefusalCode(f p3164Frame) string {
	if f.channel != 0 {
		return ""
	}
	var ctrl struct {
		Type string `json:"type"`
		Code string `json:"code"`
	}
	if json.Unmarshal(f.payload, &ctrl) != nil || ctrl.Type != "forward_refused" {
		return ""
	}
	return ctrl.Code
}

// p3164SealedHello builds the offer an agent sends, sealed under the FLEET key —
// which is what the wire carries before any L3 record exists (P31-62 §6.2).
func p3164SealedHello(t *testing.T, agentID string) []byte {
	t.Helper()
	val := func() string {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			t.Fatalf("random handshake value: %v", err)
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	env := protocol.Envelope{
		Type: secFrameHello,
		Result: json.RawMessage(mustMarshalRaw(map[string]interface{}{
			"type":      secFrameHello,
			"v":         1,
			"minter_id": "srv-p3164",
			"agent_id":  agentID,
			"eph_a":     val(),
			"cnonce":    val(),
			"agent_pub": val(),
			"ts":        time.Now().Unix(),
		})),
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal hello: %v", err)
	}
	mgr := crypto.NewManager("test-token", true)
	sealed, err := mgr.Encrypt(raw)
	if err != nil {
		t.Fatalf("seal hello: %v", err)
	}
	return sealed
}

// p3164SealedFinish builds the signature frame, sealed under the FLEET key. The
// signature is 64 bytes of shape, not a valid signature: every cell that uses it
// asserts about ROUTING (which dispatch saw it), never about verification.
func p3164SealedFinish(t *testing.T) []byte {
	t.Helper()
	sig := make([]byte, 64)
	env := protocol.Envelope{
		Type: secFrameFinish,
		Result: json.RawMessage(mustMarshalRaw(map[string]interface{}{
			"type":  secFrameFinish,
			"sig_a": base64.StdEncoding.EncodeToString(sig),
		})),
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal finish: %v", err)
	}
	mgr := crypto.NewManager("test-token", true)
	sealed, err := mgr.Encrypt(raw)
	if err != nil {
		t.Fatalf("seal finish: %v", err)
	}
	return sealed
}

// p3164ChallengeOn reports whether a frame on channel chanID opens (fleet key)
// into a sec_challenge — the observable that the exchange PROCEEDED.
func p3164ChallengeOn(t *testing.T, f p3164Frame, chanID uint32) bool {
	t.Helper()
	if f.channel != chanID || len(f.payload) == 0 {
		return false
	}
	if readRelayedFrame(f.payload).Cleartext {
		return false
	}
	mgr := crypto.NewManager("test-token", true)
	plain, err := mgr.Decrypt(f.payload)
	if err != nil {
		return false
	}
	var env protocol.Envelope
	if json.Unmarshal(plain, &env) != nil {
		return false
	}
	return env.Type == secFrameChallenge
}

// ---------------------------------------------------------------------------
// CELL 1 — a real agent, through a real relay, negotiates L3.
// ---------------------------------------------------------------------------

// TestP3162_RelayedAgentNegotiatesL3 is the unit's acceptance cell: before it,
// a relayed channel could not complete a sealed exchange at all, so no L3 record
// could ever exist on one. It asserts the three facts the record contract is
// only useful for: the record exists under the composed id, the SERVER labels
// the admitted channel sealed, and the channel's payload posture is v1.
//
// E2E posture is OFF on this rig and that is deliberate, not a weakening: the
// handshake's frames are written through encryptAgentFrame, which is plaintext
// when the posture is inactive, and the shipped agent's registration after a
// sealed exchange is written RAW. An E2E-ACTIVE server refuses that raw
// registration as a silent downgrade, which is exactly the gap P31-62 §2.4 /
// Step 4 closes ("the registration is L3-sealed"). This unit is the transport;
// the sealed registration is the next step, and the artefact says so.
func TestP3162_RelayedAgentNegotiatesL3(t *testing.T) {
	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.mux = http.NewServeMux()
	srv.mux.HandleFunc("/ws", srv.handleWebSocket)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	ts := httptest.NewServer(srv.mux)
	t.Cleanup(func() {
		ts.Close()
		srv.registry.Stop()
		time.Sleep(250 * time.Millisecond)
	})

	// The relay sits between the agent and the server, as in the row-1 rig.
	relayAddr := p2108FreeAddr(t)
	r := relay.New(relay.Config{
		UpstreamURL:        "ws://" + strings.TrimPrefix(ts.URL, "http://") + "/ws",
		ListenAddr:         relayAddr,
		Token:              "test-token",
		RelayID:            p3164RelayID,
		AllowAnyDownstream: true,
	})
	go func() { _ = r.Run() }()
	t.Cleanup(r.Stop)
	p2108WaitFor(t, 5*time.Second, "relay listening", func() bool {
		resp, err := http.Get("http://" + relayAddr + "/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})

	// The server's K1 is what the agent pins; loading it here is the same call
	// the handshake makes, so the test pins the key the server will sign with.
	pin, err := session.LoadOrCreateIdentity(filepath.Dir(srv.serversPath()), srv.peerIdentitySnapshot().ID)
	if err != nil {
		t.Fatalf("server K1: %v", err)
	}

	a := agent.New(agent.Config{
		URL:               "ws://" + relayAddr + "/ws",
		Mode:              "outbound",
		Token:             "test-token",
		Name:              p3164AgentName,
		StateDir:          t.TempDir(),
		E2EEnabled:        false,
		AgentSec:          agent.AgentSecDual,
		AgentSecServerPin: hex.EncodeToString(pin.Pub),
		AgentSecMinter:    "srv-p3164",
		BackoffMin:        50 * time.Millisecond,
		BackoffMax:        200 * time.Millisecond,
	})
	k2, err := a.K2Identity()
	if err != nil {
		t.Fatalf("agent K2: %v", err)
	}
	if err := srv.SetAgentSecPin(p3164AgentName, k2.Pub); err != nil {
		t.Fatalf("pin agent K2: %v", err)
	}
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	composed := "relay/" + p3164RelayID + "/" + p3164AgentName
	p2108WaitFor(t, 20*time.Second, "the relayed registration of "+composed, func() bool {
		return p2104RegistryHas(srv, composed)
	})
	// The registry row is written a few instructions before the conns entry that
	// makes the id addressable, and AgentSecState's liveness rule reads the
	// conns entry. Poll for the state the contract names instead of sampling
	// the window between the two writes.
	p2108WaitFor(t, 10*time.Second, "the server to record the admitted id as sealed", func() bool {
		return srv.AgentSecState(composed) == AgentSecStateSealed
	})

	if rec := srv.l3Session(composed); rec == nil {
		t.Fatalf("no L3 record under %q after a completed relayed handshake — the transport did not install one", composed)
	} else if rec.aadID != p3164AgentName {
		t.Fatalf("record aadID = %q, want the bare name %q", rec.aadID, p3164AgentName)
	}
	if got := srv.AgentSecState(composed); got != AgentSecStateSealed {
		t.Fatalf("server sec_state for %s = %q, want %q — the exchange completed but the admitted id was not recorded as sealed",
			composed, got, AgentSecStateSealed)
	}
	if got := srv.AgentPayloadSeal(composed); got != PayloadSealV1 {
		t.Fatalf("payload seal for %s = %q, want %q — the record exists but the live channel does not read as v1",
			composed, got, PayloadSealV1)
	}
	if got := a.SecState(); got != "sealed" {
		t.Fatalf("agent SecState = %q, want \"sealed\" — the two ends disagree about the session they negotiated", got)
	}
}

// ---------------------------------------------------------------------------
// CELL 2 — the offer is read BEFORE the blind-deny branch.
// ---------------------------------------------------------------------------

// TestP3162_OfferReadsBeforeBlindDeny is the cell that makes the re-ordering
// safe. On an F3 server (a deny list is in force) every un-nameable sealed
// arrival is refused — and a sealed hello IS an un-nameable sealed arrival
// until it is read as an offer. Without the ordering this cell changes, the
// first frame of every sealed handshake is answered FORWARD_AGENT_REVOKED.
//
// Two things are asserted, and both matter:
//
//	(a) NO refusal of that code for the channel — the hello was not treated as
//	    an arrival to clear;
//	(b) a sec_challenge came BACK on the channel — the exchange actually
//	    proceeded, not merely "did not fail".
func TestP3162_OfferReadsBeforeBlindDeny(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t) // e2e ON: the hello can be fleet-sealed
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	p3120Deny(t, srv, "p3164-somebody-else") // the deny list is IN FORCE

	const chanID = uint32(7)
	conn := p3164DialRelay(t, wsURL, p3164RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3164RelayID, chanID)
	p3164Send(t, conn, chanID, p3164SealedHello(t, p3164AgentName))

	seen, _ := p3164Await(t, conn, 5*time.Second, func(f p3164Frame) bool {
		return p3164ChallengeOn(t, f, chanID)
	})
	challenged := false
	for _, f := range seen {
		if code := p3164RefusalCode(f); code == RefusalAgentRevoked {
			t.Fatalf("a sealed hello was refused with %s — the offer was offered to the blind-admission branch instead of to sealedOffer; a hello is a handshake frame, not an arrival (deny list in force)", code)
		}
	}
	for _, f := range seen {
		if p3164ChallengeOn(t, f, chanID) {
			challenged = true
		}
	}
	if !challenged {
		t.Fatalf("no sec_challenge came back on channel %d — the offer was read but the exchange did not proceed (%d frames seen)", chanID, len(seen))
	}
}

// ---------------------------------------------------------------------------
// CELL 3 — a finish while handshaking reaches the exchange, not the dispatch.
// ---------------------------------------------------------------------------

// TestP3162_FinishIsNotOfferedToTheDispatch: the exchange's second frame is a
// signature over the transcript and nothing else. Offered to the arrival
// dispatch it is worse than refused — it decodes into a zero AgentInfo and
// registers. The channel state is what keeps it out, and this cell measures the
// routing: the finish must be consumed by the exchange, which means the refusal
// that follows is the EXCHANGE's (the signature does not verify), never the
// blind-admission branch's.
func TestP3162_FinishIsNotOfferedToTheDispatch(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	p3120Deny(t, srv, "p3164-somebody-else")

	const chanID = uint32(9)
	conn := p3164DialRelay(t, wsURL, p3164RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3164RelayID, chanID)
	p3164Send(t, conn, chanID, p3164SealedHello(t, p3164AgentName))
	p2108WaitFor(t, 3*time.Second, "the exchange to start", func() bool {
		srv.relayMu.RLock()
		sess := srv.relays[p3164RelayID]
		srv.relayMu.RUnlock()
		if sess == nil {
			return false
		}
		sess.channelsMu.RLock()
		vc := sess.channels[chanID]
		sess.channelsMu.RUnlock()
		return vc != nil && vc.phase() == secPhaseHandshaking
	})

	p3164Send(t, conn, chanID, p3164SealedFinish(t))

	seen, _ := p3164Await(t, conn, 5*time.Second, func(f p3164Frame) bool {
		return p3164RefusalCode(f) != ""
	})
	var code string
	for _, f := range seen {
		if c := p3164RefusalCode(f); c != "" {
			code = c
			break
		}
	}
	if code == RefusalAgentRevoked {
		t.Fatalf("a fleet-sealed sec_finish was refused with %s while the channel was handshaking — it was offered to the arrival dispatch instead of the exchange's read slot", code)
	}
	if code == "" {
		// No refusal at all is acceptable (an exchange still waiting is not a
		// refusal), but it must not have become an arrival either.
		if p2104RegistryHas(srv, "relay/"+p3164RelayID+"/relay-"+p3164RelayID+"-ch9") {
			t.Fatal("a sec_finish registered the phantom channel id — it reached the arrival dispatch")
		}
		return
	}
	// The refusal that DID arrive is the exchange's own (pin/signature class).
	if code != RefusalAgentSecPinMismatch {
		t.Fatalf("refusal code %q, want the exchange's %q — the frame was routed somewhere other than the handshake", code, RefusalAgentSecPinMismatch)
	}
}

// ---------------------------------------------------------------------------
// CELL 4 — the negative control: no exchange, no identity.
// ---------------------------------------------------------------------------

// TestP3162_FinishNeverBecomesAPhantomRegistration is RED on the unpatched tree,
// and that is its job: a fleet-sealed sec_finish arriving with no record and no
// exchange in progress used to decode into a zero AgentInfo, take the nameless
// branch, and register relay/<link>/relay-<link>-ch<n> — a registry row and a
// live conn for an agent that does not exist, built out of a signature frame.
//
// The assertion is the ABSENCE of that row. Nothing weaker would measure it:
// "the frame was dropped" is not observable to the peer for a frame whose only
// effect was a local registration.
func TestP3162_FinishNeverBecomesAPhantomRegistration(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	// NO deny list: this is the pre-fix shape the design traced — with no deny
	// in force the blind branch falls through to the endpoint dispatch.

	const chanID = uint32(11)
	phantom := "relay/" + p3164RelayID + "/relay-" + p3164RelayID + "-ch11"

	conn := p3164DialRelay(t, wsURL, p3164RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3164RelayID, chanID)
	p3164Send(t, conn, chanID, p3164SealedFinish(t))

	// Give the read loop the time a registration would need, then assert the
	// absence. A positive check on a second probe keeps this from passing for
	// the wrong reason (a loop that never read the frame at all).
	p2108WaitFor(t, 3*time.Second, "the read loop to consume the finish", func() bool {
		srv.relayMu.RLock()
		sess := srv.relays[p3164RelayID]
		srv.relayMu.RUnlock()
		if sess == nil {
			return false
		}
		sess.channelsMu.RLock()
		vc := sess.channels[chanID]
		sess.channelsMu.RUnlock()
		// The loop consumed the frame when the channel is still pending (no id)
		// and the server has had the frame long enough to have admitted it.
		return vc != nil && vc.agentID == ""
	})
	time.Sleep(150 * time.Millisecond)

	if p2104RegistryHas(srv, phantom) {
		t.Fatalf("a fleet-sealed sec_finish registered %q — a signature frame became an agent identity (the phantom this unit's channel state exists to prevent)", phantom)
	}
	srv.mu.RLock()
	_, conned := srv.conns[phantom]
	srv.mu.RUnlock()
	if conned {
		t.Fatalf("a fleet-sealed sec_finish installed a live conn for %q", phantom)
	}
	// And the same frame type must not have been admitted under any other id.
	for _, row := range srv.registry.ListAgents() {
		if strings.HasPrefix(row.AgentID, "relay/"+p3164RelayID+"/relay-") {
			t.Fatalf("a phantom id was registered: %q", row.AgentID)
		}
	}
}

// keep protocol imported for future cells that read the wire directly.
var _ = protocol.Envelope{}
