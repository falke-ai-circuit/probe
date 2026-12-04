package server

// P31-74 — ONE QUESTION, ONE ANSWER: THE CARRY DISPOSITION IS A PROPERTY OF THE
// CHANNEL, DECIDED ONCE AND READ BY EVERY LATER SITE (P31-68 B1, canary gate).
//
// P31-69 moved the carry question ahead of the handshake dispatch, but it asked
// the question under a key the registration path never asks under:
//
//	relay_blind.go:143  forwardPolicyFor(blindChannelPrincipal(link, ch)) = relay/<link>/ch<n>
//	relay_ws.go:1018    forwardPolicyFor(agentID)                        = relay/<link>/<name>
//
// Two keys, one operator declaration, two answers. An operator's documented
// per-agent row (POST /forward-policy by NAME) made a hop negotiate the sealed
// handshake — the principal is not the name, so it fell to the default `local`
// — and then, at registration, resolve the trailing name to `relay_all` and
// install a sink. The carrier ended up holding the payload keys of a channel it
// carries. That is measured at f5662a8; the cell below is written to be RED
// there and green after the unification.
//
// WHAT THE FIX IS. The disposition is recorded on the channel the first time it
// can be resolved, from the STRONGEST key the hop can prove at that moment (the
// composed id as soon as a name is available, the channel principal only while
// no name exists), and from then on every site — the handshake guard, the carry
// branch, the endpoint open and the registration forward branch — reads the
// record instead of re-deriving an answer from its own key. The hello is the
// frame that both supplies the name and would start the exchange, so the guard
// reads the record AFTER the name is resolved: the exchange can no longer start
// under an answer a later site contradicts.
//
// WHY THE SHIPPED CELL MISSED IT: p3169_carry_blind_test.go:226 uses
// SetForwardDefaultAll(true) — the one configuration where both keys agree,
// because the default answers `relay_all` for anything the map does not name.
// These cells drive the PER-AGENT posture instead.
//
//	TestP3174_PerAgentCarryIsBlind        RED at f5662a8: a per-agent relay_all
//	                                      row must not negotiate, must hold no
//	                                      L3 record, and must hand the hello to
//	                                      forwardArrival verbatim.
//	TestP3174_PerAgentEndpointStillNegotiates  THE CONTROL: the same machinery
//	                                      with policy `local` must still
//	                                      negotiate, install the record and open
//	                                      the peer's frame.
//	TestP3174_DefaultCarryStillBlind      the P31-68 arm B property survives: the
//	                                      default carry posture writes no
//	                                      sec_challenge and installs no record.
//
// The rig is P31-64's synthetic relay and P31-69's peer derivation; no second
// implementation of the protocol.

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
)

const (
	p3174RelayID = "p3174-r1"
	p3174Bare    = "p3174-carried"
	p3174ChanID  = uint32(74)
)

// p3174CarrierSeam pins forwardArrival and records what it was handed. Returns
// the read accessor and clears the seam on cleanup.
func p3174CarrierSeam(t *testing.T) func() (string, []byte) {
	t.Helper()
	var mu sync.Mutex
	var id string
	var first []byte
	forwardArrivalFn = func(agentID string, chain Chain, deliver func([]byte), b []byte) (*ForwardedLink, error) {
		mu.Lock()
		id = agentID
		first = append([]byte(nil), b...)
		mu.Unlock()
		return &ForwardedLink{Agent: agentID, Via: "p3174-uplink"}, nil
	}
	t.Cleanup(func() { forwardArrivalFn = nil })
	return func() (string, []byte) {
		mu.Lock()
		defer mu.Unlock()
		return id, append([]byte(nil), first...)
	}
}

// p3174AwaitCarry waits for forwardArrival to be called, or reports that it was
// not. The bool is the honest "the channel was not carried" answer.
func p3174AwaitCarry(get func() (string, []byte), d time.Duration) (string, []byte, bool) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if id, first := get(); id != "" {
			return id, first, true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return "", nil, false
}

// ---------------------------------------------------------------------------
// CELL 1 — the canary: a PER-AGENT relay_all row must make the hop blind.
// RED at f5662a8.
// ---------------------------------------------------------------------------

