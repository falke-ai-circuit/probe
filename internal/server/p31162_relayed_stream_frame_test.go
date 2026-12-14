package server

// P31-162 — a relayed agent's screen frames must be STORED and SERVED.
//
// Measured at HEAD (P31-156 / P31-156R): a relayed stream did POST
// .../stream-start (200, agent-minted stream_id) and then GET .../stream-frame
// answered 404 NO_FRAME indefinitely, while exec through the same id returned
// in 45 ms. Frames DID cross the relay unfiltered; the only writer of
// last_stream_frame was the direct arm (server_ws.go:912-914), and the relayed
// dispatcher (relay_ws.go processAgentMessage) had no stream_data arm — so a
// relayed frame fell through to default, was stored as a MESSAGE under
// msg_<millis> (a per-second base64 JPEG under the relayed id) and left the key
// handleV1StreamFrame reads (api_v1_transfer.go:389) empty forever.
//
// Cells:
//   C1  TestP31162_RelayedStreamFrameStoredAndServed — a relayed stream_data
//       sets last_stream_frame for the relayed id AND a subsequent
//       GET /stream-frame serves that frame.
//       Mutation: delete the case arm -> FAIL.
//   C2  TestP31162_RelayedStreamFrameNotAMessage — after the same frame, no
//       msg_<millis> key exists for that agent (a frame is not a message).
//       Mutation: `fallthrough` from the new arm -> C1 stays green, C2 FAILs.
//   C3  TestP31162_DirectStreamFrameUnchanged — the DIRECT arm still stores and
//       serves a frame; the relay fix must not have moved the direct path.
//       (No stream_data test existed at this base, so this cell is provisioned
//       here rather than inherited.)

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

const (
	p31162RelayID = "p31162-fwd"
	p31162Magic   = byte(0x77)
	p31162ChanID  = uint32(11)
	p31162Bare    = "p31162-win"
)

// p31162Frame is one frame in the shape the agent actually sends
// (protocol.StreamDataParams, marshalled into Envelope.Result).
func p31162Frame() []byte {
	b, _ := json.Marshal(protocol.StreamDataParams{
		StreamID:  "str-p31162",
		Frame:     "QUJDREVG", // base64 payload, value irrelevant to the route
		Width:     64,
		Height:    48,
		SeqNum:    1,
		Timestamp: 1700000000000,
	})
	return b
}

// p31162RelayedRig registers a relay + one channel with an agent_info and
// returns the server with the composed id the frame must land under.
func p31162RelayedRig(t *testing.T) (*Server, string, *websocket.Conn, func()) {
	t.Helper()
	srv, ts, cleanup := p2104Server(t)
	conn := p3120RelayRegistration(t, ts, p31162Magic, p31162RelayID)
	p3120OpenChannel(t, conn, p31162Magic, p31162ChanID, p31162Bare)
	composed := relayIDPrefix + p31162RelayID + "/" + p31162Bare
	p2104Wait(t, "relayed registration of "+composed, func() bool { return p2104RegistryHas(srv, composed) })
	return srv, composed, conn, func() {
		conn.Close()
		cleanup()
	}
}

// p31162SendRelayed writes one stream_data frame on the relayed channel.
func p31162SendRelayed(t *testing.T, conn *websocket.Conn, frame []byte) {
	t.Helper()
	env, _ := json.Marshal(protocol.Envelope{ID: "frame-1", Type: protocol.TypeStreamData, Result: frame})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(p31162Magic, p31162ChanID, env)); err != nil {
		t.Fatalf("send relayed stream_data: %v", err)
	}
}

// p31162Memories snapshots an agent's session memory under the manager's lock
// (the relay read loop is a different goroutine).
func p31162Memories(srv *Server, agentID string) map[string]string {
	srv.sessions.mu.RLock()
	defer srv.sessions.mu.RUnlock()
	out := map[string]string{}
	if ctx, ok := srv.sessions.sessions[agentID]; ok {
		for _, m := range ctx.Memories {
			out[m.Key] = m.Value // last write wins, which is what GetMemory answers
		}
	}
	return out
}

// p31162MessageRows lists msg_<millis> keys — the memory-bloat the unit removes.
func p31162MessageRows(srv *Server, agentID string) []string {
	var rows []string
	for k := range p31162Memories(srv, agentID) {
		if strings.HasPrefix(k, "msg_") {
			rows = append(rows, k)
		}
	}
	return rows
}

