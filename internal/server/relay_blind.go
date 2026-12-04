package server

// P31-23A — THE BLIND HOP: this server forwards a relayed channel's bytes and
// never decrypts them.
//
// WHAT WAS HERE BEFORE. The channel data loop (relay_ws.go) called
// s.decryptAgentPayload on every inbound relayed payload (P23-14 c), then
// unmarshalled the plaintext into protocol.Envelope and protocol.AgentInfo, and
// built the agent's id from info.Name. Seven consumers were fed by that one
// parse: the two admission refusals (nameless, name-shape), the bare name the
// deny question asks about, the mint registry record, registry.Register,
// setRelayRoute, and the second admission site in processAgentMessage.
//
// WHY IT CANNOT STAY. The decryptor works only because the E2E key is
// fleet-global. The moment agent sessions are per-agent (the P31-06/P31-10
// family this branch is building), a hop holds no key that opens the channel —
// so the parse cannot be supplied, and an id derived from bytes the RELAY chose
// is not an identity the relay cannot mint.
//
// WHAT "BLIND" MEANS HERE, precisely, because the weaker claim would be a lie:
//
//   - the hop consults NO key material for a relayed channel. decryptAgentPayload
//     has no call site in the relayed path (relay_ws.go) after this unit;
//   - a CLEARTEXT payload is still parsed. Parsing clear JSON is not decrypting,
//     and the shipped posture is plaintext (e2e disabled), so the name a
//     plaintext client declares is readable here exactly as it was before. Every
//     P31-32/P31-33 refusal and the P31-F3 deny question keep firing, unchanged,
//     on that path;
//   - a SEALED payload is opaque. The hop has no reader for it, so the channel
//     is admitted under the one id it can prove — the channel itself,
//     relay/<link>/ch<n> — carries no agent facts, and holds no name. That is
//     "no local identity", stated rather than simulated.
//
// THE DENY QUESTION'S NEW HOME. It is asked in two places and both fail closed:
//
//  1. at admission: a channel the hop cannot name cannot be cleared against a
//     name-keyed deny list, so while a deny list is in force (revocationsInForce,
//     the same predicate P31-33 uses for nameless clients) an un-nameable
//     channel is REFUSED. Nothing F3 denied becomes admitted — the blind path
//     only ever refuses more;
//  2. at the second admission site (processAgentMessage): the id is taken from
//     the channel principal the admission assigned, never re-derived from
//     env.Result, and a cleartext agent_info arriving later is still
//     deny-checked before anything is registered.
//
// WHAT IS LOST, and it is a capability loss rather than a security one: on an
// e2e-active deployment the hop can no longer tell an operator WHICH agent a
// relayed channel carries. The channel is addressable by its principal and its
// frame flow is unaffected, but name/version/os/arch/mode/capabilities are
// absent from the row because the hop never saw them. Filling them from the
// relay's own claims would be exactly the forgeable-attestation this unit
// removes, so they stay absent until the node that opens the seal publishes
// them (P31-24, "blind hop: registry ownership removal").

