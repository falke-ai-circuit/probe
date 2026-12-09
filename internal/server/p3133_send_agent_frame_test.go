package server

// P31-131F — the cell that makes the wrapper mapping (and the writer's
// liveness question) load-bearing on the BUSIEST agent-ward path.
//
// THE GAP THIS CLOSES. P31-133 measured `sendAgentFrame` sealing on PRESENCE
// (`rec := s.l3Session(agentID)`) while `sealAgentWard` seals on LIVENESS
// (`l3SessionLiveFor(key, l3OwnerOf(peer.l3Transport()))`). Every command the
// server sends an agent flows through sendAgentFrame (writeEncryptedJSON and
// its six production callers, plus two refusals and the direct pong), so the
// wrong resolver sat on the widest path in the process while the correct one
// was reached only from the refusal doors.
//
// THE PEER THIS CELL MODELS needs no death and no residue: a direct agent
// re-handshakes on a fresh socket and the direct path OVERWRITES its record by
// design (recordL3Session vs recordL3SessionIfAbsent), so between the
// replacement and the predecessor's death — the update-promotion window,
// server_ws.go:65, updatePromotionKillDelay = 3s — the record names connB
// while connA is still an admitted, still-reading socket for the same id.
// connA holds the fleet posture key; it never held connB's L3 keys.
//
// THE ASSERTIONS ARE THE RECIPIENT'S QUESTION, not the server's intent: which
// key OPENS the bytes. A frame that parses as L3 proves nothing (any AES-GCM
// ciphertext's first eight bytes read as a seq); a frame that opens under a key
// the peer does not hold is a link kill, because the agent opens L3 FIRST with
// no fleet fallback (internal/agent/agent.go openInboundFrame, pinned by
// TestP3167_NoFleetFallbackAfterRecord).
//
// MUTANTS (both measured, both reverted):
//
//	RED at aa11c14   sendAgentFrame on presence — connA's frame goes out under
//	                 connB's record at connB's next seq, and connA cannot open
//	                 it.
//	RED under M-B2   sealAgentWard's L3 arm selected on l3Session(key): the
//	                 same frame, the same unreadable bytes, one layer up.
//
// The cell also PINS l3OwnerOf's *directConn branch (agent_ward.go:122-127),
// which had no production caller while sendAgentFrame was un-migrated: the
// record's owner is the RAW socket the handshake installed, while every
// agent-ward write is handed the *directConn wrapper. Assertion 1 is that
// branch honoured (wrapper → owner socket → L3); assertion 2 is the branch
// refusing a wrapper around a different socket (→ fleet). Delete the branch
// and assertion 1 goes RED: the whole direct leg reads as "not mine".

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/crypto"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// p3133SocketPair returns BOTH ends of one real upgraded WebSocket: the
// server-side *websocket.Conn (the value directHandshakeRecords installs as a
// record's owner, and the socket a *directConn wraps) and the client-side conn
// the cell reads the agent-ward bytes from. Real sockets, because the point is
// the OWNER TOKEN's identity — a stub Conn would prove the mapping on a value
// the product never stores.
func p3133SocketPair(t *testing.T) (srvSide, cliSide *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	up := &websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		accepted <- c
		// Hold this side open for the cell's duration: the read is what keeps
		// the socket live rather than merely allocated.
		for {
			if _, _, rerr := c.ReadMessage(); rerr != nil {
				return
			}
		}
	}))
	t.Cleanup(ts.Close)

	cli, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial p3133 socket: %v", err)
	}
	t.Cleanup(func() { cli.Close() })

	select {
	case srv := <-accepted:
		return srv, cli
	case <-time.After(5 * time.Second):
		t.Fatalf("p3133 socket was never upgraded — the fixture, not the code under test, is broken")
		return nil, nil
	}
}

// p3133ReadFrame reads the next frame the client side received — the bytes the
// server actually put on the wire.
func p3133ReadFrame(t *testing.T, cli *websocket.Conn) []byte {
	t.Helper()
	_ = cli.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := cli.ReadMessage()
	if err != nil {
		t.Fatalf("read agent-ward frame: %v", err)
	}
	return data
}

