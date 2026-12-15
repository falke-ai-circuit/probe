package server

// P31-169 — the bare stream-frame route's 409 predicate is LIVENESS, not
// "holds a stored frame".
//
// P31-167 left the refusal listing `streamFrameIDs`, i.e. streams with a stored
// frame. Two consequences measured in P31-167R F2/F3:
//   - a live stream that had not produced a frame yet was invisible in the
//     candidate list (with A framed and B live-but-frameless the bare route
//     served A instead of refusing, and with only a frameless stream live it
//     answered a bare NO_FRAME without naming it);
//   - a stopped stream whose late frame landed after the stop was listed as a
//     candidate again.
//
// Cells (each reds when the liveness predicate is reverted to streamFrameIDs or
// when the stop tombstone is removed):
//   C1  TestP31169_LiveButFramelessIsACandidate — 409 lists a live-but-frameless
//       stream beside the framed one; a lone frameless stream answers NO_FRAME
//       naming its own stream id.
//   C2  TestP31169_StoppedStreamLateFrameDropsOut — after stop, a late frame
//       does not put the stream back in the 409 candidate list and does not
//       leak through the legacy fallback when no stream is live.
//   C3  (same) the live set is the liveness predicate: started streams count
//       before their first frame.
//   C4  TestP31169_LegacyFallbackTombstoneGuard — a lone stopped stream's late
//       frame rewrites the agent-level legacy key; the bare route must consult
//       the stopped_stream tombstone and answer NO_FRAME, not serve it, and the
//       409 candidate list must not name the stopped stream.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
)

// p31169LivePoll reads the bare route and returns status, error code, message,
// and the error detail map (nil for a 200).
type p31169Resp struct {
	Status  int
	Code    string
	Message string
	Detail  map[string]interface{}
}