import (
	"encoding/json"
	"fmt"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// relayedFrame is what the hop can honestly say about one relayed channel
// payload, and nothing more.
//
// Cleartext=false means the bytes are not a JSON envelope this server can read
// — under an E2E posture that is a sealed frame, and the hop has no key for it.
// Named=false with Cleartext=true is a readable envelope that carries no
// AgentInfo (a later data frame, or a client that registered elsewhere); that is
// the pre-existing "expected agent info" case, not blindness.
type relayedFrame struct {
	Env       protocol.Envelope
	Cleartext bool
	Named     bool
	Info      protocol.AgentInfo
}

// relayedOfferFor reads one frame far enough to answer "is this an offer, and
// which agent does it name" WITHOUT starting the exchange.
//
// P31-74 needs the name at the guard: the carry disposition must be asked under
// the id registration will compose (relay/<link>/<name>), not under the channel
// principal, or the two sites answer different questions about one operator row.
// The name in the offer IS the registration's name — the transcript binds it, so
// a peer cannot offer as one agent and register as another.
//
// This is not a negotiation: no pin is consulted, no state is installed, and a
// frame that is not an offer returns false. dispatchRelayedHandshake performs
// the identical read immediately afterwards when the channel is an endpoint.
func (s *Server) relayedOfferFor(payload []byte, frame relayedFrame) (secHelloFrame, bool) {
	if !s.agentSecAdmitsSealing() {
		return secHelloFrame{}, false
	}
	env, ok := s.handshakeEnvelope(payload, frame)
	if !ok {
		return secHelloFrame{}, false
	}
	return sealedOffer(env)
}

// relayedFrameAgentName is the name a frame declares about itself without any
// key being consulted: a readable AgentInfo envelope. A sealed frame has none —
// that is the blind case, and the offer peek above is what supplies a name for
// it. Returning "" is an honest "this frame does not name an agent".
func relayedFrameAgentName(frame relayedFrame) string {
	if frame.Cleartext && frame.Named {
		return frame.Info.Name
	}
	return ""
}

// readRelayedFrame reads a relayed channel payload WITHOUT consulting any key.
//
// It is total: every payload gets an answer, and an unreadable payload is
// reported as unreadable rather than being passed on as if it were plaintext
// (the P23-14 b rule — "broken key must not be indistinguishable from
// cleartext" — restated for the site that no longer has a key at all).
func readRelayedFrame(payload []byte) relayedFrame {
	var f relayedFrame
	if len(payload) == 0 {
		return f
	}
	if err := json.Unmarshal(payload, &f.Env); err != nil {
		return relayedFrame{}
	}
	f.Cleartext = true
	if f.Env.Result == nil {
		return f
	}
	if err := json.Unmarshal(f.Env.Result, &f.Info); err != nil {
		f.Info = protocol.AgentInfo{}
		return f
	}
	// Named reproduces the OLD admission trigger EXACTLY: "Result is present and
	// decodes into an AgentInfo". It is not relaxed to `Name != ""` — a nameless
	// client that decodes still reaches the P31-33 nameless refusal, because
	// that refusal is about the ABSENCE of a name and must keep firing.
	f.Named = true
	return f
}

// blindChannelPrincipal is the id a channel gets when the hop cannot name the
// agent inside it: relay/<link>/ch<n>.
//
// Both halves are server-side facts. The channel number is the relay's, but it
// selects a slot INSIDE this link's namespace rather than spelling an id, so a
// relay cannot mint a principal that names an agent — the worst it can do is
// occupy a channel of its own. The link id is the one the registration was
// admitted under (bindRelayIdentity bound the credential to it, and P31-25B
// pins one relay id to one principal). It is the same composition the nameless
// path already used, and the same shape canonicalAgentID strips.
func blindChannelPrincipal(relayID string, chanID uint32) string {
	return fmt.Sprintf("%s%s/ch%d", relayIDPrefix, relayID, chanID)
}

// relayedChannelCarries answers the DISPOSITION question about one relayed
// channel — ONCE — and every later site reads that answer instead of asking
// again: does this hop CARRY the channel, or is it the ENDPOINT that terminates
// it?
//
// P31-74 (P31-68 B1). Until this unit the question was asked at TWO sites under
// TWO different keys: the handshake guard asked it as
// relay/<link>/ch<n> (blindChannelPrincipal — all that is provable before a
// name arrives) while the registration path asked it as relay/<link>/<name>.
// One operator declaration, two answers: a per-agent relay_all row on the NAME
// left the guard answering `local`, so the hop negotiated the sealed handshake
// and installed the payload keys of a channel it then carried.
//
// P31-76 (P31-75's re-read). P31-74 unified the SITE but not the PROVENANCE: the
// key was whatever name a caller handed in, so the guard's answer was final from
// an offer's CLAIM, and a peer that offered as one name and registered as
// another had its disposition recorded under the claim. Three tiers now, in
// order, and the comment says which one each site is:
//
//  1. PROVEN   — the exchange completed: vc.boundName() is the sec_hello.agent_id
//     the transcript T bound and the peer's K2 signed. This WINS over
//     any name a caller passes, because after the exchange there is
//     exactly one name whose keys exist. (P31-75 R5 measured the old
//     composed branch as unreachable off the loop; it is reachable and
//     load-bearing now, and a post-exchange frame naming something
//     else cannot move the answer.)
//  2. CLAIMED  — a frame names an agent and no exchange has run (the guard's
//     offer peek; a cleartext first frame; a fleet-sealed v0 frame
//     that yields no name at all is tier 3). The name is a claim
//     until the exchange binds it — that is P31-75 R3's measurement —
//     and it is used because it is the only name available, and
//     because registration will refuse a different one (relay_ws.go,
//     the P31-76 binding arm), so the claim cannot outlive its
//     verification into a divergence.
//  3. WEAK     — no name at all: the channel principal. NOT recorded, because it
//     is not a name (P31-74's own note: recording it froze `local` and
//     broke TestP2805_RelayHopForwardedAgentRegistersUpstream).
//
// Both sites still cannot disagree, because the second one does not ask: it
// reads the record. The predicate is consulted at the handshake guard (before
// the exchange starts), at the carry/endpoint branch, and at the registration
// forward branch, and none of them re-derives the answer from its own key.
//
// A carried channel is one whose bytes leave through vc.sink. Once admitted
// (vc.blind, agentID set) the sink branch at the top of the read loop owns
// them and this predicate is not consulted again. A channel an admission
// decision already named is NOT carried here: its frames belong to the endpoint
// path that admitted it.
func (s *Server) relayedChannelCarries(session *relaySession, vc *virtualConn, chanID uint32, name string) bool {
	if session == nil || vc == nil || vc.blind {
		return false
	}
	if decided, carries := vc.carryDecision(); decided {
		return carries
	}
	// See the three tiers above. PROVEN beats CLAIMED beats WEAK.
	key := blindChannelPrincipal(session.relayID, chanID)
	final := false
	if proven := vc.boundName(); proven != "" {
		// Tier 1. One name exists for this channel's keys, so it is the only key
		// the answer may be given under — even when this frame names another.
		key = relayedL3ID(session.relayID, proven)
		final = true
	} else if name != "" {
		// Tier 2. The composed id registration will use, and the key the
		// operator's per-agent row is keyed by (forwardPolicyFor also falls back
		// to the trailing name, so a row written by bare name resolves here too).
		key = relayedL3ID(session.relayID, name)
		final = true
	}
	// Tier 3 leaves both as they are: principal, not recorded.
	carries := s.forwardPolicyFor(key) == PolicyRelayAll
	if final {
		vc.recordCarryDecision(carries, key)
	}
	return carries
}

// blindAdmissionRefusal is the answer an un-nameable channel gets while a deny
// list is in force.
//
// The code is RefusalAgentRevoked and the reason says why: this is the SAME
// answer denyDecision gives when it cannot name the peer (revoke_enforcement.go
// — "cannot name the peer, so cannot prove it is not the revoked agent"). A
// separate code would let an operator read the two identical outcomes as two
// different conditions and conclude one of them was safe.
func blindAdmissionRefusal(relayID string, chanID uint32) error {
	principal := blindChannelPrincipal(relayID, chanID)
	return &ForwardRefusalError{
		Code:    RefusalAgentRevoked,
		AgentID: principal,
		Reason: fmt.Sprintf("channel %s carries a payload this hop cannot read (sealed) and a deny list is in force: "+
			"an un-nameable arrival cannot be cleared against a name-keyed deny list, so it is refused rather than admitted blind",
			principal),
	}
}