func TestP3174_PerAgentCarryIsBlind(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	// THE OPERATOR'S DOCUMENTED ACT: a per-agent row, by NAME. Not
	// SetForwardDefaultAll — that is the posture where both keys already agree.
	if err := srv.SetForwardPolicy(p3174Bare, PolicyRelayAll); err != nil {
		t.Fatalf("SetForwardPolicy(%q, relay_all): %v", p3174Bare, err)
	}
	srv.SetForwarderID("p3174-carrier")
	if got := srv.forwardPolicyFor(blindChannelPrincipal(p3174RelayID, p3174ChanID)); got == PolicyRelayAll {
		t.Fatalf("FIXTURE: the channel principal already answers relay_all (%q) — this cell would not prove the key split", got)
	}

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3174Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3174Bare, err)
	}
	get := p3174CarrierSeam(t)

	conn := p3164DialRelay(t, wsURL, p3174RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3174RelayID, p3174ChanID)

	hello := p3169SealedHello(t, peer, p3174Bare)
	p3164Send(t, conn, p3174ChanID, hello)

	// Did this hop answer the offer? A carrier must not.
	answer := ""
	if frame, ok := p3169NextChannelFrame(t, conn, p3174ChanID, 1500*time.Millisecond); ok {
		answer = p3169DecodeFleet(t, frame).Type
	}

	id, got, carried := p3174AwaitCarry(get, 4*time.Second)

	composed := relayedL3ID(p3174RelayID, p3174Bare)
	var failures []string
	if rec := srv.l3Session(composed); rec != nil {
		failures = append(failures, "the CARRIER holds an L3 record for "+composed+
			" — this hop carries the channel and must hold no key for it")
	}
	if answer != "" {
		failures = append(failures, "the carrier answered the hello with "+answer+
			" — a per-agent relay_all row on the NAME did not reach the disposition, so the exchange ran on a channel this hop carries")
	}
	if !carried {
		failures = append(failures, "the channel was not carried: forwardArrival was never called (answered="+answer+")")
	} else {
		want := blindChannelPrincipal(p3174RelayID, p3174ChanID)
		if id != want {
			failures = append(failures, "forwardArrival saw id "+id+", want the channel principal "+want)
		}
		if !bytes.Equal(got, hello) {
			failures = append(failures, "the carried frame is not byte-identical to the hello")
		}
	}
	if len(failures) > 0 {
		for _, f := range failures {
			t.Errorf("P31-68 B1 (P31-74): %s", f)
		}
		if rec := srv.l3Session(composed); rec != nil {
			t.Fatalf("carrier held keys: record %q aad=%q chan=%d kdf=%s (answered=%q carried=%v)",
				composed, rec.aadID, rec.channelID, rec.kdfName, answer, carried)
		}
		t.Fatalf("per-agent carry posture diverged from the registration path (answered=%q carried=%v id=%q)", answer, carried, id)
	}
	t.Logf("per-agent relay_all %q: carried blind as %s, no challenge, no record, hello verbatim (%d bytes)",
		p3174Bare, id, len(got))
}

// ---------------------------------------------------------------------------
// CELL 2 — THE CONTROL: the same machinery, policy local, must still negotiate.
// ---------------------------------------------------------------------------

