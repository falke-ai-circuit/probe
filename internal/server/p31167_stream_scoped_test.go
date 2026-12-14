package server

// P31-167 — screen frames are keyed per STREAM, not per agent.
//
// Measured (P31-164R F1, live): the relayed arm stored every frame under the
// agent-scoped key `last_stream_frame`, so when two streams ran on one agent
// the second overwrote the first and GET /stream-frame served whichever wrote
// last — the reviewer saw a stale stream win 2 of 6 polls against the fresh
// one. The frame itself already names its stream (protocol.StreamDataParams.
// StreamID), so the store had the discriminator and did not use it.
//
// Cells:
//   C1  TestP31167_TwoStreamsDistinctFrames — the frame for stream A lands
//       under `stream_frame:<A>` and B's under `stream_frame:<B>`; the
//       agent-level key is written only while ONE stream is live.
//   C2  (same test) A (quality 30) and B (quality 90) on one agent, polled
//       interleaved: A always serves the low-quality payload, B the high, no
//       swap across three rounds.
//   C3  TestP31167_StopIsolation — stop A, B still serves; stop B, both
//       stream ids answer the typed NO_FRAME, never a stale frame.
//   C4  red-before-green: the C1/C2 assertions are what the pre-fix code fails
//       (no per-stream key; the agent-level key holds the last writer).
//   C6  no msg_<millis> rows for either stream.

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// The key shape under test, stated here as literals so this file compiles
// against the pre-fix code and the red is a BEHAVIOUR failure, not a build one.
const (
	p31167FrameKeyPrefix = "stream_frame:"
	p31167LegacyKey      = "last_stream_frame"
	p31167AmbiguousCode  = "AMBIGUOUS_STREAM"
)

func p31167Key(streamID string) string { return p31167FrameKeyPrefix + streamID }

// p31167Frame is one frame in the shape the agent sends: the stream id is in
// the payload, which is what the store must key on.
func p31167Frame(streamID string, seq, payloadLen int) []byte {
	b, _ := json.Marshal(protocol.StreamDataParams{
		StreamID:  streamID,
		Frame:     base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{byte('A' + seq%26)}, payloadLen)),
		Width:     640,
		Height:    480,
		SeqNum:    seq,
		Timestamp: 1700000000000 + int64(seq),
	})
	return b
}

func p31167StreamIDOf(frameJSON string) string {
	var p protocol.StreamDataParams
	if json.Unmarshal([]byte(frameJSON), &p) != nil {
		return ""
	}
	return p.StreamID
}

func p31167PayloadLen(frameJSON string) int {
	var p protocol.StreamDataParams
	if json.Unmarshal([]byte(frameJSON), &p) != nil {
		return -1
	}
	raw, err := base64.StdEncoding.DecodeString(p.Frame)
	if err != nil {
		return -1
	}
	return len(raw)
}

func p31167Seq(frameJSON string) int {
	var p protocol.StreamDataParams
	if json.Unmarshal([]byte(frameJSON), &p) != nil {
		return -1
	}
	return p.SeqNum
}

func p31167Hash(frameJSON string) string {
	var p protocol.StreamDataParams
	_ = json.Unmarshal([]byte(frameJSON), &p)
	sum := sha256.Sum256([]byte(p.Frame))
	return fmt.Sprintf("%x", sum[:6])
}

// p31167Agent is a live direct agent: it answers the control commands the
// operator API forwards (stream_begin mints a stream id, stream_end answers
// stopped) and lets the test push frames on the same websocket.
type p31167Agent struct {
	conn *websocket.Conn

	// wmu serialises writes: the test goroutine pushes frames while the
	// responder goroutine answers forwarded commands, and gorilla permits only
	// one writer at a time.
	wmu sync.Mutex

	mu      sync.Mutex
	minted  []string
	stopped []string
}

func (a *p31167Agent) write(mt int, data []byte) error {
	a.wmu.Lock()
	defer a.wmu.Unlock()
	return a.conn.WriteMessage(mt, data)
}

