package server

// P31-126 — THE L3 DROP IS A REFUSAL'S TEARDOWN, NOT PER-FRAME HOUSEKEEPING.
//
// MEASURED DEFECT (P31-125R, on 9a01deb — the commit that fixed the deny
// question and broke this): admission point 1 hoisted the P31-80 drop block
// ABOVE the name branch, so it ran on the CLEAN-name path too — a path that
// refuses nothing. The consequence was a peer ADMITTED with the L3 record its
// own exchange had just installed already deleted:
//
//	after-exchange    recordInstalled=true   id="relay/<link>/<name>"
//	after-admission   admitted=true          recordInstalled=false
//
// Two recipient-visible faces, both measured here:
//
//	1. every later L3 frame is dropped silently (the endpoint dispatch finds no
//	   record for the composed id, falls back to the fleet token, and the frame
//	   does not authenticate under it): "[server] ... undecryptable frame at the
//	   endpoint — dropped";
//	2. under --payload-seal=require the honest peer is REFUSED with a false
//	   reason — PEER_ADMITTED_DENIED, "did not negotiate payload_seal v1" — for
//	   a peer that negotiated, whose record the block deleted one statement
//	   earlier.
//
// It only fires when a deny list exists: with no deny list the arm never runs,
// which is why every shipped cell missed it.
//
// THE RULE is the one the downgrade arm at the top of the same loop already
// states (relay_ws.go:691-694): a drop block above a condition drops a live
// channel's record. The teardown therefore lives inside the arm that refuses —
// once in the DENY arm, once in the BLIND arm.
//
// THE CELLS (each is RED at 9a01deb, in the order the defect shows):
//
//	A  TestP3126_CleanPeerKeepsItsRecordAndItsFrames   deny list naming somebody
//	   else; clean-named sealed peer: admitted, record STILL installed, its next
//	   L3 frame opens (no "undecryptable frame" line).
//	B  TestP3126_CleanPeerAdmittedUnderRequire         the same rig under
//	   --payload-seal=require: admitted, refusalCode="", no PEER_ADMITTED_DENIED.
//	C  TestP3126_DeniedPeerStillRefusedAndDropped      the deny list is not
//	   bypassed and P31-80's teardown is not lost: refused by name, record gone.
//	D  the blind arm's own drop — WITNESSED by the shipped cell
//	   TestP3180_NamelessDoorDropsRecord, which REDS when the blind-arm drop is
//	   deleted (mutant M2). TestP3180_ShapeDoorDropsRecord runs beside it as the
//	   SHAPE-DOOR CONTROL: it measures the name-shape door, never enters the
//	   blind admission arm, and stays GREEN with that drop removed — so it
//	   witnesses nothing here and must not be cited as a witness.
//
// The rigs are the shipped ones only: P31-64's synthetic relay, P31-69's peer
// derivation, P31-72's negotiate/register helpers and gone-probe, P31-80's
// refusal reader. No second implementation of the protocol.

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3126Relay  = "p3126-r1"
	p3126Clean  = "p3126-clean-peer"
	p3126Denied = "p3126-denied-peer"
	p3126Nobody = "p3126-nobody"
	p3126ChanA  = uint32(126)
	p3126ChanC  = uint32(129)
	p3126Deadl  = 4 * time.Second
	// p3126Undecryptable is the log line a channel whose record was deleted
	// emits for every subsequent L3 frame. Its ABSENCE is half of cell A.
	p3126Undecryptable = "undecryptable frame at the endpoint"
)

// p3126Rig boots the E2E-active server with `peerName` pinned, the payload-seal
// posture the cell needs, and — when deny is non-empty — that bare name on the
// deny list. The deny list must be IN FORCE for admission point 1 to run at
// all, which is exactly the precondition the defect hid behind.
func p3126Rig(t *testing.T, peerName, deny string, require bool) (*Server, string, *websocket.Conn, *p3169Peer) {
	t.Helper()
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(peerName, peer.ident.Pub); err != nil {
		t.Fatalf("pin %q: %v", peerName, err)
	}
	if require {
		if err := srv.SetPayloadSeal(PayloadSealRequire); err != nil {
			t.Fatalf("SetPayloadSeal(require): %v", err)
		}
	}
	if deny != "" {
		p3120Deny(t, srv, deny)
		if !srv.revocationsInForce() {
			t.Fatalf("FIXTURE: a deny entry was seeded but no revocation is in force — the arm under test cannot fire")
		}
	}
	p3176CarrySeam(t)
	conn := p3164DialRelay(t, wsURL, p3126Relay, srv)
	return srv, wsURL, conn, peer
}

