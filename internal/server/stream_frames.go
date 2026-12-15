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
//
// P31-169 — LIVENESS is its own predicate, not "holds a stored frame".
// A stream is live when stream-start registered it and stream-stop has not
// retired it; a stream that pushes frames without a start call (legacy / relay)
// counts as live until a stop retires it. A stopped stream's late frame may
// still land in the store, but the retired marker keeps it out of the live
// candidate list (and out of the bare route's legacy fallback).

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
	// liveStreamKeyPrefix marks a stream the server started and has not yet
	// stopped. Liveness is tracked separately from stored frames so a live
	// stream that has not produced a frame is still a candidate, and a
	// stopped stream's late frame is not.
	liveStreamKeyPrefix = "live_stream:"
	// stoppedStreamKeyPrefix tombstones a stream that stream-stop retired; it
	// outranks a frame that arrives after the stop.
	stoppedStreamKeyPrefix = "stopped_stream:"
)

// streamFrameKey is the store key for one stream's latest frame.
func streamFrameKey(streamID string) string { return streamFrameKeyPrefix + streamID }

// liveStreamKey is the liveness marker for a started and unstopped stream.
func liveStreamKey(streamID string) string { return liveStreamKeyPrefix + streamID }

// stoppedStreamKey is the tombstone for a retired stream.
func stoppedStreamKey(streamID string) string { return stoppedStreamKeyPrefix + streamID }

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

// markStreamLive records the stream-start acknowledgement: the stream is live
// from here even before its first frame arrives, and a re-start clears any
// tombstone an earlier stop left on the same id.
func (s *Server) markStreamLive(agentID, streamID string) {
	if streamID == "" {
		return
	}
	s.sessions.DeleteMemory(agentID, stoppedStreamKey(streamID))
	s.sessions.SetMemory(agentID, liveStreamKey(streamID), "1")
}

// markStreamStopped retires a stream for the liveness predicate. The tombstone
// outranks any frame that arrives after the stop, so a late frame neither
// revives it as a candidate nor leaks through the legacy fallback.
func (s *Server) markStreamStopped(agentID, streamID string) {
	if streamID == "" {
		return
	}
	s.sessions.DeleteMemory(agentID, liveStreamKey(streamID))
	s.sessions.SetMemory(agentID, stoppedStreamKey(streamID), "1")
}

// liveStreamIDs is the liveness predicate: the ids of streams that are live for
// the agent — started and not stopped, or pushing frames without a start (the
// legacy / relay path) and not stopped. Stored frames alone do not make a
// stream live, and a stopped stream is excluded even if a late frame landed.
func (s *Server) liveStreamIDs(agentID string) []string {
	live := make(map[string]bool)
	for key := range s.sessions.MemoriesWithPrefix(agentID, liveStreamKeyPrefix) {
		live[strings.TrimPrefix(key, liveStreamKeyPrefix)] = true
	}
	for key := range s.sessions.MemoriesWithPrefix(agentID, streamFrameKeyPrefix) {
		live[strings.TrimPrefix(key, streamFrameKeyPrefix)] = true
	}
	for key := range s.sessions.MemoriesWithPrefix(agentID, stoppedStreamKeyPrefix) {
		delete(live, strings.TrimPrefix(key, stoppedStreamKeyPrefix))
	}
	ids := make([]string, 0, len(live))
	for id := range live {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// storedFrameStreamID names the stream a stored frame belongs to ("" if the
// frame does not carry one or is not a frame envelope).
func storedFrameStreamID(frameJSON string) string {
	var p protocol.StreamDataParams
	if json.Unmarshal([]byte(frameJSON), &p) != nil {
		return ""
	}
	return strings.TrimSpace(p.StreamID)
}

// latestStreamFrame answers the bare (stream-less) route: the frame of the
// agent's single live stream, or — for an agent with no live stream — the
// legacy agent-level key unless it holds a stopped stream's late frame. live is
// the set of stream ids that are live (not merely framed), so a caller can
// refuse an ambiguous read by name instead of serving one of them.
func (s *Server) latestStreamFrame(agentID string) (frameJSON string, live []string) {
	live = s.liveStreamIDs(agentID)
	switch len(live) {
	case 1:
		return s.sessions.GetMemory(agentID, streamFrameKey(live[0])), live
	case 0:
		legacy := s.sessions.GetMemory(agentID, legacyStreamFrameKey)
		if id := storedFrameStreamID(legacy); id != "" {
			if _, stopped := s.sessions.MemoriesWithPrefix(agentID, stoppedStreamKeyPrefix)[stoppedStreamKey(id)]; stopped {
				return "", nil
			}
		}
		return legacy, nil
	default:
		return "", live
	}
}

// retireStreamFrame drops the stored frame of a stopped stream and tombstones
// its liveness. stop is the only event that makes a stream's frame unservable,
// so it is the only place that deletes one: after it, the id answers NO_FRAME
// instead of the last frame captured before the stop, and a late frame cannot
// list the stream as a live candidate. The agent-level fallback is dropped at
// the same time — it held the stopped stream's frame, or it is now unverifiable,
// and the remaining stream (if any) rewrites it on its next frame.
func (s *Server) retireStreamFrame(agentID, streamID string) {
	s.markStreamStopped(agentID, streamID)
	s.sessions.DeleteMemory(agentID, streamFrameKey(streamID))
	s.sessions.DeleteMemory(agentID, legacyStreamFrameKey)
}