// p31162SettleNegative watches for a msg_ row for a bounded window and reports
// whether one appeared. A plain "read immediately after the frame landed" would
// race the same goroutine's follow-up write, so a mutation that reintroduces the
// write could survive on timing rather than on behaviour.
func p31162SettleNegative(srv *Server, agentID string) []string {
	deadline := time.Now().Add(400 * time.Millisecond)
	for {
		if rows := p31162MessageRows(srv, agentID); len(rows) > 0 {
			return rows
		}
		if time.Now().After(deadline) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// p31162StreamFrame performs the poll the operator (and the UI) performs.
func p31162StreamFrame(t *testing.T, srv *Server, agentID string) (int, map[string]interface{}) {
	t.Helper()
	// A relayed id carries slashes; the live route was measured with the id
	// percent-encoded ('relay%2F...'), which is how ServeMux keeps it one
	// segment.
	req := httptest.NewRequest("GET", "/api/v1/agents/"+url.PathEscape(agentID)+"/stream-frame", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Body)
	var env struct {
		OK   bool                   `json:"ok"`
		Data map[string]interface{} `json:"data"`
	}
	if code := rec.Code; code == http.StatusOK {
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("served frame is not JSON: %v (%q)", err, body)
		}
		if !env.OK || env.Data == nil {
			t.Fatalf("served frame is not an ok envelope: %q", body)
		}
	}
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	return rec.Code, env.Data
}

// TestP31162_RelayedStreamFrameStoredAndServed is C1.
func TestP31162_RelayedStreamFrameStoredAndServed(t *testing.T) {
	srv, composed, conn, cleanup := p31162RelayedRig(t)
	defer cleanup()

	frame := p31162Frame()
	p31162SendRelayed(t, conn, frame)

	// Stored under the relayed agent id, verbatim: the frame IS env.Result.
	p2104Wait(t, "last_stream_frame for "+composed, func() bool {
		return srv.sessions.GetMemory(composed, "last_stream_frame") != ""
	})
	if got := srv.sessions.GetMemory(composed, "last_stream_frame"); got != string(frame) {
		t.Fatalf("last_stream_frame is not the frame's own JSON:\n got %q\nwant %q", got, string(frame))
	}

	// And a subsequent read serves it, in the direct path's shape.
	code, data := p31162StreamFrame(t, srv, composed)
	if code != http.StatusOK {
		t.Fatalf("GET /stream-frame for a live relayed stream answered %d, want 200", code)
	}
	if data["stream_id"] != "str-p31162" || data["frame"] != "QUJDREVG" {
		t.Fatalf("served frame lost its fields: %v", data)
	}
}

// TestP31162_RelayedStreamFrameNotAMessage is C2: a frame must not be written
// into session memory as a message.
func TestP31162_RelayedStreamFrameNotAMessage(t *testing.T) {
	srv, composed, conn, cleanup := p31162RelayedRig(t)
	defer cleanup()

	// Land the frame first so the assertion is about the arm's disposition, not
	// about a frame that never arrived.
	p31162SendRelayed(t, conn, p31162Frame())
	p2104Wait(t, "last_stream_frame for "+composed, func() bool {
		return srv.sessions.GetMemory(composed, "last_stream_frame") != ""
	})

	if rows := p31162SettleNegative(srv, composed); len(rows) > 0 {
		t.Fatalf("a relayed stream_data was stored as a MESSAGE: %v", rows)
	}
	if typ := srv.sessions.GetMemory(composed, "last_msg_type"); typ == protocol.TypeStreamData {
		t.Fatalf("a relayed stream_data was recorded as the last message type (a frame is not a message)")
	}
}

// TestP31162_DirectStreamFrameUnchanged is C3: the direct arm (server_ws.go
// :912-914) still stores and serves, over a real direct websocket.
func TestP31162_DirectStreamFrameUnchanged(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const name = "p31162-direct"
	conn := p2104DialAgent(t, ts, name)
	defer conn.Close()
	p2104Wait(t, "direct registration of "+name, func() bool { return p2104RegistryHas(srv, name) })

	frame := p31162Frame()
	env, _ := json.Marshal(protocol.Envelope{ID: "frame-direct-1", Type: protocol.TypeStreamData, Result: frame})
	if err := conn.WriteMessage(websocket.TextMessage, env); err != nil {
		t.Fatalf("send direct stream_data: %v", err)
	}

	p2104Wait(t, "direct last_stream_frame", func() bool {
		return srv.sessions.GetMemory(name, "last_stream_frame") != ""
	})
	if got := srv.sessions.GetMemory(name, "last_stream_frame"); got != string(frame) {
		t.Fatalf("direct arm stored %q, want the frame JSON %q", got, string(frame))
	}

	code, data := p31162StreamFrame(t, srv, name)
	if code != http.StatusOK {
		t.Fatalf("direct GET /stream-frame answered %d, want 200", code)
	}
	if data["stream_id"] != "str-p31162" {
		t.Fatalf("direct served frame lost stream_id: %v", data)
	}
}
