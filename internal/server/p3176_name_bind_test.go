package server

// P31-76 — BIND THE NAME AT THE EXCHANGE (P31-75's key/identity split).
//
// P31-74 closed the canary arm by deciding the carry disposition from the name
// the offer declares, and its comment claimed the exchange made that name safe:
//
//	"the transcript binds sec_hello.agent_id to the registration's name"
//
// No code enforced it. The relayed path passed envelopeAgent="" into
// negotiateSealedHandshakeOver, so the one comparison that exists
// (agent_sec.go:418) never ran, and the exchange's record was filed under the
// OFFER's name while the channel was admitted under the REGISTRATION's. Measured
// at 47689cc: a peer that offered as X and registered as Y was admitted as
// relay/<link>/Y with no refusal on any channel, the L3 record stayed under
// relay/<link>/X, and the operator's per-agent row on Y was never consulted.
//
// THE CELLS:
//
//	TestP3176_MismatchedNameRefusedBeforeRecord  offer X, register Y → REFUSED
//	    and NO record under either spelling. RED at 47689cc (no refusal, and a
//	    record under X). The "no record at all" half is the lockout shape:
//	    recordRelayedL3Session refuses a collision for the life of the process,
//	    so a record installed then refused is a permanent refusal for the name
//	    that negotiated it.
//	TestP3176_DispositionUsesProvenName  the operator's relay_all row on the
//	    ADMITTED (== proven) name decides; a `local` row on the offer name cannot
//	    override it. RED at 47689cc on the same offered-as-X/registered-as-Y rig:
//	    the disposition was frozen under X, so forwardArrival was never called
//	    where the Y row said relay_all.
//	TestP3176_ReconnectAfterCloseWorks  teardown drops the FILED name, so the
//	    same agent reconnects and is admitted instead of being refused
//	    RELAY_CHANNEL_ALREADY_SEALED by its own surviving record.
//	TestP3176_MatchingNameStillNegotiates  THE CONTROL: one name end to end —
//	    negotiate, register, disposition from that name, no refusal.
//
// The rig is P31-64's synthetic relay, P31-69's peer derivation and P31-72's
// teardown helper; no second implementation of the protocol is introduced here.

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3176RelayID = "p3176-r1"
	p3176OfferX  = "p3176-offer-x"
	p3176RegY    = "p3176-reg-y"
	p3176ChanID  = uint32(76)
	p3176Chan2   = uint32(78)
)

// p3176CarrySeam pins forwardArrival and counts the calls it saw, with the id
// it was handed. It is P31-74's seam shape (that file's own is package-level and
// single-rig) with a call counter, because this unit's cell 2 asserts not only
// that the channel was carried but that it was carried under the ADMITTED name.
func p3176CarrySeam(t *testing.T) (func() int, func() string) {
	t.Helper()
	var n int
	var id string
	forwardArrivalFn = func(agentID string, chain Chain, deliver func([]byte), first []byte) (*ForwardedLink, error) {
		n++
		id = agentID
		return &ForwardedLink{Agent: agentID, Via: "p3176-uplink"}, nil
	}
	t.Cleanup(func() { forwardArrivalFn = nil })
	return func() int { return n }, func() string { return id }
}

// p3176AwaitCalls waits for forwardArrival to be entered, or reports the honest
// zero. The carry decision is made on the relay session's read loop, so a
// single sample would read the window before it ran.
func p3176AwaitCalls(calls func() int, d time.Duration) int {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) && calls() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	return calls()
}

// p3176RefusalCodes names every refusal code the server wrote in a drain, on ANY
// channel. P31-72's p3172NextChannelOrRefusal reads one frame; a mismatch cell
// needs the whole set, because "refused" and "refused for the reason this unit
// asserts" are different claims and only the code distinguishes them.
func p3176RefusalCodes(frames []p3164Frame) []string {
	var out []string
	for _, f := range frames {
		if code := p3164RefusalCode(f); code != "" {
			out = append(out, code)
		}
	}
	return out
}