func p31169PollLive(t *testing.T, srv *Server, agentID string) p31169Resp {
	t.Helper()
	path := "/api/v1/agents/" + url.PathEscape(agentID) + "/stream-frame"
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	var env struct {
		OK    bool `json:"ok"`
		Error *struct {
			Code    string                 `json:"code"`
			Message string                 `json:"message"`
			Detail  map[string]interface{} `json:"detail"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("bare poll for %s is not JSON: %q", agentID, rec.Body.String())
	}
	out := p31169Resp{Status: rec.Code}
	if env.Error != nil {
		out.Code = env.Error.Code
		out.Message = env.Error.Message
		out.Detail = env.Error.Detail
	}
	return out
}

func p31169Streams(t *testing.T, resp p31169Resp) []string {
	t.Helper()
	raw, ok := resp.Detail["streams"]
	if !ok {
		t.Fatalf("refusal has no streams list in detail: %+v", resp.Detail)
	}
	arr, ok := raw.([]interface{})
	if !ok {
		t.Fatalf("detail.streams is not a list: %T", raw)
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

// TestP31169_LiveButFramelessIsACandidate is C1 + C3.
func TestP31169_LiveButFramelessIsACandidate(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const agent = "p31169-frameless"
	ag, stopAgent := p31167Dial(t, ts, agent)
	defer stopAgent()
	p2104Wait(t, "registration of "+agent, func() bool { return p2104RegistryHas(srv, agent) })

	sidA := p31167StartStream(t, srv, agent, 30)
	sidB := p31167StartStream(t, srv, agent, 90)

	// Only A has produced a frame; B is live (stream-start acknowledged it) but
	// has never pushed one.
	ag.sendFrame(t, sidA, 1, 3000)
	p31167WaitFrame(t, srv, agent, sidA)

	resp := p31169PollLive(t, srv, agent)
	if resp.Status != http.StatusConflict || resp.Code != p31167AmbiguousCode {
		t.Fatalf("bare route with A framed and B live-but-frameless answered %d/%s, want 409/%s (a stored-frame predicate serves A 200 here)",
			resp.Status, resp.Code, p31167AmbiguousCode)
	}
	got := p31169Streams(t, resp)
	want := []string{sidA, sidB}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("409 candidate list = %v, want %v (the live-but-frameless stream must be visible)", got, want)
	}

	// A lone live-but-frameless stream: NO_FRAME that names the stream instead
	// of an anonymous refusal.
	const solo = "p31169-solo-frameless"
	_, stopSolo := p31167Dial(t, ts, solo)
	defer stopSolo()
	p2104Wait(t, "registration of "+solo, func() bool { return p2104RegistryHas(srv, solo) })
	sidSolo := p31167StartStream(t, srv, solo, 50)

	resp = p31169PollLive(t, srv, solo)
	if resp.Status != http.StatusNotFound || resp.Code != "NO_FRAME" {
		t.Fatalf("bare route with one live-but-frameless stream answered %d/%s, want 404/NO_FRAME", resp.Status, resp.Code)
	}
	if gotID, _ := resp.Detail["stream_id"].(string); gotID != sidSolo {
		t.Fatalf("NO_FRAME detail.stream_id = %q, want %q (message %q)", gotID, sidSolo, resp.Message)
	}
	if got := p31169Streams(t, resp); !reflect.DeepEqual(got, []string{sidSolo}) {
		t.Fatalf("NO_FRAME detail.streams = %v, want [%s]", got, sidSolo)
	}
}

// TestP31169_StoppedStreamLateFrameDropsOut is C2.
func TestP31169_StoppedStreamLateFrameDropsOut(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const agent = "p31169-late"
	ag, stopAgent := p31167Dial(t, ts, agent)
	defer stopAgent()
	p2104Wait(t, "registration of "+agent, func() bool { return p2104RegistryHas(srv, agent) })

	sidA := p31167StartStream(t, srv, agent, 30)
	sidB := p31167StartStream(t, srv, agent, 90)
	sidC := p31167StartStream(t, srv, agent, 60)
	ag.sendFrame(t, sidA, 1, 3000)
	ag.sendFrame(t, sidB, 1, 9000)
	ag.sendFrame(t, sidC, 1, 6000)
	p31167WaitFrame(t, srv, agent, sidA)
	p31167WaitFrame(t, srv, agent, sidB)
	p31167WaitFrame(t, srv, agent, sidC)

	// Stop A, then an in-flight frame from A lands AFTER the stop is acked.
	rec := p31167Post(t, srv, "/api/v1/agents/"+url.PathEscape(agent)+"/stream-stop",
		fmt.Sprintf(`{"stream_id":%q}`, sidA))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream-stop A answered %d: %s", rec.Code, rec.Body.String())
	}
	ag.sendFrame(t, sidA, 2, 3000)
	p2104Wait(t, "A's late frame to be stored after the stop", func() bool {
		return srv.sessions.GetMemory(agent, p31167Key(sidA)) != ""
	})

	// B and C are the only live streams; A's late frame must not be listed.
	resp := p31169PollLive(t, srv, agent)
	if resp.Status != http.StatusConflict || resp.Code != p31167AmbiguousCode {
		t.Fatalf("bare route with B,C live after A stopped answered %d/%s, want 409/%s",
			resp.Status, resp.Code, p31167AmbiguousCode)
	}
	if got, want := p31169Streams(t, resp), []string{sidB, sidC}; !reflect.DeepEqual(got, want) {
		t.Fatalf("409 candidate list after A stop+late frame = %v, want %v (stopped stream must drop out)", got, want)
	}

	// Stop B and C too: only the retired late frame remains. The bare route
	// must not serve it through the legacy fallback.
	for _, sid := range []string{sidB, sidC} {
		rec = p31167Post(t, srv, "/api/v1/agents/"+url.PathEscape(agent)+"/stream-stop",
			fmt.Sprintf(`{"stream_id":%q}`, sid))
		if rec.Code != http.StatusOK {
			t.Fatalf("stream-stop %s answered %d: %s", sid, rec.Code, rec.Body.String())
		}
	}
	resp = p31169PollLive(t, srv, agent)
	if resp.Status == http.StatusOK {
		t.Fatalf("bare route served a stopped stream's late frame after every stream stopped")
	}
	if resp.Status != http.StatusNotFound || resp.Code != "NO_FRAME" {
		t.Fatalf("bare route after all streams stopped + late frame answered %d/%s, want 404/NO_FRAME", resp.Status, resp.Code)
	}
}

// TestP31169_LegacyFallbackTombstoneGuard is C4: the legacy-fallback tombstone
// guard in latestStreamFrame. A is the only stream: start, frame, stop, then a
// late frame lands (rewriting stream_frame:A and the agent-level legacy key
// because A is the sole stored frame). With the tombstone guard the bare route
// answers 404/NO_FRAME; without it, it answers 200 with the stopped stream's
// frame.
func TestP31169_LegacyFallbackTombstoneGuard(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const agent = "p31169-solo-late"
	ag, stopAgent := p31167Dial(t, ts, agent)
	defer stopAgent()
	p2104Wait(t, "registration of "+agent, func() bool { return p2104RegistryHas(srv, agent) })

	sidA := p31167StartStream(t, srv, agent, 30)
	ag.sendFrame(t, sidA, 1, 3000)
	p31167WaitFrame(t, srv, agent, sidA)

	rec := p31167Post(t, srv, "/api/v1/agents/"+url.PathEscape(agent)+"/stream-stop",
		fmt.Sprintf(`{"stream_id":%q}`, sidA))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream-stop A answered %d: %s", rec.Code, rec.Body.String())
	}

	// A late frame lands after the stop. A is the only stored stream, so the
	// store also rewrites the agent-level legacy key with this frame.
	ag.sendFrame(t, sidA, 2, 3000)
	p2104Wait(t, "A's late frame to rewrite the legacy key", func() bool {
		if srv.sessions.GetMemory(agent, p31167Key(sidA)) == "" {
			return false
		}
		legacy := srv.sessions.GetMemory(agent, legacyStreamFrameKey)
		return storedFrameStreamID(legacy) == sidA
	})

	resp := p31169PollLive(t, srv, agent)
	if resp.Status == http.StatusOK {
		t.Fatalf("bare route served a stopped stream's late frame through the legacy fallback")
	}
	if resp.Status != http.StatusNotFound || resp.Code != "NO_FRAME" {
		t.Fatalf("bare route after lone stop + late frame answered %d/%s, want 404/NO_FRAME",
			resp.Status, resp.Code)
	}

	// A's late frame must not re-list A as a candidate either: with two fresh
	// live streams the refusal names only them.
	sidB := p31167StartStream(t, srv, agent, 30)
	sidC := p31167StartStream(t, srv, agent, 60)
	resp = p31169PollLive(t, srv, agent)
	if resp.Status != http.StatusConflict || resp.Code != p31167AmbiguousCode {
		t.Fatalf("bare route with B,C live after A's late frame answered %d/%s, want 409/%s",
			resp.Status, resp.Code, p31167AmbiguousCode)
	}
	if got, want := p31169Streams(t, resp), []string{sidB, sidC}; !reflect.DeepEqual(got, want) {
		t.Fatalf("409 candidate list = %v, want %v (the stopped stream A must not be named)", got, want)
	}
}
