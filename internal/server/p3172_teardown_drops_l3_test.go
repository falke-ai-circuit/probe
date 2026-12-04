package server

// P31-72 — TEARDOWN MUST DROP THE L3 RECORD, ON BOTH TRANSPORTS (P31-68 B4).
//
// A record that outlives its socket keeps a plaintext row labelled v1, lets a
// reconnecting socket inherit a counter it never earned, and forces a
// legitimate reconnect to be refused by its own ghost. Two halves were
// measured at 9282ed9:
//
//	B4a  the RELAYED teardown (relay_ws.go `case "channel_close":`) tears down
//	     the channel map, the exchange, the conns/connWriteMu entries, the
//	     route, the link counter, the registry row, the session context and the
//	     token expiry — and never calls dropL3Session. The direct teardown
//	     (server_ws.go:661) does, with that exact rationale in its comment.
//	B4b  the DIRECT handshake passes only recordL3 (agent_sec.go:352-359),
//	     so when the exchange records the session and then fails to write the
//	     ack (M9), the record stays installed with nothing behind it. The
//	     relayed twin (relay_sec.go:450-457) passes dropL3 as well.
//
// THE CELLS, and the order matters because two of them are opposite arms:
//
//	TestP3172_ChannelCloseDropsL3Record        the acceptance cell: after
//	    channel_close on a negotiated, registered relayed channel, the record
//	    under the COMPOSED id is gone. RED at 9282ed9 before the fix.
//	TestP3172_ReconnectAfterCloseStillWorks    THE CONTROL. The same agent
//	    reconnects on a NEW channel after channel_close and is ADMITTED. This
//	    is also the defect's own symptom: with the stale record left behind,
//	    the second handshake is refused RELAY_CHANNEL_ALREADY_SEALED by its
//	    late self (P31-62 defect 4). A fix that drops too much fails here.
//	TestP3172_DirectFailedAckLeavesNoRecord    the M9 arm on the direct path:
//	    the record IS installed when the ack write fails, and must be gone
//	    afterwards.
//
// THE RIGS ARE THE EXISTING ONES. Cell 1 and 2 speak the relay's own wire
// through P31-64/P31-69's synthetic relay (p3164DialRelay / p3164OpenChannel /
// p3164Send) against the E2E-active server (p2312StartWSServer), with P31-69's
// peer deriving the keys exactly as both shipped ends do. Cell 3 drives the
// production records helper over a §4.1 transport whose second write (the
// sec_sealed ack) fails — the M9 shape — because a socket-level ack failure
// depends on RST timing and would be a flake, not a measurement.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

const (
	p3172RelayID = "p3172-r1"
	p3172Bare    = "p3172-peer"
	p3172Minter  = "srv-p3172"
	p3172ChanID  = uint32(72)
	p3172Chan2   = uint32(73)
)