// p3176Drain reads every server→relay frame until the deadline, unfiltered by
// channel: a refusal rides channel 0, and a reader that filtered by the data
// channel would report "no refusal" without looking (P31-75's own first-cut
// probe made exactly that mistake).
func p3176Drain(t *testing.T, conn interface {
	SetReadDeadline(time.Time) error
	ReadMessage() (int, []byte, error)
}, d time.Duration) []p3164Frame {
	t.Helper()
	var out []p3164Frame
	deadline := time.Now().Add(d)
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
		out = append(out, p3164Frame{channel: ch, payload: payload})
	}
	return out
}

// ---------------------------------------------------------------------------
// CELL 1 — OFFER AS X, REGISTER AS Y: refused, and no record anywhere.
// RED at 47689cc.
// ---------------------------------------------------------------------------

func TestP3176_MismatchedNameRefusedBeforeRecord(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	srv.SetForwarderID("p3176-mismatch")

	// One identity, pinned as X. Its K2 is what the exchange verifies, and the
	// transcript T is built from the name the offer carries — so the exchange
	// completes and the record is filed under X, whatever the registration
	// later declares. That is the split this cell refuses.
	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3176OfferX, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3176OfferX, err)
	}
	p3176CarrySeam(t)

	conn := p3164DialRelay(t, wsURL, p3176RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3176RelayID, p3176ChanID)

	keys := p3172Negotiate(t, conn, peer, p3176OfferX, p3176ChanID)

	// The registration is sealed under the X transcript's keys — it authenticates
	// perfectly — and DECLARES Y.
	sealedReg, err := session.SealL3(keys.AgentKey(), p3176OfferX, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3176RegY))
	if err != nil {
		t.Fatalf("seal the registration: %v", err)
	}
	p3164Send(t, conn, p3176ChanID, sealedReg)

	frames := p3176Drain(t, conn, 3*time.Second)
	codes := p3176RefusalCodes(frames)

	filedX := relayedL3ID(p3176RelayID, p3176OfferX)
	filedY := relayedL3ID(p3176RelayID, p3176RegY)
	recX := srv.l3Session(filedX)
	recY := srv.l3Session(filedY)
	regX := p2104RegistryHas(srv, filedX)
	regY := p2104RegistryHas(srv, filedY)
	srv.relayMu.RLock()
	sess := srv.relays[p3176RelayID]
	srv.relayMu.RUnlock()
	var admitted string
	if sess != nil {
		sess.channelsMu.RLock()
		if v := sess.channels[p3176ChanID]; v != nil {
			admitted = v.agentID
		}
		sess.channelsMu.RUnlock()
	}

	t.Logf("cell 1: offer=%q registration=%q refusals=%v admittedID=%q registry(X)=%v registry(Y)=%v record(X)=%v record(Y)=%v",
		p3176OfferX, p3176RegY, codes, admitted, regX, regY, recX != nil, recY != nil)

	if len(codes) == 0 {
		t.Errorf("SPLIT ACCEPTED: a peer offered as %q and registered as %q with no refusal on any channel — the exchange's keys were filed under one name and the channel admitted under another (admittedID=%q, record(X)=%v, record(Y)=%v)",
			p3176OfferX, p3176RegY, admitted, recX != nil, recY != nil)
	}
	if recX != nil {
		t.Errorf("LOCKOUT SHAPE: the exchange's record for %q is still installed after the refusal — recordRelayedL3Session refuses a collision for the life of the process, so this name can never negotiate on this link again (aad=%q chan=%d)",
			filedX, recX.aadID, recX.channelID)
	}
	if recY != nil {
		t.Errorf("record installed under %q, the name that did NOT negotiate — keys filed by claim", filedY)
	}
	if regX || regY {
		t.Errorf("a registry row was minted for the mismatch (X=%v Y=%v) — a refused channel must cost no identity", regX, regY)
	}
	if admitted == filedY {
		t.Errorf("the channel was ADMITTED as %q while its keys belong to %q", filedY, filedX)
	}
}

// ---------------------------------------------------------------------------
// CELL 2 — THE DISPOSITION FOLLOWS THE PROVEN NAME, NOT THE CLAIM.
// RED at 47689cc.
//
// The rig is P31-75 R3's measured shape, unchanged: the peer offers as X, the
// operator's row on X says `local`, the row on the name the registration
// declares (Y) says `relay_all`. At 47689cc forwardArrivalCalls=0 — the guard
// asked the question with the OFFER's name before the exchange ran, recorded
// `local` for the channel's life, and the operator's row on the admitted name
// was never consulted.
//
// ONE ARM, DELIBERATELY. The mirrored arm (X=relay_all, Y=local) does not
// measure this unit: with `relay_all` on the offer's name the hop decides to
// CARRY at the guard and never starts an exchange, so there is no second name
// and no split. That arm is P31-75 §4 — an unauthenticated offer choosing the
// disposition — which is a POLICY question the requester owns and this unit does
// not decide. It is named as a residue in the artefact rather than quietly
// measured here as if it were closed.
// ---------------------------------------------------------------------------