func p31167Dial(t *testing.T, ts *httptest.Server, name string) (*p31167Agent, func()) {
	t.Helper()
	conn := p2104DialAgent(t, ts, name)
	a := &p31167Agent{conn: conn}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var env protocol.Envelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			switch env.Type {
			case protocol.TypeStreamBegin:
				a.mu.Lock()
				sid := fmt.Sprintf("stream-%c", 'A'+len(a.minted))
				a.minted = append(a.minted, sid)
				a.mu.Unlock()
				res, _ := json.Marshal(protocol.ScreenStreamStartResult{StreamID: sid})
				reply, _ := json.Marshal(protocol.Envelope{
					ID: env.ID, Type: protocol.TypeStreamBeginResult, Result: res,
				})
				_ = a.write(websocket.TextMessage, reply)
			case protocol.TypeStreamEnd:
				var p protocol.ScreenStreamStopParams
				_ = json.Unmarshal(env.Params, &p)
				a.mu.Lock()
				a.stopped = append(a.stopped, p.StreamID)
				a.mu.Unlock()
				res, _ := json.Marshal(map[string]interface{}{"stopped": true, "stream_id": p.StreamID})
				reply, _ := json.Marshal(protocol.Envelope{
					ID: env.ID, Type: protocol.TypeStreamEndResult, Result: res,
				})
				_ = a.write(websocket.TextMessage, reply)
			}
		}
	}()
	return a, func() {
		conn.Close()
		<-done
	}
}

// p31167SendFrame writes one stream_data frame the way the agent does.
func (a *p31167Agent) sendFrame(t *testing.T, streamID string, seq, payloadLen int) []byte {
	t.Helper()
	frame := p31167Frame(streamID, seq, payloadLen)
	env, _ := json.Marshal(protocol.Envelope{
		ID:     fmt.Sprintf("frame-%s-%d", streamID, seq),
		Type:   protocol.TypeStreamData,
		Result: frame,
	})
	if err := a.write(websocket.TextMessage, env); err != nil {
		t.Fatalf("send frame for %s: %v", streamID, err)
	}
	return frame
}

// p31167Post performs an operator call the way the UI does.
func p31167Post(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	srv.mux.ServeHTTP(rec, req)
	return rec
}