func TestP3133_SendAgentFrameLiveOtherTransport(t *testing.T) {
	const id = "p3133-live-other"

	// Two live sockets for ONE agent id. connB is the transport the record
	// names (the newest handshake); connA is the admitted predecessor the
	// update-promotion window has not killed yet — still reading, still served.
	rawB, cliB := p3133SocketPair(t)
	rawA, cliA := p3133SocketPair(t)

	srv := NewServer("", "test-token", t.TempDir()+"/registry.json")
	srv.SetE2E("test-token", true) // the shipped default for E2E: active
	srv.recordL3Session(id, p3156Keys(t), 0, "", rawB)

	// FIXTURE: the record must be live for B and NOT for A. Without both
	// halves this cell would measure something else.
	if rec := srv.l3SessionLiveFor(id, rawB); rec == nil {
		t.Fatalf("FIXTURE: record is not live for its own transport — this cell needs a real owner")
	}
	if rec := srv.l3SessionLiveFor(id, rawA); rec != nil {
		t.Fatalf("FIXTURE: record claims connA — the case needs a record connA does not own")
	}

	// The wrapper the arrival path actually hands the writer (server_ws.go
	// newDirectConn): the record's owner is the RAW socket, every later
	// agent-ward write carries the *directConn.
	dcB := newDirectConn(rawB, &sync.Mutex{})
	dcA := newDirectConn(rawA, &sync.Mutex{})

	rec := srv.l3Session(id)
	if rec == nil {
		t.Fatalf("FIXTURE: no record installed")
	}
	mgr := crypto.NewManager("test-token", true)

	// ---- assertion 1: the record's OWNER (through the wrapper) gets L3 ----
	// l3OwnerOf's branch doing its job: wrapper → raw socket → the record's
	// owner token. Without that branch this frame is sealed under the fleet
	// key and does not open under the record — the whole direct leg misread.
	if err := srv.sendAgentFrame(id, dcB, protocol.Envelope{Type: "pong"}); err != nil {
		t.Fatalf("sendAgentFrame(dcB): %v", err)
	}
	frameB := p3133ReadFrame(t, cliB)

	seqB, serrB := session.L3FrameSeq(frameB)
	if serrB != nil {
		t.Fatalf("connB's pong is not L3-framed (%v) — l3OwnerOf did not map the wrapper onto the record's owning socket, so the direct leg fell to the fleet arm", serrB)
	}
	if _, oerr := session.OpenL3(rec.keys.ServerKey(), rec.aadID, rec.channelID, seqB,
		session.DirS2C, session.L3OriginServer, frameB); oerr != nil {
		t.Fatalf("connB's pong does not open under the record it negotiated: %v — the l3OwnerOf branch is missing or not applied on this path", oerr)
	}
	if _, ferr := mgr.Decrypt(frameB); ferr == nil {
		t.Fatalf("connB's pong opened under the FLEET key — an L3-holding peer cannot read that; wrong arm for the owner")
	}
	outAfterB := rec.outSeq
	if outAfterB != 1 {
		t.Fatalf("record outSeq = %d after one L3 frame, want 1", outAfterB)
	}

	// ---- assertion 2: the OTHER live socket gets the FLEET key ----
	// THE DEFECT. connA holds the posture key and never held connB's L3 keys,
	// so the only frame it can open is the fleet-sealed one. Presence seals it
	// under connB's record at the next seq; liveness must not.
	if err := srv.sendAgentFrame(id, dcA, protocol.Envelope{Type: "pong"}); err != nil {
		t.Fatalf("sendAgentFrame(dcA): %v", err)
	}
	frameA := p3133ReadFrame(t, cliA)

	if _, oerr := session.OpenL3(rec.keys.ServerKey(), rec.aadID, rec.channelID, outAfterB+1,
		session.DirS2C, session.L3OriginServer, frameA); oerr == nil {
		t.Fatalf("connA's pong OPENED under connB's record at seq %d — presence-not-liveness: the frame is sealed for a transport standing on another socket, and connA cannot read the answer to its own pong (agent.go: no fleet fallback after a record, so the tag failure kills the link)", outAfterB+1)
	}
	plain, derr := mgr.Decrypt(frameA)
	if derr != nil {
		t.Fatalf("connA's pong does not open under the posture key it holds: %v — the peer is handed a frame it cannot open", derr)
	}
	var env protocol.Envelope
	if uerr := json.Unmarshal(plain, &env); uerr != nil || env.Type != "pong" {
		t.Fatalf("connA's fleet-sealed frame is not the pong that was sent: %v (%q)", uerr, plain)
	}

	// Seq accounting: exactly ONE L3 frame was authored (connB's). A frame
	// allocated for connA would burn a seq on a ledger nobody reads.
	if rec.outSeq != outAfterB {
		t.Fatalf("record outSeq moved %d → %d across the foreign-transport send — a seq was allocated under a record whose transport was not on the socket (presence arm)", outAfterB, rec.outSeq)
	}
}