func TestP3176_DispositionUsesProvenName(t *testing.T) {
	claimID := relayedL3ID(p3176RelayID, p3176OfferX)
	admitID := relayedL3ID(p3176RelayID, p3176RegY)

	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if err := srv.SetForwardPolicy(p3176OfferX, PolicyLocal); err != nil {
		t.Fatalf("SetForwardPolicy(X, local): %v", err)
	}
	if err := srv.SetForwardPolicy(p3176RegY, PolicyRelayAll); err != nil {
		t.Fatalf("SetForwardPolicy(Y, relay_all): %v", err)
	}
	srv.SetForwarderID("p3176-disposition")
	// FIXTURE: the two keys genuinely disagree, or this cell proves nothing.
	if got := srv.forwardPolicyFor(claimID); got != PolicyLocal {
		t.Fatalf("FIXTURE: the claim id resolves to %q, want local", got)
	}
	if got := srv.forwardPolicyFor(admitID); got != PolicyRelayAll {
		t.Fatalf("FIXTURE: the admitted id resolves to %q, want relay_all", got)
	}
	callsFn, carriedFn := p3176CarrySeam(t)

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3176OfferX, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3176OfferX, err)
	}

	conn := p3164DialRelay(t, wsURL, p3176RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3176RelayID, p3176ChanID)
	keys := p3172Negotiate(t, conn, peer, p3176OfferX, p3176ChanID)

	sealedReg, err := session.SealL3(keys.AgentKey(), p3176OfferX, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3176RegY))
	if err != nil {
		t.Fatalf("seal the registration: %v", err)
	}
	p3164Send(t, conn, p3176ChanID, sealedReg)

	calls := p3176AwaitCalls(callsFn, 3*time.Second)
	codes := p3176RefusalCodes(p3176Drain(t, conn, 500*time.Millisecond))

	var admittedID, carryKey string
	srv.relayMu.RLock()
	sess := srv.relays[p3176RelayID]
	srv.relayMu.RUnlock()
	if sess != nil {
		sess.channelsMu.RLock()
		if v := sess.channels[p3176ChanID]; v != nil {
			admittedID = v.agentID
			carryKey = v.carryKey()
		}
		sess.channelsMu.RUnlock()
	}
	t.Logf("cell 2: X(offer)=local Y(registered)=relay_all → forwardArrivalCalls=%d carriedAs=%q admittedID=%q carryKey=%q refusals=%v",
		calls, carriedFn(), admittedID, carryKey, codes)

	if len(codes) > 0 {
		// The split is refused before any disposition can act on it. The
		// load-bearing assertion is the negative one: the claim's row did not
		// decide a carry, and no channel survived to be admitted.
		if calls != 0 {
			t.Errorf("the split was refused AND the channel was carried as %q — forwardArrival was handed a channel whose name never negotiated", carriedFn())
		}
		if admittedID != "" {
			t.Errorf("the split was refused but the channel is still admitted as %q", admittedID)
		}
		return
	}
	// No refusal: the ADMITTED name's row must have decided.
	if admittedID != admitID {
		t.Fatalf("the channel was admitted as %q, want %q", admittedID, admitID)
	}
	if calls == 0 {
		t.Errorf("DISPOSITION IGNORED THE PROVEN NAME: the operator's relay_all row on %q (the name the registration declares) was never consulted — forwardArrivalCalls=0, carryKey=%q. The answer was frozen under %q (local) before the exchange bound a name.",
			p3176RegY, carryKey, claimID)
	}
	if got := carriedFn(); got != admitID {
		t.Errorf("the channel was carried as %q, want the admitted/proven id %q", got, admitID)
	}
	if carryKey == claimID && claimID != admitID {
		t.Errorf("the disposition was decided under %q (the offer's claim), not %q (the name registration binds)", carryKey, admitID)
	}
}

