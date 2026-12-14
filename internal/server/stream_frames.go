package server

// P31-167 — a screen frame belongs to the STREAM that produced it.
//
// Both frame arms (direct: server_ws.go, relayed: relay_ws.go) used to write
// the agent-scoped key `last_stream_frame`. With two streams live on one agent
// that key is last-writer-wins, so a poll could serve the other stream's frame
// (measured live in P31-164R F1: a stale stream won 2 of 6 polls). The frame
// already carries protocol.StreamDataParams.StreamID, so the store keys on it:
//
//	stream_frame:<stream_id>   one key per live stream — the primary record
//	last_stream_frame          the agent-level fallback, written only while the
//	                           agent has exactly one live stream
//
// The fallback is what keeps the single-stream case working unchanged (and what
// the embedded frontend still polls); with two or more live streams it is never
// written, and the bare route refuses to guess instead of serving one of them
// (AMBIGUOUS_STREAM, listing the ids) — see handleV1StreamFrame.

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

const (
	// streamFrameKeyPrefix namespaces one stored frame per stream id.
	streamFrameKeyPrefix = "stream_frame:"
	// legacyStreamFrameKey is the agent-scoped key from before P31-167. It
	// survives as the fallback for an agent with one (or no) live stream, and
	// for a frame that names no stream at all.
	legacyStreamFrameKey = "last_stream_frame"
	// streamFrameAmbiguousCode is the typed answer of the bare route when more
	// than one stream is live: the caller must name the stream it polls.
	streamFrameAmbiguousCode = "AMBIGUOUS_STREAM"
)

// streamFrameKey is the store key for one stream's latest frame.
func streamFrameKey(streamID string) string { return streamFrameKeyPrefix + streamID }

// storeStreamFrame records one frame under the stream that produced it. raw is
// the envelope's Result, which the arms store verbatim so /stream-frame can
// re-wrap the frame's own JSON rather than an envelope around it.
//
// A frame whose payload names no stream id has only the agent it came from, so
// it keeps the pre-P31-167 key — the one case where the agent-scoped key is
// still the whole truth.
func (s *Server) storeStreamFrame(agentID string, raw []byte) {
	frame := string(raw)
	var p protocol.StreamDataParams
	streamID := ""
	if json.Unmarshal(raw, &p) == nil {
		streamID = strings.TrimSpace(p.StreamID)
	}
	if streamID == "" {
		s.sessions.SetMemory(agentID, legacyStreamFrameKey, frame)
		return
	}
	s.sessions.SetMemory(agentID, streamFrameKey(streamID), frame)
	// The fallback key is written only while this is the agent's ONLY live
	// stream, so a second concurrent stream can never overwrite the first's
	// frame through it.
	if len(s.streamFrameIDs(agentID)) == 1 {
		s.sessions.SetMemory(agentID, legacyStreamFrameKey, frame)
	}
}

// streamFrameIDs lists the stream ids that currently hold a stored frame for
// the agent, sorted so a refusal can name them in a stable order.
func (s *Server) streamFrameIDs(agentID string) []string {
	ids := make([]string, 0, 2)
	for key := range s.sessions.MemoriesWithPrefix(agentID, streamFrameKeyPrefix) {
		ids = append(ids, strings.TrimPrefix(key, streamFrameKeyPrefix))
	}
	sort.Strings(ids)
	return ids
}

// latestStreamFrame answers the bare (stream-less) route: the frame of the
// agent's single live stream, or — for an agent with no per-stream frame — the
// legacy agent-level key. live is the set of stream ids the store holds, so a
// caller can refuse an ambiguous read by name instead of serving one of them.
func (s *Server) latestStreamFrame(agentID string) (frameJSON string, live []string) {
	live = s.streamFrameIDs(agentID)
	switch len(live) {
	case 1:
		return s.sessions.GetMemory(agentID, streamFrameKey(live[0])), live
	case 0:
		return s.sessions.GetMemory(agentID, legacyStreamFrameKey), nil
	default:
		return "", live
	}
}

// retireStreamFrame drops the stored frame of a stopped stream. stop is the
// only event that makes a stream's frame unservable, so it is the only place
// that deletes one: after it, the id answers NO_FRAME instead of the last frame
// captured before the stop. The agent-level fallback is dropped at the same
// time — it held the stopped stream's frame, or it is now unverifiable, and the
// remaining stream (if any) rewrites it on its next frame.
func (s *Server) retireStreamFrame(agentID, streamID string) {
	s.sessions.DeleteMemory(agentID, streamFrameKey(streamID))
	s.sessions.DeleteMemory(agentID, legacyStreamFrameKey)
}
