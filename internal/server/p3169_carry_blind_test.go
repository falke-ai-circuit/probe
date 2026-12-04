package server

// P31-69 — THE CARRY BRANCH IS BLIND, INCLUDING WHEN THE HOP NEGOTIATES.
//
// P31-68 measured this as B1 at 07353e4: the sealed-handshake dispatch ran
// BEFORE anything asked whether this hop carries the channel, so a hop
// configured `--agent-sec=dual` answered a sec_hello on a channel its policy
// says it forwards, completed the exchange, and installed an L3 record —
// i.e. it ended up holding the payload keys of a channel it carries.
//
// The disposition is the operator's declaration of this hop's role and it is
// knowable from server-side facts alone (link id + channel number), so it must
// be decided before any payload is read. These cells are written so the
// reordering is measured, not asserted:
//
//	TestP3169_DualCarrierHoldsNoChannelKeys  RED at 07353e4 (the carrier both
//	                                         completes the exchange and opens
//	                                         a peer-sealed frame), green after
//	TestP3169_EndpointStillNegotiates        the ENDPOINT path is unchanged:
//	                                         the exchange completes and its
//	                                         record opens the peer's frame
//
// The rig is the synthetic relay P31-64 already ships (p3164DialRelay /
// p3164OpenChannel / p3164Send speak the relay's own wire), the P31-67
// E2E-active server (p2312StartWSServer), and the peer's derivation is
// session.DeriveRoleKeys exactly as agent_sec.go derives it. No second
// implementation of the protocol, no second cipher.

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3169RelayID = "p3169-c1"
	p3169Bare    = "p3169-carried"
	p3169Minter  = "srv-p3169"
	p3169ChanID  = uint32(31)
)

// p3169Peer is the agent side of the exchange: the K2 that signs, the
// ephemeral and the client nonce the hello carries.
type p3169Peer struct {
	ident  session.Identity
	eph    *ecdh.PrivateKey
	cnonce []byte
}

func p3169NewPeer(t *testing.T) *p3169Peer {
	t.Helper()
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ident, err := session.NewIdentity(p3169Bare, seed)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("peer ephemeral: %v", err)
	}
	cnonce := make([]byte, 32)
	if _, err := rand.Read(cnonce); err != nil {
		t.Fatalf("peer nonce: %v", err)
	}
	return &p3169Peer{ident: ident, eph: key, cnonce: cnonce}
}

// p3169FleetSeal seals one envelope under the fleet key — the key every
// handshake frame crosses a hop under (P31-62 §6.2).
func p3169FleetSeal(t *testing.T, env protocol.Envelope) []byte {
	t.Helper()
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	sealed, err := crypto.NewManager(p3151Token, true).Encrypt(raw)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	return sealed
}

// p3169SealedHello is the offer an agent sends on a relayed channel.
func p3169SealedHello(t *testing.T, peer *p3169Peer, agentID string) []byte {
	t.Helper()
	return p3169FleetSeal(t, protocol.Envelope{
		Type: secFrameHello,
		Result: json.RawMessage(mustMarshalRaw(map[string]interface{}{
			"type":      secFrameHello,
			"v":         1,
			"minter_id": p3169Minter,
			"agent_id":  agentID,
			"eph_a":     base64.StdEncoding.EncodeToString(peer.eph.PublicKey().Bytes()),
			"cnonce":    base64.StdEncoding.EncodeToString(peer.cnonce),
			"agent_pub": base64.StdEncoding.EncodeToString(peer.ident.Pub),
			"ts":        time.Now().Unix(),
		})),
	})
}

// p3169DecodeFleet opens one server→relay channel frame with the fleet key.
func p3169DecodeFleet(t *testing.T, payload []byte) protocol.Envelope {
	t.Helper()
	plain, err := crypto.NewManager(p3151Token, true).Decrypt(payload)
	if err != nil {
		t.Fatalf("open a handshake frame the hop wrote: %v", err)
	}
	var env protocol.Envelope
	if err := json.Unmarshal(plain, &env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	return env
}

// p3169NextChannelFrame reads server→relay frames until one arrives on
// chanID, or the deadline passes. ok=false is the honest "nothing was
// written on this channel" answer; the caller decides what that means.
func p3169NextChannelFrame(t *testing.T, conn *websocket.Conn, chanID uint32, d time.Duration) ([]byte, bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	_ = conn.SetReadDeadline(deadline)
	for time.Now().Before(deadline) {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return nil, false
		}
		_, ch, payload, perr := parseRelayFrame(data)
		if perr != nil || ch != chanID {
			continue
		}
		return payload, true
	}
	return nil, false
}