// ---------------------------------------------------------------------------
// CELL 2b — PROVEN OUTRANKS CLAIMED AT THE PREDICATE ITSELF.
//
// Cell 2 can only reach a channel through the registration arm, where the
// binding already refuses a mismatch — so it proves the OUTCOME, not the
// PRECEDENCE inside relayedChannelCarries. This cell calls the shipped predicate
// directly on a channel whose exchange has bound a name, with a frame naming a
// different one, and asserts which key the answer came from. It is the assertion
// for P31-75 R5's worry that the composed branch was dead code: a branch nothing
// routes through cannot be measured, so this measures the branch.
// ---------------------------------------------------------------------------

func TestP3176_ProvenNameOutranksClaim(t *testing.T) {
	srv, _, cleanup := p3110Server(t)
	defer cleanup()

	if err := srv.SetForwardPolicy(p3176OfferX, PolicyRelayAll); err != nil {
		t.Fatalf("SetForwardPolicy(X, relay_all): %v", err)
	}
	if err := srv.SetForwardPolicy(p3176RegY, PolicyLocal); err != nil {
		t.Fatalf("SetForwardPolicy(Y, local): %v", err)
	}

	relayID := "p3176-prec"
	chanID := uint32(91)
	sess := &relaySession{relayID: relayID}
	vc := &virtualConn{channelID: chanID}
	// A completed exchange bound X on this channel.
	vc.secBound = p3176OfferX

	// The frame names Y. The bound name must decide, not the frame.
	carries := srv.relayedChannelCarries(sess, vc, chanID, p3176RegY)
	key := vc.carryKey()
	t.Logf("precedence: bound=%q frame name=%q → carries=%v carryKey=%q (X row=relay_all, Y row=local)",
		p3176OfferX, p3176RegY, carries, key)

	wantKey := relayedL3ID(relayID, p3176OfferX)
	if !carries {
		t.Errorf("the disposition answered %v — the frame's claim (%q, row local) overrode the PROVEN name (%q, row relay_all): a post-exchange frame must not be able to move this channel's answer",
			carries, p3176RegY, p3176OfferX)
	}
	if key != wantKey {
		t.Errorf("the disposition was decided under %q, want the proven composed id %q", key, wantKey)
	}
	// AND IT STAYS ANSWERED: a second call with yet another name reads the record.
	if again := srv.relayedChannelCarries(sess, vc, chanID, "p3176-third-name"); again != carries {
		t.Errorf("a later site got %v where the channel's recorded answer is %v", again, carries)
	}
	if got := vc.carryKey(); got != wantKey {
		t.Errorf("the recorded provenance was rewritten to %q by a later call, want %q", got, wantKey)
	}
}

// p3176NextForChannelOrRefusal reads server→relay frames until a payload arrives
// on chanID or a channel-0 forward_refused NAMING chanID, and reports which.
//
// WHY IT FILTERS BY channel_id AND NOT JUST BY THE FRAME'S CHANNEL. A refusal
// rides channel 0 whatever channel it is about, and this cell provokes one on a
// DIFFERENT channel earlier in the same socket. A reader that took the first
// channel-0 refusal it saw would answer about the previous channel and call a
// live reconnect dead. (P31-75's own probe made the mirrored mistake in the other
// direction: it filtered the data channel and reported refusals=[] without
// looking at channel 0 at all.)
//
// It also never reads past the moment its caller needs: an expiring read
// POISONS a gorilla connection, so a drain before a reconnect would make the
// reconnect unreadable rather than refused.
func p3176NextForChannelOrRefusal(t *testing.T, conn *websocket.Conn, chanID uint32, d time.Duration) (payload []byte, refusalCode string, refusalReason string) {
	t.Helper()
	seen, _ := p3164Await(t, conn, d, func(f p3164Frame) bool {
		if f.channel == chanID {
			return true
		}
		if f.channel != 0 {
			return false
		}
		var ctrl struct {
			Type      string `json:"type"`
			ChannelID uint32 `json:"channel_id"`
		}
		if json.Unmarshal(f.payload, &ctrl) != nil {
			return false
		}
		return ctrl.Type == "forward_refused" && ctrl.ChannelID == chanID
	})
	if len(seen) == 0 {
		return nil, "", ""
	}
	last := seen[len(seen)-1]
	if last.channel == chanID {
		return last.payload, "", ""
	}
	var ctrl struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(last.payload, &ctrl)
	return nil, ctrl.Code, ctrl.Reason
}