// p3126NegotiateAndRegister runs the sealed exchange on one relayed channel and
// sends the registration L3-sealed under the keys it derived. The exchange is a
// FIXTURE assertion at every call site: the record it installs is the subject of
// the cell, so a cell that never negotiated would measure nothing.
func p3126NegotiateAndRegister(t *testing.T, srv *Server, conn *websocket.Conn, peer *p3169Peer, name string, chanID uint32) *session.L3RoleKeys {
	t.Helper()
	p3164OpenChannel(t, conn, srv, p3126Relay, chanID)
	keys := p3172Negotiate(t, conn, peer, name, chanID)
	if keys == nil {
		t.Fatalf("FIXTURE: the sealed exchange did not complete for %q", name)
	}
	filed := relayedL3ID(p3126Relay, name)
	if srv.l3Session(filed) == nil {
		t.Fatalf("FIXTURE: the exchange installed no L3 record under %q", filed)
	}
	p3172Register(t, conn, keys, name, chanID)
	return keys
}

// p3126WaitRegistered polls for the registry row the admission builds, and
// reports the honest boolean rather than Fatal'ing: a cell that measures a
// REFUSAL must be able to read the wire instead of dying on a timeout.
func p3126WaitRegistered(srv *Server, composed string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if p2104RegistryHas(srv, composed) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return p2104RegistryHas(srv, composed)
}

// p3126SendSecondFrame sends a SECOND sealed L3 frame (a ping at seq 2) under
// the keys the exchange derived. Whether it opens is the behavioural question:
// with the record in place the endpoint dispatch opens it and the ping is served;
// with the record deleted it falls back to the fleet token, fails, and is
// dropped with the undecryptable line.
func p3126SendSecondFrame(t *testing.T, conn *websocket.Conn, keys *session.L3RoleKeys, name string, chanID uint32) {
	t.Helper()
	if keys == nil {
		t.Fatalf("FIXTURE: no L3 keys for %q — the exchange did not complete", name)
	}
	sealed, err := session.SealL3(keys.AgentKey(), name, 0, 2,
		session.DirC2S, session.L3OriginAgent, []byte(`{"type":"ping","id":"p3126-ping"}`))
	if err != nil {
		t.Fatalf("seal the second relayed frame: %v", err)
	}
	p3164Send(t, conn, chanID, sealed)
}

// p3126Drain reads server→relay frames until the window closes or the read
// errors, and returns everything it saw. It is the LAST read on the socket by
// design (a gorilla connection is poisoned by the read error that ends a drain),
// which is why every cell calls it once, at the end.
func p3126Drain(conn *websocket.Conn, d time.Duration) []p3164Frame {
	var seen []p3164Frame
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			return seen
		}
		_, ch, payload, perr := parseRelayFrame(data)
		if perr != nil {
			continue
		}
		seen = append(seen, p3164Frame{channel: ch, payload: payload})
	}
	return seen
}

// p3126RefusalCodes lists every forward_refused code in the drained frames, so
// a cell can say "no refusal at all" (cell B) rather than "no refusal I looked
// for".
func p3126RefusalCodes(frames []p3164Frame) []string {
	var codes []string
	for _, f := range frames {
		if f.channel != 0 {
			continue
		}
		var ctrl struct {
			Type string `json:"type"`
			Code string `json:"code"`
		}
		if json.Unmarshal(f.payload, &ctrl) != nil || ctrl.Type != "forward_refused" {
			continue
		}
		codes = append(codes, ctrl.Code)
	}
	return codes
}