// p3169FinishHandshake signs T with K2, sends the finish, and derives the L3
// role keys the way both shipped ends derive them.
//
// agentID is a parameter because T binds the name the peer composed its hello
// with (sec_hello.agent_id), and the server builds T from that same value: a
// caller whose peer is not p3169Bare would otherwise sign a transcript for a
// different agent and be refused at the signature. P31-69's two call sites pass
// p3169Bare, exactly what this helper hardcoded before P31-70.
func p3169FinishHandshake(t *testing.T, conn *websocket.Conn, peer *p3169Peer, agentID string, chanID uint32, challenge protocol.Envelope) *session.L3RoleKeys {
	t.Helper()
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
		MinterID: p3169Minter,
		AgentID:  agentID,
		ServerID: ch.ServerID,
		EphA:     peer.eph.PublicKey().Bytes(),
		EphS:     ephS,
		CNonce:   peer.cnonce,
		SNonce:   snonce,
	})
	if err != nil {
		t.Fatalf("peer transcript: %v", err)
	}
	sig, err := peer.ident.Sign(transcript)
	if err != nil {
		t.Fatalf("sign transcript: %v", err)
	}
	p3164Send(t, conn, chanID, p3169FleetSeal(t, protocol.Envelope{
		Type: secFrameFinish,
		Result: json.RawMessage(mustMarshalRaw(map[string]interface{}{
			"type":  secFrameFinish,
			"sig_a": base64.StdEncoding.EncodeToString(sig),
		})),
	}))

	serverPub, err := ecdh.X25519().NewPublicKey(ephS)
	if err != nil {
		t.Fatalf("eph_s is not an X25519 key: %v", err)
	}
	shared, err := peer.eph.ECDH(serverPub)
	if err != nil {
		t.Fatalf("peer ECDH: %v", err)
	}
	keys, err := session.DeriveRoleKeys(session.DefaultKDF(), shared,
		append(append([]byte{}, peer.cnonce...), snonce...), transcript)
	if err != nil {
		t.Fatalf("derive role keys: %v", err)
	}
	return keys
}

// ---------------------------------------------------------------------------
// CELL 1 — the carrier holds nothing. RED at 07353e4.
// ---------------------------------------------------------------------------

func TestP3169_DualCarrierHoldsNoChannelKeys(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t) // E2E active: handshake frames are sealed
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	// THE OPERATOR'S DECLARATION: this hop CARRIES the channel.
	srv.SetForwardDefaultAll(true)
	srv.SetForwarderID("p3169-carrier")

	peer := p3169NewPeer(t)
	// A pinned K2 for the carried name: the enrolment an armed fleet has, and
	// the condition under which P31-68 arm B measured the carrier taking keys.
	if err := srv.SetAgentSecPin(p3169Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3169Bare, err)
	}

	var mu sync.Mutex
	var carriedID string
	var carriedBytes []byte
	forwardArrivalFn = func(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error) {
		mu.Lock()
		carriedID = agentID
		carriedBytes = append([]byte(nil), first...)
		mu.Unlock()
		return &ForwardedLink{Agent: agentID, Via: "p3169-uplink"}, nil
	}
	defer func() { forwardArrivalFn = nil }()

	conn := p3164DialRelay(t, wsURL, p3169RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3169RelayID, p3169ChanID)

	hello := p3169SealedHello(t, peer, p3169Bare)
	p3164Send(t, conn, p3169ChanID, hello)

	var failures []string
	var keys *session.L3RoleKeys
	sealedSeen := false
	challengeSeen := false
	if frame, ok := p3169NextChannelFrame(t, conn, p3169ChanID, 2*time.Second); ok {
		env := p3169DecodeFleet(t, frame)
		if env.Type != secFrameChallenge {
			failures = append(failures, fmt.Sprintf("the carrier answered the hello with %q (a hop that carries must not answer at all)", env.Type))
		} else {
			challengeSeen = true
			keys = p3169FinishHandshake(t, conn, peer, p3169Bare, p3169ChanID, env)
			if next, ok := p3169NextChannelFrame(t, conn, p3169ChanID, 2*time.Second); ok {
				if e := p3169DecodeFleet(t, next); e.Type == secFrameSealed {
					sealedSeen = true
				}
			}
		}
	}

	// The carry branch's own evidence: forwardArrival must have been handed the
	// channel principal and the hello's exact bytes.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		id := carriedID
		mu.Unlock()
		if id != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	id := carriedID
	got := append([]byte(nil), carriedBytes...)
	mu.Unlock()

	composed := relayedL3ID(p3169RelayID, p3169Bare)
	if rec := srv.l3Session(composed); rec != nil {
		failures = append(failures, fmt.Sprintf(
			"the CARRIER holds an L3 record for %q (aad=%q chan=%d kdf=%s) — this hop carries the channel and must hold no key for it",
			composed, rec.aadID, rec.channelID, rec.kdfName))
	}
	if sealedSeen {
		failures = append(failures, "the carrier wrote sec_sealed on a channel it carries — the exchange ran to its terminus on this hop")
	}
	if keys != nil {
		peerFrame, err := session.SealL3(keys.AgentKey(), p3169Bare, 0, 1,
			session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3169Bare))
		if err != nil {
			t.Fatalf("seal a peer frame: %v", err)
		}
		_, _, derr := srv.decryptAgentPayloadL3(composed, peerFrame)
		if derr == nil {
			failures = append(failures, fmt.Sprintf(
				"the CARRIER OPENED a peer-sealed frame for %q — the keys it derived from this exchange are the agent's payload keys", composed))
		}
	}
	wantID := blindChannelPrincipal(p3169RelayID, p3169ChanID)
	if id != wantID {
		failures = append(failures, fmt.Sprintf(
			"the channel was not carried: forwardArrival saw id %q, want the channel principal %q (challenge=%v sealed=%v)",
			id, wantID, challengeSeen, sealedSeen))
	}
	if id != "" && !bytes.Equal(got, hello) {
		failures = append(failures, fmt.Sprintf("the carried frame is not byte-identical to the hello (%d vs %d bytes)", len(got), len(hello)))
	}

	if len(failures) > 0 {
		for _, f := range failures {
			t.Errorf("P31-68 B1: %s", f)
		}
		if rec := srv.l3Session(composed); rec != nil {
			t.Fatalf("carrier held keys: record %q aad=%q chan=%d kdf=%s (challenge=%v sealed=%v carried=%q)",
				composed, rec.aadID, rec.channelID, rec.kdfName, challengeSeen, sealedSeen, id)
		}
		t.Fatalf("carrier took part in the handshake on a channel it carries (challenge=%v sealed=%v carried=%q)",
			challengeSeen, sealedSeen, id)
	}
	t.Logf("carried %q blind as %s: no L3 record, no challenge written, hello forwarded verbatim (%d bytes)",
		p3169Bare, id, len(got))
}