// p31167StartStream starts a stream over the API and returns the agent-minted
// stream id.
func p31167StartStream(t *testing.T, srv *Server, agentID string, quality int) string {
	t.Helper()
	rec := p31167Post(t, srv, "/api/v1/agents/"+url.PathEscape(agentID)+"/stream-start",
		fmt.Sprintf(`{"display":0,"fps":1,"quality":%d}`, quality))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream-start (quality %d) answered %d: %s", quality, rec.Code, rec.Body.String())
	}
	var out struct {
		OK   bool `json:"ok"`
		Data struct {
			StreamID string `json:"stream_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Data.StreamID == "" {
		t.Fatalf("stream-start (quality %d) did not return a stream id: %s", quality, rec.Body.String())
	}
	return out.Data.StreamID
}

// p31167Poll reads the frame for one stream id, or the bare agent route when
// streamID is empty. It returns the HTTP status, the error code, and the frame
// JSON (empty on a refusal).
func p31167Poll(t *testing.T, srv *Server, agentID, streamID string) (int, string, string) {
	t.Helper()
	path := "/api/v1/agents/" + url.PathEscape(agentID) + "/stream-frame"
	if streamID != "" {
		path += "/" + url.PathEscape(streamID)
	}
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	var env struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("poll %s for %s is not JSON: %q", streamID, agentID, rec.Body.String())
	}
	code := ""
	if env.Error != nil {
		code = env.Error.Code
	}
	if rec.Code == http.StatusOK {
		return rec.Code, code, string(env.Data)
	}
	return rec.Code, code, ""
}

// p31167WaitFrame waits for the store to hold a frame for one stream.
func p31167WaitFrame(t *testing.T, srv *Server, agentID, streamID string) string {
	t.Helper()
	var got string
	p2104Wait(t, "frame for stream "+streamID, func() bool {
		code, _, frame := p31167Poll(t, srv, agentID, streamID)
		if code == http.StatusOK {
			got = frame
			return true
		}
		return false
	})
	return got
}

// TestP31167_TwoStreamsDistinctFrames is C1 + C2: two concurrent streams on one
// agent keep their own frames, and interleaved polls never swap.
func TestP31167_TwoStreamsDistinctFrames(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const agent = "p31167-direct"
	ag, stopAgent := p31167Dial(t, ts, agent)
	defer stopAgent()
	p2104Wait(t, "registration of "+agent, func() bool { return p2104RegistryHas(srv, agent) })

	// Two live streams on the SAME agent: A low quality, B high quality.
	sidA := p31167StartStream(t, srv, agent, 30)
	sidB := p31167StartStream(t, srv, agent, 90)
	if sidA == sidB {
		t.Fatalf("the agent minted the same stream id twice: %q", sidA)
	}

	const lowLen, highLen = 3000, 9000
	hashesA, hashesB := map[string]bool{}, map[string]bool{}

	for seq := 1; seq <= 3; seq++ {
		frameA := ag.sendFrame(t, sidA, seq, lowLen)
		frameB := ag.sendFrame(t, sidB, seq, highLen)

		// The frames are written on one socket in this order, so the store has
		// seen both once it has seen something. On the pre-fix code the
		// agent-level key has by then been overwritten by the second stream —
		// which is the defect the C1 assertion below names.
		p31167Settle(func() bool {
			// Post-fix: both streams own their key. Pre-fix: the agent-level
			// key holds B's frame, i.e. the second writer has landed.
			if srv.sessions.GetMemory(agent, p31167Key(sidA)) == string(frameA) &&
				srv.sessions.GetMemory(agent, p31167Key(sidB)) == string(frameB) {
				return true
			}
			return srv.sessions.GetMemory(agent, p31167LegacyKey) == string(frameB)
		}, 500*time.Millisecond)

		// C1: the store keys each frame by its own stream id.
		if got := srv.sessions.GetMemory(agent, p31167Key(sidA)); got != string(frameA) {
			last := srv.sessions.GetMemory(agent, p31167LegacyKey)
			t.Fatalf("C1: stream A's frame is not keyed by its stream (%s has %d bytes); the agent-level key holds stream %q — the second live stream overwrote the first",
				p31167Key(sidA), len(got), p31167StreamIDOf(last))
		}
		if got := srv.sessions.GetMemory(agent, p31167Key(sidB)); got != string(frameB) {
			t.Fatalf("stream B's frame is not keyed by its stream: key %q holds %q",
				p31167Key(sidB), got[:min(len(got), 40)])
		}

		// C2: interleaved polls, A then B — no swap.
		code, _, gotA := p31167Poll(t, srv, agent, sidA)
		if code != http.StatusOK {
			t.Fatalf("poll A (round %d) answered %d", seq, code)
		}
		code, _, gotB := p31167Poll(t, srv, agent, sidB)
		if code != http.StatusOK {
			t.Fatalf("poll B (round %d) answered %d", seq, code)
		}
		if id := p31167StreamIDOf(gotA); id != sidA {
			t.Fatalf("poll A (round %d) served stream %q — the streams swapped", seq, id)
		}
		if id := p31167StreamIDOf(gotB); id != sidB {
			t.Fatalf("poll B (round %d) served stream %q — the streams swapped", seq, id)
		}
		if got := p31167PayloadLen(gotA); got != lowLen {
			t.Fatalf("stream A (quality 30) served a %d-byte payload, want the %d-byte low-quality one", got, lowLen)
		}
		if got := p31167PayloadLen(gotB); got != highLen {
			t.Fatalf("stream B (quality 90) served a %d-byte payload, want the %d-byte high-quality one", got, highLen)
		}
		hashesA[p31167Hash(gotA)] = true
		hashesB[p31167Hash(gotB)] = true
	}
	if len(hashesA) != 3 || len(hashesB) != 3 {
		t.Fatalf("the payload series did not advance per round: A %d/3, B %d/3 distinct", len(hashesA), len(hashesB))
	}
	for h := range hashesA {
		if hashesB[h] {
			t.Fatalf("stream A and stream B served the same payload hash %s", h)
		}
	}

	// The agent-level key is the single-stream fallback only: with two live
	// streams it must not be the frame of the last writer, and the bare route
	// must refuse to guess rather than serve one of them.
	last := srv.sessions.GetMemory(agent, p31167LegacyKey)
	if last != "" && p31167StreamIDOf(last) == sidB {
		if p31167StreamIDOf(last) != sidA {
			t.Fatalf("the agent-level fallback key was overwritten by the second live stream (holds %q)", p31167StreamIDOf(last))
		}
	}
	code, ecode, _ := p31167Poll(t, srv, agent, "")
	if code == http.StatusOK {
		t.Fatalf("the bare route served one stream's frame while two were live (no stream selector)")
	}
	if code != http.StatusConflict || ecode != p31167AmbiguousCode {
		t.Fatalf("bare route with two live streams answered %d/%s, want 409/%s", code, ecode, p31167AmbiguousCode)
	}

	// C6: a frame is not a message — neither stream may leave msg_ rows.
	if rows := p31162MessageRows(srv, agent); len(rows) > 0 {
		t.Fatalf("stream frames were stored as MESSAGES: %v", rows)
	}
	if typ := srv.sessions.GetMemory(agent, "last_msg_type"); typ == protocol.TypeStreamData {
		t.Fatalf("stream_data was recorded as the last message type")
	}
}

// TestP31167_StopIsolation is C3: stopping one stream does not disturb the
// other, and a stopped stream serves the typed NO_FRAME rather than its last
// frame.
func TestP31167_StopIsolation(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const agent = "p31167-stop"
	ag, stopAgent := p31167Dial(t, ts, agent)
	defer stopAgent()
	p2104Wait(t, "registration of "+agent, func() bool { return p2104RegistryHas(srv, agent) })

	sidA := p31167StartStream(t, srv, agent, 30)
	sidB := p31167StartStream(t, srv, agent, 90)
	ag.sendFrame(t, sidA, 1, 3000)
	ag.sendFrame(t, sidB, 1, 9000)
	p31167WaitFrame(t, srv, agent, sidA)
	p31167WaitFrame(t, srv, agent, sidB)

	// Stop A.
	rec := p31167Post(t, srv, "/api/v1/agents/"+url.PathEscape(agent)+"/stream-stop",
		fmt.Sprintf(`{"stream_id":%q}`, sidA))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream-stop A answered %d: %s", rec.Code, rec.Body.String())
	}
	// A is gone, typed.
	code, ecode, _ := p31167Poll(t, srv, agent, sidA)
	if code != http.StatusNotFound || ecode != "NO_FRAME" {
		t.Fatalf("poll A after stop answered %d/%s, want 404/NO_FRAME", code, ecode)
	}
	// B still serves, and keeps serving fresh frames.
	ag.sendFrame(t, sidB, 2, 9000)
	p2104Wait(t, "fresh frame for B after A stopped", func() bool {
		c, _, f := p31167Poll(t, srv, agent, sidB)
		return c == http.StatusOK && p31167StreamIDOf(f) == sidB && p31167Seq(f) == 2
	})
	// With one live stream the bare route answers it (the single-stream case).
	code, _, bare := p31167Poll(t, srv, agent, "")
	if code != http.StatusOK || p31167StreamIDOf(bare) != sidB {
		t.Fatalf("bare route after A stopped answered %d with stream %q, want B", code, p31167StreamIDOf(bare))
	}

	// Stop B: both ids now answer the typed NO_FRAME, never a stale frame.
	rec = p31167Post(t, srv, "/api/v1/agents/"+url.PathEscape(agent)+"/stream-stop",
		fmt.Sprintf(`{"stream_id":%q}`, sidB))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream-stop B answered %d: %s", rec.Code, rec.Body.String())
	}
	for _, sid := range []string{sidA, sidB} {
		code, ecode, frame := p31167Poll(t, srv, agent, sid)
		if code != http.StatusNotFound || ecode != "NO_FRAME" || frame != "" {
			t.Fatalf("poll %s after both stops answered %d/%s with a frame — stale", sid, code, ecode)
		}
	}
	code, ecode, frame := p31167Poll(t, srv, agent, "")
	if code == http.StatusOK {
		t.Fatalf("bare route served a stale frame after both streams stopped: %q", p31167StreamIDOf(frame))
	}
	if ecode != "NO_FRAME" {
		t.Fatalf("bare route after both stops answered %d/%s, want NO_FRAME", code, ecode)
	}

	if rows := p31162MessageRows(srv, agent); len(rows) > 0 {
		t.Fatalf("stream frames were stored as MESSAGES: %v", rows)
	}
}

// TestP31167_RelayedArmUsesStreamKey proves the relayed arm keys by stream too:
// the defect was measured there, and the two arms must not drift.
func TestP31167_RelayedArmUsesStreamKey(t *testing.T) {
	srv, composed, conn, cleanup := p31162RelayedRig(t)
	defer cleanup()

	frameA := p31167Frame("relay-str-A", 1, 3000)
	frameB := p31167Frame("relay-str-B", 1, 9000)
	p31162SendRelayed(t, conn, frameA)
	p31162SendRelayed(t, conn, frameB)

	p2104Wait(t, "relayed per-stream keys", func() bool {
		return srv.sessions.GetMemory(composed, p31167Key("relay-str-A")) != "" &&
			srv.sessions.GetMemory(composed, p31167Key("relay-str-B")) != ""
	})
	if got := srv.sessions.GetMemory(composed, p31167Key("relay-str-A")); got != string(frameA) {
		t.Fatalf("relayed stream A frame not keyed by its stream: %q", got[:min(len(got), 40)])
	}
	if got := srv.sessions.GetMemory(composed, p31167Key("relay-str-B")); got != string(frameB) {
		t.Fatalf("relayed stream B frame not keyed by its stream: %q", got[:min(len(got), 40)])
	}
	// Two live relayed streams: the agent-level fallback was written once (the
	// first stream) and the second must not overwrite it.
	if last := srv.sessions.GetMemory(composed, p31167LegacyKey); p31167StreamIDOf(last) == "relay-str-B" {
		t.Fatalf("the relayed second stream overwrote the agent-level fallback key")
	}

	code, _, got := p31167Poll(t, srv, composed, "relay-str-A")
	if code != http.StatusOK || p31167PayloadLen(got) != 3000 {
		t.Fatalf("relayed poll A answered %d with %d bytes, want 200/3000", code, p31167PayloadLen(got))
	}
	code, _, got = p31167Poll(t, srv, composed, "relay-str-B")
	if code != http.StatusOK || p31167PayloadLen(got) != 9000 {
		t.Fatalf("relayed poll B answered %d with %d bytes, want 200/9000", code, p31167PayloadLen(got))
	}

	if rows := p31162SettleNegative(srv, composed); len(rows) > 0 {
		t.Fatalf("relayed frames were stored as MESSAGES: %v", rows)
	}
}

// p31167Settle waits for cond or d, whichever is first: it is how the test
// observes "both frames have been through the store" without assuming a key
// the pre-fix code never writes.
func p31167Settle(cond func() bool, d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// min keeps the failure messages readable without truncating a match.
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