// p3126ChannelFrames counts the frames the server wrote on chanID — a served
// ping answers with a pong there.
func p3126ChannelFrames(frames []p3164Frame, chanID uint32) int {
	n := 0
	for _, f := range frames {
		if f.channel == chanID {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// A — THE CANARY CELL. A deny list naming somebody else must neither refuse the
// clean peer NOR strip the record its admission is about to serve it with.
// ---------------------------------------------------------------------------

func TestP3126_CleanPeerKeepsItsRecordAndItsFrames(t *testing.T) {
	// Capture the server's log for the whole cell: the defect's first face is a
	// silent drop, and the only trace it leaves is this line.
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prev)

	srv, _, conn, peer := p3126Rig(t, p3126Clean, p3126Nobody, false)
	composed := relayedL3ID(p3126Relay, p3126Clean)

	keys := p3126NegotiateAndRegister(t, srv, conn, peer, p3126Clean, p3126ChanA)
	registered := p3126WaitRegistered(srv, composed, 3*time.Second)
	installed := srv.l3Session(composed) != nil

	p3126SendSecondFrame(t, conn, keys, p3126Clean, p3126ChanA)
	frames := p3126Drain(conn, 1500*time.Millisecond)
	codes := p3126RefusalCodes(frames)
	served := p3126ChannelFrames(frames, p3126ChanA)
	undecryptable := strings.Contains(logBuf.String(), p3126Undecryptable)

	t.Logf("A: denyList=[%q] | registered=%v recordInstalledAfterAdmission=%v "+
		"refusalCodes=%v framesOnChan=%d undecryptableLogged=%v",
		p3126Nobody, registered, installed, codes, served, undecryptable)

	if !registered {
		t.Fatalf("a clean-named sealed peer was not admitted while the deny list named only %q (refusals=%v)", p3126Nobody, codes)
	}
	// THE CELL. At 9a01deb this reads false: the peer was admitted with the
	// record its exchange installed already deleted.
	if !installed {
		t.Fatalf("RECORD STRIPPED AT ADMISSION: %q was ADMITTED but its L3 record is gone — "+
			"the drop block above the deny branch ran on a path that refused nothing", composed)
	}
	if undecryptable {
		t.Errorf("every later L3 frame on the admitted channel was dropped: the server logged %q", p3126Undecryptable)
	}
	if served == 0 {
		t.Errorf("the admitted peer's next L3 frame (a ping at seq 2) was not served — no frame came back on channel %d", p3126ChanA)
	}
}

// ---------------------------------------------------------------------------
// B — THE SAME CELL UNDER --payload-seal=require: the false refusal.
// ---------------------------------------------------------------------------

func TestP3126_CleanPeerAdmittedUnderRequire(t *testing.T) {
	srv, _, conn, peer := p3126Rig(t, p3126Clean, p3126Nobody, true)
	composed := relayedL3ID(p3126Relay, p3126Clean)

	keys := p3126NegotiateAndRegister(t, srv, conn, peer, p3126Clean, p3126ChanA)
	registered := p3126WaitRegistered(srv, composed, 2*time.Second)
	installed := srv.l3Session(composed) != nil

	p3126SendSecondFrame(t, conn, keys, p3126Clean, p3126ChanA)
	frames := p3126Drain(conn, 1200*time.Millisecond)
	codes := p3126RefusalCodes(frames)

	t.Logf("B: posture=%s denyList=[%q] | registered=%v recordInstalledAfterAdmission=%v refusalCodes=%v",
		srv.PayloadSealPosture(), p3126Nobody, registered, installed, codes)

	for _, c := range codes {
		if c == RefusalAgentSecPinMismatch {
			t.Fatalf("FALSE REFUSAL: the peer that negotiated payload_seal v1 was answered %s "+
				"(\"did not negotiate payload_seal v1\") because the drop block deleted the record "+
				"that says it did", c)
		}
	}
	if len(codes) != 0 {
		t.Fatalf("a clean-named sealed peer was refused under posture %s: codes=%v", srv.PayloadSealPosture(), codes)
	}
	if !registered {
		t.Fatalf("a clean-named sealed peer was not admitted under posture %s (no refusal on the wire)", srv.PayloadSealPosture())
	}
	if !installed {
		t.Fatalf("RECORD STRIPPED AT ADMISSION: %q was ADMITTED under posture %s but its L3 record is gone",
			composed, srv.PayloadSealPosture())
	}
}

// ---------------------------------------------------------------------------
// C — THE DENY ARM STILL REFUSES AND STILL DROPS (P31-80's teardown kept).
// ---------------------------------------------------------------------------

func TestP3126_DeniedPeerStillRefusedAndDropped(t *testing.T) {
	srv, _, conn, peer := p3126Rig(t, p3126Denied, p3126Denied, false)
	composed := relayedL3ID(p3126Relay, p3126Denied)

	p3126NegotiateAndRegister(t, srv, conn, peer, p3126Denied, p3126ChanC)

	code, reason := p3180AwaitRefusal(conn, p3126Deadl)
	gone := p3172WaitGone(srv, composed, p3126Deadl)
	t.Logf("C: denyList=[%q] | code=%q recordDropped=%v registered=%v", p3126Denied, code, gone, p2104RegistryHas(srv, composed))
	t.Logf("C: reason=%q", reason)

	if code != RefusalAgentRevoked {
		t.Fatalf("BYPASS: a denylisted sealed peer was answered %q, want %s", code, RefusalAgentRevoked)
	}
	if !strings.Contains(reason, p3126Denied) {
		t.Errorf("the refusal does not name the agent it refused: %q", reason)
	}
	if strings.Contains(reason, "un-nameable arrival") {
		t.Errorf("WRONG ARM: the blind refusal answered a frame whose name WAS readable: %q", reason)
	}
	if p2104RegistryHas(srv, composed) {
		t.Errorf("a refused peer holds a registry row for %q", composed)
	}
	// P31-80's purpose, kept: a refusal must not orphan the record that later
	// answers RELAY_CHANNEL_ALREADY_SEALED for the process life.
	if !gone {
		t.Errorf("ORPHANED KEYS: the deny refusal left record %q installed — the honest peer's next handshake on this link would be refused for the process life", composed)
	}
}