// ---------------------------------------------------------------------------
// CELL 2 — the ENDPOINT path is unchanged.
// ---------------------------------------------------------------------------

// TestP3169_EndpointStillNegotiates drives the SAME rig with the hop's policy
// left at its default (local): the channel is an endpoint this server
// terminates, so the exchange must run to completion, install the record under
// the composed id, and that record must open the peer's own frame. Every
// P31-64/65/66/67 cell depends on this path, so it is measured here rather than
// assumed from the reordering.
func TestP3169_EndpointStillNegotiates(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	// NO forward-all: forwardPolicyFor(principal) is `local` — ENDPOINT.

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3169Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3169Bare, err)
	}

	conn := p3164DialRelay(t, wsURL, p3169RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3169RelayID, p3169ChanID)
	p3164Send(t, conn, p3169ChanID, p3169SealedHello(t, peer, p3169Bare))

	frame, ok := p3169NextChannelFrame(t, conn, p3169ChanID, 5*time.Second)
	if !ok {
		t.Fatal("the endpoint wrote no sec_challenge — a sealed handshake on an ENDPOINT channel must still negotiate")
	}
	challenge := p3169DecodeFleet(t, frame)
	if challenge.Type != secFrameChallenge {
		t.Fatalf("endpoint answered %q, want sec_challenge", challenge.Type)
	}
	keys := p3169FinishHandshake(t, conn, peer, p3169Bare, p3169ChanID, challenge)

	sealedFrame, ok := p3169NextChannelFrame(t, conn, p3169ChanID, 5*time.Second)
	if !ok {
		t.Fatal("the endpoint wrote no sec_sealed — the exchange did not complete")
	}
	if env := p3169DecodeFleet(t, sealedFrame); env.Type != secFrameSealed {
		t.Fatalf("endpoint's terminal frame is %q, want sec_sealed", env.Type)
	}

	composed := relayedL3ID(p3169RelayID, p3169Bare)
	rec := srv.l3Session(composed)
	if rec == nil {
		t.Fatal("the endpoint installed no L3 record for " + composed)
	}
	if rec.aadID != p3169Bare {
		t.Fatalf("record aadID = %q, want the bare name %q", rec.aadID, p3169Bare)
	}
	peerFrame, err := session.SealL3(keys.AgentKey(), p3169Bare, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3169Bare))
	if err != nil {
		t.Fatalf("seal a peer frame: %v", err)
	}
	plain, _, derr := srv.decryptAgentPayloadL3(composed, peerFrame)
	if derr != nil {
		t.Fatalf("the endpoint could not open the peer's own frame: %v", derr)
	}
	t.Logf("endpoint negotiated and installed %q: peer frame opened (%d plaintext bytes)", composed, len(plain))
}