func TestP3174_PerAgentEndpointStillNegotiates(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	// The SAME per-agent machinery as cell 1, with the opposite declaration.
	if err := srv.SetForwardPolicy(p3174Bare, PolicyLocal); err != nil {
		t.Fatalf("SetForwardPolicy(%q, local): %v", p3174Bare, err)
	}
	// A second, unrelated per-agent carry row: the endpoint answer must come
	// from THIS channel's name, not from "some row says relay_all somewhere".
	if err := srv.SetForwardPolicy("p3174-elsewhere", PolicyRelayAll); err != nil {
		t.Fatalf("SetForwardPolicy(p3174-elsewhere, relay_all): %v", err)
	}
	srv.SetForwarderID("p3174-endpoint")
	get := p3174CarrierSeam(t)

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3174Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3174Bare, err)
	}

	conn := p3164DialRelay(t, wsURL, p3174RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3174RelayID, p3174ChanID)
	p3164Send(t, conn, p3174ChanID, p3169SealedHello(t, peer, p3174Bare))

	frame, ok := p3169NextChannelFrame(t, conn, p3174ChanID, 5*time.Second)
	if !ok {
		t.Fatal("the endpoint wrote no sec_challenge — a per-agent `local` row must still negotiate")
	}
	challenge := p3169DecodeFleet(t, frame)
	if challenge.Type != secFrameChallenge {
		t.Fatalf("endpoint answered %q, want sec_challenge", challenge.Type)
	}
	keys := p3169FinishHandshake(t, conn, peer, p3174Bare, p3174ChanID, challenge)

	sealedFrame, ok := p3169NextChannelFrame(t, conn, p3174ChanID, 5*time.Second)
	if !ok {
		t.Fatal("the endpoint wrote no sec_sealed — the exchange did not complete")
	}
	if env := p3169DecodeFleet(t, sealedFrame); env.Type != secFrameSealed {
		t.Fatalf("endpoint's terminal frame is %q, want sec_sealed", env.Type)
	}

	composed := relayedL3ID(p3174RelayID, p3174Bare)
	if rec := srv.l3Session(composed); rec == nil {
		t.Fatalf("the endpoint installed no L3 record for %q — the unification refused a channel it should terminate", composed)
	}
	peerFrame, err := session.SealL3(keys.AgentKey(), p3174Bare, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3174Bare))
	if err != nil {
		t.Fatalf("seal a peer frame: %v", err)
	}
	plain, _, derr := srv.decryptAgentPayloadL3(composed, peerFrame)
	if derr != nil {
		t.Fatalf("the endpoint could not open the peer's own frame: %v", derr)
	}
	if id, _, carried := p3174AwaitCarry(get, 300*time.Millisecond); carried {
		t.Fatalf("an ENDPOINT channel was carried to forwardArrival as %q — policy `local` must terminate here", id)
	}
	t.Logf("per-agent local %q: negotiated, record installed, peer frame opened (%d bytes), not carried",
		composed, len(plain))
}

// ---------------------------------------------------------------------------
// CELL 3 — the default carry posture stays blind (P31-68 arm B / P31-23A).
// ---------------------------------------------------------------------------

func TestP3174_DefaultCarryStillBlind(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	srv.SetForwardDefaultAll(true)
	srv.SetForwarderID("p3174-default-carrier")

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3174Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3174Bare, err)
	}
	get := p3174CarrierSeam(t)

	conn := p3164DialRelay(t, wsURL, p3174RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3174RelayID, p3174ChanID)

	hello := p3169SealedHello(t, peer, p3174Bare)
	p3164Send(t, conn, p3174ChanID, hello)

	answer := ""
	if frame, ok := p3169NextChannelFrame(t, conn, p3174ChanID, 1500*time.Millisecond); ok {
		answer = p3169DecodeFleet(t, frame).Type
	}
	id, got, carried := p3174AwaitCarry(get, 4*time.Second)

	composed := relayedL3ID(p3174RelayID, p3174Bare)
	if rec := srv.l3Session(composed); rec != nil {
		t.Fatalf("the default-posture carrier holds an L3 record for %q — arm B of P31-68 reopened", composed)
	}
	if answer != "" {
		t.Fatalf("the default-posture carrier wrote %q on a channel it carries", answer)
	}
	if !carried {
		t.Fatal("the default-posture carrier did not carry the channel at all — P31-23A's blind path is gone")
	}
	if want := blindChannelPrincipal(p3174RelayID, p3174ChanID); id != want {
		t.Fatalf("forwardArrival saw id %q, want the channel principal %q", id, want)
	}
	if !bytes.Equal(got, hello) {
		t.Fatalf("the carried frame is not byte-identical to the hello (%d vs %d bytes)", len(got), len(hello))
	}
	t.Logf("default carry: blind as %s, no challenge, no record, %d bytes verbatim", id, len(got))
}