// ---------------------------------------------------------------------------
// CELL 3 — THE FILED NAME SURVIVES NOTHING: TEARDOWN AND REFUSAL BOTH DROP IT,
// SO THE SAME AGENT CAN COME BACK.
//
// The rig is P31-75 R2d/R2e's own shape, because that is where the lockout was
// measured: negotiate as X, register declaring Y, close the channel, then
// reconnect as X.
//
//	at 47689cc  the record is filed under X and teardown drops the ADMITTED id
//	            (Y), so X's record survives the close and the reconnect as X is
//	            refused RELAY_CHANNEL_ALREADY_SEALED by its own ghost — for the
//	            life of the process (recordRelayedL3Session refuses collision by
//	            design). RED at 47689cc.
//	after       the mismatch is refused at registration and that refusal DROPS
//	            the filed record; teardown additionally drops the filed name, so
//	            nothing of either spelling is left and the reconnect negotiates.
//
// Both ends of this cell matter: a fix that refuses the split but leaves its
// record behind would pass cell 1's "refused" half and fail here.
// ---------------------------------------------------------------------------

func TestP3176_ReconnectAfterCloseWorks(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	srv.SetForwarderID("p3176-reconnect")
	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3176OfferX, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3176OfferX, err)
	}
	p3176CarrySeam(t)
	filed := relayedL3ID(p3176RelayID, p3176OfferX)

	conn := p3164DialRelay(t, wsURL, p3176RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3176RelayID, p3176ChanID)
	keys := p3172Negotiate(t, conn, peer, p3176OfferX, p3176ChanID)
	if rec := srv.l3Session(filed); rec == nil {
		t.Fatalf("FIXTURE: the exchange installed no record under %q", filed)
	}

	// The registration declares the OTHER name: refused at head, admitted at base.
	splitReg, err := session.SealL3(keys.AgentKey(), p3176OfferX, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3176RegY))
	if err != nil {
		t.Fatalf("seal the split registration: %v", err)
	}
	p3164Send(t, conn, p3176ChanID, splitReg)
	// A SETTLE, NOT A DRAIN: the refusal this provokes is for channel 76 and the
	// reconnect below reads for channel 78, so the frame is skipped by the
	// reader's channel filter. Reading to a deadline here would poison the
	// socket before the reconnect could be measured on it.
	time.Sleep(1200 * time.Millisecond)

	// Close the channel as the relay does.
	p3172SendClose(t, conn, p3176RelayID, p3176ChanID)
	time.Sleep(600 * time.Millisecond)

	// THE RECONNECT, as the name that negotiated: same link, a NEW channel.
	leftX := srv.l3Session(filed) != nil
	p3164OpenChannel(t, conn, srv, p3176RelayID, p3176Chan2)
	p3164Send(t, conn, p3176Chan2, p3169SealedHello(t, peer, p3176OfferX))
	payload, code, reason := p3176NextForChannelOrRefusal(t, conn, p3176Chan2, 5*time.Second)
	t.Logf("cell 3: record(%q) after the split and the close=%v ; reconnect on channel %d → refusal=%q payload=%v",
		filed, leftX, p3176Chan2, code, payload != nil)

	if code != "" {
		t.Errorf("the reconnect as %q was REFUSED %s (%q) — a record filed under the name that negotiated outlived its transport, "+
			"so recordRelayedL3Session's collision refusal now locks that name out of link %s for the life of the process",
			filed, code, reason, p3176RelayID)
	}
	if payload == nil {
		t.Fatalf("the reconnect on channel %d was answered by nothing within 5s (neither sec_challenge nor a named refusal)", p3176Chan2)
	}
	challenge := p3169DecodeFleet(t, payload)
	if challenge.Type != secFrameChallenge {
		t.Fatalf("the reconnect was answered %q, want sec_challenge", challenge.Type)
	}
	keys2 := p3169FinishHandshake(t, conn, peer, p3176OfferX, p3176Chan2, challenge)
	if payload, code, reason = p3176NextForChannelOrRefusal(t, conn, p3176Chan2, 5*time.Second); code != "" || payload == nil {
		t.Fatalf("the reconnect's finish was answered by %s (%q) instead of sec_sealed", code, reason)
	} else if env := p3169DecodeFleet(t, payload); env.Type != secFrameSealed {
		t.Fatalf("the reconnect's exchange ended on %q, want sec_sealed", env.Type)
	}
	p3172Register(t, conn, keys2, p3176OfferX, p3176Chan2)
	p2108WaitFor(t, 5*time.Second, "the reconnected peer's registration", func() bool {
		return p2104RegistryHas(srv, filed)
	})
	if rec := srv.l3Session(filed); rec == nil {
		t.Fatalf("the reconnected peer registered but holds no record under %q", filed)
	}
	t.Logf("after the split was refused and channel %d closed, the same agent reconnected on channel %d and was ADMITTED (record re-installed under %q)",
		p3176ChanID, p3176Chan2, filed)
}