// p3172WaitGone polls the L3 map until the id has no record, and reports
// whether it went away inside the window. The drop is written by the read
// loop (asynchronously), so a single sample would read the window between the
// control frame's arrival and the teardown.
func p3172WaitGone(srv *Server, id string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if srv.l3Session(id) == nil {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return srv.l3Session(id) == nil
}

// p3172Negotiate runs the sealed exchange on one relayed channel and returns
// the payload keys the peer derived.
func p3172Negotiate(t *testing.T, conn *websocket.Conn, peer *p3169Peer, agentID string, chanID uint32) *session.L3RoleKeys {
	t.Helper()
	p3164Send(t, conn, chanID, p3169SealedHello(t, peer, agentID))
	frame, ok := p3169NextChannelFrame(t, conn, chanID, 5*time.Second)
	if !ok {
		t.Fatalf("FIXTURE: the endpoint wrote no sec_challenge on channel %d", chanID)
	}
	challenge := p3169DecodeFleet(t, frame)
	if challenge.Type != secFrameChallenge {
		t.Fatalf("FIXTURE: endpoint answered %q, want sec_challenge", challenge.Type)
	}
	keys := p3169FinishHandshake(t, conn, peer, agentID, chanID, challenge)
	if frame, ok := p3169NextChannelFrame(t, conn, chanID, 5*time.Second); !ok {
		t.Fatalf("FIXTURE: the endpoint wrote no sec_sealed on channel %d", chanID)
	} else if env := p3169DecodeFleet(t, frame); env.Type != secFrameSealed {
		t.Fatalf("FIXTURE: endpoint's terminal frame is %q, want sec_sealed", env.Type)
	}
	return keys
}

// p3172Register sends the registration L3-sealed under the keys the exchange
// derived — the shape P31-65 shipped, seq 1, AAD = the bare name.
func p3172Register(t *testing.T, conn *websocket.Conn, keys *session.L3RoleKeys, agentID string, chanID uint32) {
	t.Helper()
	if keys == nil {
		t.Fatalf("FIXTURE: no L3 keys for %q — the exchange did not complete", agentID)
	}
	sealed, err := session.SealL3(keys.AgentKey(), agentID, 0, 1,
		session.DirC2S, session.L3OriginAgent, p3161AgentInfo(agentID))
	if err != nil {
		t.Fatalf("seal the relayed registration: %v", err)
	}
	p3164Send(t, conn, chanID, sealed)
}

// p3172SendClose writes the relay's channel_close control frame. It goes on
// channel 0 (the link's control channel), exactly as internal/relay sends it.
func p3172SendClose(t *testing.T, conn *websocket.Conn, relayID string, chanID uint32) {
	t.Helper()
	ctrl, _ := json.Marshal(map[string]interface{}{
		"type":       "channel_close",
		"channel_id": chanID,
		"relay_id":   relayID,
	})
	if err := conn.WriteMessage(websocket.BinaryMessage, makeRelayFrame(p3164Magic, 0, ctrl)); err != nil {
		t.Fatalf("channel_close for channel %d: %v", chanID, err)
	}
}

// p3172NextChannelOrRefusal reads server→relay frames until either a frame on
// chanID (the exchange's answer) or a channel-0 forward_refused arrives, and
// reports which. It is the reader cell 2 needs: on the defect the reconnect is
// answered by a refusal on the control channel, NOT by the sec_challenge the
// cell expects, so a reader that only looked at chanID would report a timeout
// and hide the cause.
func p3172NextChannelOrRefusal(t *testing.T, conn *websocket.Conn, chanID uint32, d time.Duration) (payload []byte, refusalCode string, refusalReason string) {
	t.Helper()
	seen, _ := p3164Await(t, conn, d, func(f p3164Frame) bool {
		if f.channel == chanID {
			return true
		}
		if f.channel != 0 {
			return false
		}
		var ctrl struct {
			Type string `json:"type"`
		}
		return json.Unmarshal(f.payload, &ctrl) == nil && ctrl.Type == "forward_refused"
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

// TestP3172_ChannelCloseDropsL3Record is the acceptance cell (B4a).
//
// MUTATION (run, quoted, reverted in the artefact): remove the dropL3Session
// call from relay_ws.go's channel_close teardown → this cell goes RED with the
// record still installed under the composed id after every other artefact of
// the channel is gone.
func TestP3172_ChannelCloseDropsL3Record(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3172Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3172Bare, err)
	}
	composed := relayedL3ID(p3172RelayID, p3172Bare)

	conn := p3164DialRelay(t, wsURL, p3172RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3172RelayID, p3172ChanID)
	keys := p3172Negotiate(t, conn, peer, p3172Bare, p3172ChanID)
	p3172Register(t, conn, keys, p3172Bare, p3172ChanID)

	// 10s, not 5s: this poll waits on a goroutine across a real socket, and
	// handshake-heavy cells under full-suite load have been measured taking a
	// third of their deadline (the P31-68 baseline note). The assertion is
	// unchanged; only the window a loaded box is allowed to answer in.
	p2108WaitFor(t, 10*time.Second, "the negotiated relayed peer's registration", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	if rec := srv.l3Session(composed); rec == nil {
		t.Fatalf("FIXTURE: no L3 record under %q after a completed handshake and an admitted registration", composed)
	}

	p3172SendClose(t, conn, p3172RelayID, p3172ChanID)

	// TEARDOWN PROOF FIRST. Without this the cell would pass on a channel_close
	// that never ran at all, and would be measuring nothing.
	//
	// The conns entry is the proof, NOT the registry row: Unregister flips a
	// row to inactive and keeps it (a killed agent reads state=down with its
	// last_seen intact rather than vanishing), so a row's presence says
	// nothing about whether teardown ran. The conns entry is deleted by the
	// very block this cell measures, under the P28-14 ownership guard.
	p2108WaitFor(t, 5*time.Second, "channel_close to release the conns entry for "+composed, func() bool {
		srv.mu.RLock()
		_, conned := srv.conns[composed]
		srv.mu.RUnlock()
		return !conned
	})

	if !p3172WaitGone(srv, composed, 2*time.Second) {
		rec := srv.l3Session(composed)
		t.Fatalf("P31-68 B4a: the L3 record for %q SURVIVED channel_close — aadID=%q channelID=%d. "+
			"Every other artefact of the channel was torn down (conns entry, route, link counter, session context, token expiry) and the payload keys were not: "+
			"a later socket under this id inherits a counter it never earned and the row keeps reading v1 with no transport behind it",
			composed, rec.aadID, rec.channelID)
	}
}

// TestP3172_ReconnectAfterCloseStillWorks is THE CONTROL, and it is also the
// defect's second symptom.
//
// With the record left behind, the SAME agent's reconnect is refused
// RELAY_CHANNEL_ALREADY_SEALED by its own stale record before it can register:
// recordRelayedL3Session refuses a collision because two channels claiming one
// composed id on one link would reset a live channel's keys and ledger. After
// channel_close the first channel is not live, so its record has no defence
// left to offer — only a ghost to be refused by.
//
// This cell is what stops a fix that drops too much: it asserts the reconnect
// is ADMITTED (sec_sealed answered, registry row present, record installed).
func TestP3172_ReconnectAfterCloseStillWorks(t *testing.T) {
	srv, wsURL := p2312StartWSServer(t)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3172Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3172Bare, err)
	}
	composed := relayedL3ID(p3172RelayID, p3172Bare)

	conn := p3164DialRelay(t, wsURL, p3172RelayID, srv)
	p3164OpenChannel(t, conn, srv, p3172RelayID, p3172ChanID)
	keys := p3172Negotiate(t, conn, peer, p3172Bare, p3172ChanID)
	p3172Register(t, conn, keys, p3172Bare, p3172ChanID)
	p2108WaitFor(t, 5*time.Second, "the first channel's registration", func() bool {
		return p2104RegistryHas(srv, composed)
	})

	p3172SendClose(t, conn, p3172RelayID, p3172ChanID)
	p2108WaitFor(t, 5*time.Second, "the first channel to be torn down", func() bool {
		srv.mu.RLock()
		_, conned := srv.conns[composed]
		srv.mu.RUnlock()
		return !conned
	})

	// THE RECONNECT: same link, same bare name, a NEW channel — the shape a
	// relayed agent produces after its channel drops.
	p3164OpenChannel(t, conn, srv, p3172RelayID, p3172Chan2)
	p3164Send(t, conn, p3172Chan2, p3169SealedHello(t, peer, p3172Bare))

	payload, code, reason := p3172NextChannelOrRefusal(t, conn, p3172Chan2, 5*time.Second)
	if code != "" {
		t.Fatalf("P31-62 defect 4: the reconnecting channel %d was REFUSED %s (%q) — the refusal came from the CLOSED channel's L3 record, "+
			"which outlived the transport that negotiated it; the peer is being turned away by its own ghost", p3172Chan2, code, reason)
	}
	if payload == nil {
		t.Fatalf("P31-68 B4a: the reconnecting channel %d was answered by NOTHING within 5s — neither a sec_challenge nor a named refusal", p3172Chan2)
	}
	challenge := p3169DecodeFleet(t, payload)
	if challenge.Type != secFrameChallenge {
		t.Fatalf("the reconnecting channel was answered %q, want sec_challenge", challenge.Type)
	}
	keys2 := p3169FinishHandshake(t, conn, peer, p3172Bare, p3172Chan2, challenge)
	if payload, code, reason = p3172NextChannelOrRefusal(t, conn, p3172Chan2, 5*time.Second); code != "" || payload == nil {
		t.Fatalf("the reconnect's finish was answered by the refusal %s (%q) instead of sec_sealed", code, reason)
	} else if env := p3169DecodeFleet(t, payload); env.Type != secFrameSealed {
		t.Fatalf("the reconnect's exchange ended on %q, want sec_sealed", env.Type)
	}

	p3172Register(t, conn, keys2, p3172Bare, p3172Chan2)
	p2108WaitFor(t, 5*time.Second, "the reconnected peer's registration", func() bool {
		return p2104RegistryHas(srv, composed)
	})
	if rec := srv.l3Session(composed); rec == nil {
		t.Fatalf("the reconnected peer registered but holds no L3 record under %q — dropping the stale record must not drop the new one", composed)
	}
	t.Logf("after channel_close the same agent reconnected on channel %d and was ADMITTED (record re-installed under %q)", p3172Chan2, composed)
}

// p3172AckFailIO is a §4.1 transport that behaves like the direct socket for
// the two frames the exchange needs and FAILS on the ack write — M9's shape.
//
// It speaks the peer side of the transcript (sign T with the pinned K2) and
// records whether the L3 record was already installed at the moment the ack
// write was attempted, so the cell can prove the leak it measures is "record
// written, transport could not be completed" and not "the record never landed".
type p3172AckFailIO struct {
	peer    *p3169Peer
	agentID string
	srv     *Server

	writes      int
	finish      []byte
	recordAtAck bool
}

var errP3172AckWrite = errors.New("p3172: injected sec_sealed write failure")

func (io *p3172AckFailIO) writeEnvelope(env protocol.Envelope) error {
	io.writes++
	switch io.writes {
	case 1: // sec_challenge — the peer answers with its own sec_finish
		var ch struct {
			ServerID string `json:"server_id"`
			EphS     string `json:"eph_s"`
			SNonce   string `json:"snonce"`
		}
		if err := json.Unmarshal(env.Result, &ch); err != nil {
			return err
		}
		ephS, err := base64.StdEncoding.DecodeString(ch.EphS)
		if err != nil {
			return err
		}
		snonce, err := base64.StdEncoding.DecodeString(ch.SNonce)
		if err != nil {
			return err
		}
		transcript, err := session.BuildTranscript(session.TranscriptInput{
			MinterID: p3172Minter,
			AgentID:  io.agentID,
			ServerID: ch.ServerID,
			EphA:     io.peer.eph.PublicKey().Bytes(),
			EphS:     ephS,
			CNonce:   io.peer.cnonce,
			SNonce:   snonce,
		})
		if err != nil {
			return err
		}
		sig, err := io.peer.ident.Sign(transcript)
		if err != nil {
			return err
		}
		finish, err := json.Marshal(protocol.Envelope{
			Type: secFrameFinish,
			Result: json.RawMessage(mustMarshalRaw(map[string]interface{}{
				"type":  secFrameFinish,
				"sig_a": base64.StdEncoding.EncodeToString(sig),
			})),
		})
		if err != nil {
			return err
		}
		io.finish = finish
		return nil
	case 2: // sec_sealed — the ack. THE FAILURE M9 DESCRIBES.
		io.recordAtAck = io.srv.l3Session(io.agentID) != nil
		return errP3172AckWrite
	default:
		return nil
	}
}

func (io *p3172AckFailIO) readEnvelope() ([]byte, error) {
	if io.finish == nil {
		return nil, errors.New("p3172: no sec_finish was built")
	}
	return io.finish, nil
}

// TestP3172_DirectFailedAckLeavesNoRecord is the B4b cell (M9) on the DIRECT
// path.
//
// The exchange installs the payload record and THEN writes the ack. When that
// write fails the record must go with the record it came from — the relayed
// twin has done so since P31-64 (relay_sec.go:456); the direct twin passed no
// dropL3 at all, so a failed ack left keys under an id whose socket never
// finished negotiating. That is the source P31-71's floor defends against, and
// this cell removes it.
//
// MUTATION (run, quoted, reverted in the artefact): remove the dropL3 line
// from directHandshakeRecords → this cell goes RED with the record installed.
func TestP3172_DirectFailedAckLeavesNoRecord(t *testing.T) {
	srv, _, cleanup := p3110Server(t)
	defer cleanup()

	peer := p3169NewPeer(t)
	if err := srv.SetAgentSecPin(p3172Bare, peer.ident.Pub); err != nil {
		t.Fatalf("pin K2 for %q: %v", p3172Bare, err)
	}

	hello := secHelloFrame{
		Type:     secFrameHello,
		V:        1,
		MinterID: p3172Minter,
		AgentID:  p3172Bare,
		EphA:     base64.StdEncoding.EncodeToString(peer.eph.PublicKey().Bytes()),
		CNonce:   base64.StdEncoding.EncodeToString(peer.cnonce),
		AgentPub: base64.StdEncoding.EncodeToString(peer.ident.Pub),
	}

	// THE PRODUCTION RECORDS. Not a copy: directHandshakeRecords is the same
	// value negotiateSealedHandshake hands the exchange, so what this cell
	// measures is what the direct arrival does.
	recs := srv.directHandshakeRecords(nil, hello)
	io := &p3172AckFailIO{peer: peer, agentID: p3172Bare, srv: srv}

	if _, err := srv.negotiateSealedHandshakeOver(io, hello, "", recs); err == nil {
		t.Fatal("FIXTURE: the injected ack write failure did not surface — the exchange reported success")
	} else if !errors.Is(err, errP3172AckWrite) {
		t.Fatalf("FIXTURE: the exchange failed with %v, want the injected ack write error", err)
	}
	if io.writes != 2 {
		t.Fatalf("FIXTURE: the exchange wrote %d frames, want 2 (sec_challenge, sec_sealed)", io.writes)
	}
	if !io.recordAtAck {
		t.Fatalf("FIXTURE: no L3 record was installed when the ack write failed — this cell needs the M9 shape (record written, ack failed), not an earlier refusal")
	}

	if rec := srv.l3Session(p3172Bare); rec != nil {
		t.Fatalf("P31-68 B4b/M9: the L3 record for %q SURVIVED a failed sec_sealed write — aadID=%q channelID=%d. "+
			"The peer never learned the session was sealed, so it will seal nothing with these keys: the record is a plaintext row labelled v1 "+
			"with no negotiated transport behind it (the relayed twin drops it at relay_sec.go:456)", p3172Bare, rec.aadID, rec.channelID)
	}
}