// ---------------------------------------------------------------------------
// CELL 4 — THE CONTROL: ONE NAME, END TO END.
//
// A peer that offers, negotiates and registers under ONE name must still get the
// whole chain: challenge → sealed → admitted → record under the composed id →
// disposition from that name. This is what stops the binding from being a
// universal refusal.
// ---------------------------------------------------------------------------

func TestP3176_MatchingNameStillNegotiates(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if err := srv.SetForwardPolicy(p3176OfferX, PolicyLocal); err != nil {
		t.Fatalf("SetForwardPolicy(local): %v", err)
	}
	srv.SetForwarderID("p3176-control")
	calls, _ := p3176CarrySeam(t)

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3176OfferX, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2: %v", err)
	}
	filed := relayedL3ID(p3176RelayID, p3176OfferX)

	conn := p3164DialRelay(t, wsURL, p3176RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3176RelayID, p3176ChanID)
	keys := p3172Negotiate(t, conn, peer, p3176OfferX, p3176ChanID)
	if rec := srv.l3Session(filed); rec == nil {
		t.Fatalf("the exchange installed no record under %q", filed)
	}
	p3172Register(t, conn, keys, p3176OfferX, p3176ChanID)
	p2108WaitFor(t, 10*time.Second, "the matched peer's registration", func() bool {
		return p2104RegistryHas(srv, filed)
	})

	// The endpoint still opens its own peer's frame under the composed key — the
	// property P31-74's real closure must not weaken.
	peerFrame, err := session.SealL3(keys.AgentKey(), p3176OfferX, 0, 2,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(p3176OfferX))
	if err != nil {
		t.Fatalf("seal a peer frame: %v", err)
	}
	plain, _, derr := srv.decryptAgentPayloadL3(filed, peerFrame)
	if derr != nil {
		t.Fatalf("the endpoint could not open its own peer's frame under %q: %v", filed, derr)
	}
	if !bytes.Contains(plain, []byte(p3176OfferX)) {
		t.Fatalf("the opened frame does not name %q: %s", p3176OfferX, plain)
	}
	if n := p3176AwaitCalls(calls, 300*time.Millisecond); n != 0 {
		t.Fatalf("an ENDPOINT channel (policy local) was carried: forwardArrivalCalls=%d", n)
	}
	if rec := srv.l3Session(filed); rec == nil || rec.aadID != p3176OfferX {
		t.Fatalf("the record's AAD is not the bare name the agent sealed against: %+v", rec)
	}
	var admitted string
	srv.relayMu.RLock()
	sess := srv.relays[p3176RelayID]
	srv.relayMu.RUnlock()
	if sess != nil {
		sess.channelsMu.RLock()
		if v := sess.channels[p3176ChanID]; v != nil {
			admitted = v.agentID
		}
		sess.channelsMu.RUnlock()
	}
	if admitted != filed {
		t.Fatalf("the channel was admitted as %q, want the composed id %q the record is filed under", admitted, filed)
	}
	t.Logf("one name end to end: negotiated, admitted as %q, record aad=%q, peer frame opened (%d bytes), not carried",
		admitted, p3176OfferX, len(plain))
}

// p3176Unused keeps the protocol import honest if a later edit drops the only
// direct use of it; it is not called.
var _ = protocol.Envelope{}
