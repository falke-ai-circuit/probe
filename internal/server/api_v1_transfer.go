package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// ---------------------------------------------------------------------------
// v1 API — File transfer endpoints
// ---------------------------------------------------------------------------

// handleV1CreateTransfer initiates a new resumable file transfer.
// POST /api/v1/agents/{id}/transfer
// Body: {"direction": "upload|download", "remote_path": "...", "local_path": "...", "chunk_size": 65536}
func (s *Server) handleV1CreateTransfer(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "fs-write"); !ok {
		return
	}

	var params struct {
		Direction  string `json:"direction"`
		RemotePath string `json:"remote_path"`
		LocalPath  string `json:"local_path"`
		ChunkSize  int    `json:"chunk_size"`
		TransferID string `json:"transfer_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON: "+err.Error())
		return
	}

	// P9-11: an omitted local_path resolves inside the managed artifacts
	// directory, so no client hardcodes a server path (and no client needs to
	// know the configured directory). Downloads land there; uploads read a file
	// already placed there by POST /api/v1/files.
	if strings.TrimSpace(params.LocalPath) == "" {
		remoteName := filepath.Base(strings.ReplaceAll(params.RemotePath, `\`, "/"))
		resolved, perr := s.ManagedPath(remoteName)
		if perr != nil {
			writeError(w, http.StatusBadRequest, "INVALID_PARAMS",
				"local_path omitted and remote_path has no usable file name: "+perr.Error())
			return
		}
		params.LocalPath = resolved
	}

	opts := TransferCreateOptions{IdemKey: strings.TrimSpace(r.Header.Get("Idempotency-Key")), TransferID: params.TransferID}
	if opts.IdemKey == "" {
		opts.IdemKey = strings.TrimSpace(params.TransferID)
	}
	// For downloads the source hash is measured at create (P43-01 §1).
	if params.Direction == "download" {
		if sum, size, herr := s.remoteHash(agentID, params.RemotePath); herr == nil {
			opts.PrecomputedSHA, opts.PrecomputedSize = sum, size
		}
	}
	transfer, existed, err := s.transferMgr.CreateWithOptions(agentID, params.Direction, params.RemotePath, params.LocalPath, params.ChunkSize, opts)
	if err != nil {
		if errors.Is(err, ErrIdempotencyConflict) {
			writeError(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_PARAMS", err.Error())
		return
	}
	if existed {
		writeJSON(w, http.StatusOK, transfer)
		return
	}

	// For upload, start the transfer in background
	if params.Direction == "upload" && transfer.LocalPath != "" {
		go func() {
			_ = s.transferMgr.ExecuteUpload(transfer, transfer.LocalPath, s.forwardToAgent)
		}()
	}

	// For download, start in background — the caller provides local_path
	// as where to save the downloaded file on the server.
	if params.Direction == "download" && transfer.LocalPath != "" {
		go func() {
			_ = s.transferMgr.ExecuteDownload(transfer, transfer.LocalPath, s.forwardToAgent)
		}()
	}

	writeJSON(w, http.StatusCreated, transfer)
}

// handleV1ListTransfers returns all file transfers.
// GET /api/v1/transfers
func (s *Server) handleV1ListTransfers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "list"); !ok {
		return
	}
	transfers := s.transferMgr.ListFiltered(strings.TrimSpace(r.URL.Query().Get("state")), strings.TrimSpace(r.URL.Query().Get("agent_id")))
	writeJSON(w, http.StatusOK, transfers)
}

// handleV1GetTransfer returns a single transfer by ID.
// GET /api/v1/transfers/{id}
func (s *Server) handleV1GetTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "list"); !ok {
		return
	}
	transfer, ok := s.transferMgr.Get(transferID)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "transfer not found")
		return
	}
	// Compute percentage
	type transferWithPercent struct {
		*FileTransfer
		Percent float64 `json:"percent"`
	}
	pct := 0.0
	acked := transfer.AckedOffset
	if acked == 0 {
		acked = transfer.Offset
	}
	if transfer.TotalSize > 0 {
		pct = float64(acked) / float64(transfer.TotalSize) * 100
	}
	writeJSON(w, http.StatusOK, transferWithPercent{FileTransfer: transfer, Percent: pct})
}

// handleV1InterruptTransfer interrupts an active transfer (P43-01 §2.1).
// POST /api/v1/transfers/{id}/interrupt
func (s *Server) handleV1InterruptTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "fs-write"); !ok {
		return
	}
	acked, err := s.transferMgr.Interrupt(transferID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PARAMS", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"interrupted": transferID, "acked_offset": acked})
}

// handleV1PauseTransfer pauses a transfer (alias of interrupt).
// POST /api/v1/transfers/{id}/pause
func (s *Server) handleV1PauseTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "fs-write"); !ok {
		return
	}
	acked, err := s.transferMgr.Interrupt(transferID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PARAMS", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"paused": transferID, "interrupted": transferID, "acked_offset": acked})
}

// handleV1ResumeTransfer resumes an interrupted transfer. The body may be empty:
// LocalPath comes from the durable record (P43-01 §2.1/A11).
// POST /api/v1/transfers/{id}/resume
func (s *Server) handleV1ResumeTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "fs-write"); !ok {
		return
	}
	transfer, ok := s.transferMgr.Get(transferID)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "transfer not found")
		return
	}
	var params struct {
		LocalPath string `json:"local_path"`
	}
	if r.Body != nil {
		if derr := json.NewDecoder(r.Body).Decode(&params); derr != nil && !errors.Is(derr, io.EOF) {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON: "+derr.Error())
			return
		}
	}
	localPath := transfer.LocalPath
	if strings.TrimSpace(params.LocalPath) != "" {
		localPath = params.LocalPath
		s.transferMgr.SetLocalPath(transferID, localPath)
	}
	if err := s.transferMgr.Resume(transferID); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PARAMS", err.Error())
		return
	}

	if localPath != "" && transfer.Direction == "upload" {
		go func() {
			_ = s.transferMgr.ExecuteUpload(transfer, localPath, s.forwardToAgent)
		}()
	}
	if localPath != "" && transfer.Direction == "download" {
		go func() {
			_ = s.transferMgr.ExecuteDownload(transfer, localPath, s.forwardToAgent)
		}()
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"resumed": transferID, "state": TransferStateActive, "local_path": localPath})
}

// handleV1CancelTransfer cancels a transfer.
// POST /api/v1/transfers/{id}/cancel
func (s *Server) handleV1CancelTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "fs-write"); !ok {
		return
	}
	if err := s.transferMgr.Cancel(transferID); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PARAMS", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"cancelled": transferID})
}

// handleV1DeleteTransfer removes a terminal transfer row.
// DELETE /api/v1/transfers/{id}
func (s *Server) handleV1DeleteTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "fs-write"); !ok {
		return
	}
	if err := s.transferMgr.DeleteTerminal(transferID); err != nil {
		if errors.Is(err, ErrTransferTerminal) {
			writeError(w, http.StatusConflict, "TRANSFER_ACTIVE", err.Error())
			return
		}
		writeError(w, http.StatusNotFound, "NOT_FOUND", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"deleted": transferID})
}

// handleV1TransfersActivity returns the indicator counts without a list scan.
// GET /api/v1/transfers/activity
func (s *Server) handleV1TransfersActivity(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "list"); !ok {
		return
	}
	active, interrupted, failed, updated := s.transferMgr.Activity()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"active":      active,
		"interrupted": interrupted,
		"failed":      failed,
		"updated_at":  updated.UTC().Format(time.RFC3339),
	})
}

// handleV1VerifyTransfer verifies the SHA256 of a transferred file.
// POST /api/v1/transfers/{id}/verify
// Body: {"verify_path": "/path/to/file"} — path to the file to verify
func (s *Server) handleV1VerifyTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "fs-read"); !ok {
		return
	}
	var params struct {
		VerifyPath string `json:"verify_path"`
	}
	if r.Body != nil {
		if derr := json.NewDecoder(r.Body).Decode(&params); derr != nil && !errors.Is(derr, io.EOF) {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON: "+derr.Error())
			return
		}
	}
	transfer, ok := s.transferMgr.Get(transferID)
	if !ok {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "transfer not found")
		return
	}
	verifyPath := params.VerifyPath
	if verifyPath == "" {
		verifyPath = transfer.LocalPath
	}
	if verifyPath == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "verify_path is required")
		return
	}
	match, actualHash, err := s.transferMgr.Verify(transferID, verifyPath)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "VERIFY_FAILED", err.Error())
		return
	}
	if !match {
		s.transferMgr.MarkFailedCode(transferID, TransferErrSHAMismatch,
			"verify mismatch: actual "+actualHash+" != expected "+transfer.SHA256)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"verified":    match,
		"expected":    transfer.SHA256,
		"actual":      actualHash,
		"transfer_id": transferID,
	})
}

// ---------------------------------------------------------------------------
// v1 API — File download endpoints
// ---------------------------------------------------------------------------

// handleV1FileDownload serves files from the download directory via v1 API.
// GET /api/v1/downloads/{filename}
func (s *Server) handleV1FileDownload(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "fs-read"); !ok {
		return
	}
	filename := r.PathValue("filename")
	if filename == "" || strings.Contains(filename, "..") || strings.Contains(filename, "/") || strings.Contains(filename, "\\") {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid filename")
		return
	}
	// Serve from the managed artifacts directory (P9-11) — the same directory
	// builds, uploads, transfers and updates write into. P9-14: resolved through
	// ManagedPath, so the download routes cannot drift from the constructor the
	// write paths use.
	downloadPath, err := s.ManagedPath(filename)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid filename")
		return
	}
	http.ServeFile(w, r, downloadPath)
}

// handleV1AgentFileDownload serves a file from the download directory,
// with the filename specified in the request body. This allows downloading
// through agents that may have restricted path forwarding.
// POST /api/v1/agents/{id}/file-download
// Body: {"filename": "example.exe"}
func (s *Server) handleV1AgentFileDownload(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "fs-read"); !ok {
		return
	}
	var params struct {
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON: "+err.Error())
		return
	}
	if params.Filename == "" || strings.Contains(params.Filename, "..") || strings.Contains(params.Filename, "/") || strings.Contains(params.Filename, "\\") {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid filename")
		return
	}
	downloadPath, err := s.ManagedPath(params.Filename)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid filename")
		return
	}
	http.ServeFile(w, r, downloadPath)
}

// ---------------------------------------------------------------------------
// v1 API — Screen streaming endpoints
// ---------------------------------------------------------------------------

// handleV1StreamStart starts screen streaming on an agent.
// POST /api/v1/agents/{id}/stream-start
// Body: {"display": 0, "fps": 10, "quality": 80}
func (s *Server) handleV1StreamStart(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "capture"); !ok {
		return
	}
	params, ok := decodeStrict[protocol.ScreenStreamParams](w, r, allowStreamStart)
	if !ok {
		return
	}
	if !s.preDispatchSelector(w, agentID, params) {
		return
	}
	if params.FPS <= 0 {
		params.FPS = 10
	}
	if params.Quality <= 0 {
		params.Quality = 80
	}

	resp, err := s.forwardToAgent(agentID, protocol.TypeStreamBegin, params)
	if err != nil {
		// P41-03: a client that does not advertise "capture" is refused by the
		// gate; surface the typed capability refusal instead of "unreachable".
		var refusal *ForwardRefusal
		if errors.As(err, &refusal) && refusal.Code == RefusalCapabilityMissing {
			writeErrorDetail(w, http.StatusConflict, refusal.Code, refusal.Message,
				map[string]interface{}{"agent_id": agentID, "ran": false})
			return
		}
		if strings.Contains(err.Error(), "timed out") {
			writeError(w, http.StatusGatewayTimeout, "TIMEOUT", err.Error())
		} else {
			writeError(w, http.StatusServiceUnavailable, "AGENT_UNREACHABLE", err.Error())
		}
		return
	}
	// Check for agent-side error
	if writeAgentRefusal(w, resp) {
		return
	}
	if !s.assertContextRef(w, agentID, params, resp) {
		return
	}
	// P31-169: the acknowledged stream id is a LIVE stream from here, before
	// its first frame lands — otherwise a live-but-frameless stream would be
	// invisible to the bare route's ambiguity check.
	if sid := streamIDFromResult(resp); sid != "" {
		s.markStreamLive(agentID, sid)
	}
	writeInputOutcome(w, resp)
}

// streamIDFromResult pulls the agent-minted stream_id out of a forwarded
// stream_begin result. A result that reports ok:false is not a started stream.
func streamIDFromResult(resp interface{}) string {
	m, ok := resp.(map[string]interface{})
	if !ok {
		return ""
	}
	if v, has := m["ok"]; has {
		if b, isBool := v.(bool); isBool && !b {
			return ""
		}
	}
	id, _ := m["stream_id"].(string)
	return strings.TrimSpace(id)
}

// handleV1StreamStop stops screen streaming on an agent.
// POST /api/v1/agents/{id}/stream-stop
// Body: {"stream_id": "..."}
func (s *Server) handleV1StreamStop(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "capture"); !ok {
		return
	}
	params, ok := decodeStrict[protocol.ScreenStreamStopParams](w, r, allowStreamStop)
	if !ok {
		return
	}
	// §5.5 row 4: an empty stream_id used to stop EVERY stream (SS-10).
	if strings.TrimSpace(params.StreamID) == "" {
		writeErrorDetail(w, http.StatusBadRequest, protocol.ErrInvalidParams,
			"field \"stream_id\" is required; an empty id is not a request to stop every stream",
			map[string]interface{}{
				"field":   "stream_id",
				"reason":  protocol.ReasonStreamIDRequired,
				"allowed": allowStreamStop,
				"ran":     false,
			})
		return
	}
	// §5.6: context/session are accepted by the allow-list only to be refused.
	// A stream is stopped by its id, never by a context.
	if selectorPresent(params) {
		writeErrorDetail(w, http.StatusBadRequest, protocol.ErrInvalidParams,
			"stream-stop does not accept a context selector; stop the stream by stream_id",
			map[string]interface{}{
				"reason":  protocol.ReasonContextNotAccepted,
				"allowed": "stream_id",
				"ran":     false,
			})
		return
	}

	resp, err := s.forwardToAgent(agentID, protocol.TypeStreamEnd, params)
	if err != nil {
		var refusal *ForwardRefusal
		if errors.As(err, &refusal) && refusal.Code == RefusalCapabilityMissing {
			writeErrorDetail(w, http.StatusConflict, refusal.Code, refusal.Message,
				map[string]interface{}{"agent_id": agentID, "ran": false})
			return
		}
		if strings.Contains(err.Error(), "timed out") {
			writeError(w, http.StatusGatewayTimeout, "TIMEOUT", err.Error())
		} else {
			writeError(w, http.StatusServiceUnavailable, "AGENT_UNREACHABLE", err.Error())
		}
		return
	}
	if writeAgentRefusal(w, resp) {
		return
	}
	// P31-167: the frame outlives the capture unless the stop retires it, and a
	// stopped stream that still serves its last frame is a stale read dressed as
	// a live one. Only a stop the agent acknowledged reaches this line, so a
	// refused or timed-out stop leaves the frame readable.
	s.retireStreamFrame(agentID, params.StreamID)
	writeJSON(w, http.StatusOK, resp)
}

// handleV1StreamFrame returns the latest stream frame for an agent WITHOUT
// naming a stream.
// GET /api/v1/agents/{id}/stream-frame
// Lightweight polling endpoint — agent pushes frames via WebSocket, server stores
// the latest one per stream. Frontend polls this at the desired FPS.
//
// P31-167: one agent can run more than one stream, so this route answers only
// the unambiguous case — the agent's single live stream (or, for an agent with
// no per-stream frame, the legacy agent-level key). With two or more live
// streams it refuses by name rather than serving whichever wrote last, which is
// the defect P31-164R F1 measured; the stream-naming route below is how a
// caller polls two of them.
func (s *Server) handleV1StreamFrame(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "capture"); !ok {
		return
	}
	// §5.5 row 5 / §5.6: a GET with no body. What it must refuse is a QUERY
	// parameter, because that is where an operator would put a selector. The
	// stream selector is a path segment (§5.6 refuses — see the route in
	// registerRoutes), not a query key.
	if r.URL.RawQuery != "" {
		s.refuseStreamFrameQuery(w, r)
		return
	}
	frameJSON, live := s.latestStreamFrame(agentID)
	if frameJSON == "" {
		if len(live) > 1 {
			writeErrorDetail(w, http.StatusConflict, streamFrameAmbiguousCode,
				"more than one stream is live for this agent; poll the stream by id",
				map[string]interface{}{
					"reason":  streamFrameAmbiguousCode,
					"allowed": allowStreamFrame,
					"streams": live,
					"ran":     false,
				})
			return
		}
		if len(live) == 1 {
			// A live-but-frameless stream is not invisible: name it and point
			// at the stream-scoped route instead of a bare no-frame answer.
			writeErrorDetail(w, http.StatusNotFound, "NO_FRAME",
				"no frame yet for live stream "+live[0]+"; poll the stream by id",
				map[string]interface{}{
					"reason":    "NO_FRAME",
					"stream_id": live[0],
					"streams":   live,
					"ran":       false,
				})
			return
		}
		writeError(w, http.StatusNotFound, "NO_FRAME", "no stream frame available")
		return
	}
	s.writeStreamFrame(w, frameJSON)
}

// handleV1StreamFrameForStream returns the latest frame of ONE stream.
// GET /api/v1/agents/{id}/stream-frame/{stream_id}
//
// The stream id is a path segment, not a query parameter: §5.6 keeps selectors
// out of the GET's query string, and a stream id is exactly the selector this
// read needs.
func (s *Server) handleV1StreamFrameForStream(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	streamID := strings.TrimSpace(r.PathValue("stream_id"))
	if _, ok := s.v1CheckAuth(w, r, "capture"); !ok {
		return
	}
	if r.URL.RawQuery != "" {
		s.refuseStreamFrameQuery(w, r)
		return
	}
	if streamID == "" {
		writeErrorDetail(w, http.StatusBadRequest, protocol.ErrInvalidParams,
			"stream_id is required; a frame belongs to the stream that produced it",
			map[string]interface{}{
				"reason": protocol.ReasonStreamIDRequired,
				"field":  "stream_id",
				"ran":    false,
			})
		return
	}
	frameJSON := s.sessions.GetMemory(agentID, streamFrameKey(streamID))
	if frameJSON == "" {
		// Typed, and it names the stream: a stopped stream answers this instead
		// of the last frame captured before the stop (P31-167 C3).
		writeErrorDetail(w, http.StatusNotFound, "NO_FRAME",
			"no frame for stream "+streamID,
			map[string]interface{}{
				"reason":    "NO_FRAME",
				"stream_id": streamID,
				"ran":       false,
			})
		return
	}
	s.writeStreamFrame(w, frameJSON)
}

// refuseStreamFrameQuery is row 5's refusal, shared by both frame routes so the
// stream-naming route cannot become the query-parameter hole the row closes.
func (s *Server) refuseStreamFrameQuery(w http.ResponseWriter, r *http.Request) {
	writeErrorDetail(w, http.StatusBadRequest, protocol.ErrInvalidParams,
		"stream-frame accepts no query parameters; name the stream in the path",
		map[string]interface{}{
			"reason":  protocol.ReasonUnknownField,
			"field":   strings.SplitN(r.URL.RawQuery, "=", 2)[0],
			"allowed": allowStreamFrame,
			"ran":     false,
		})
}

// writeStreamFrame re-wraps a stored frame's own JSON in the API envelope. The
// store holds the frame verbatim, so this is the shape the frame had on the
// wire, not an envelope around it.
func (s *Server) writeStreamFrame(w http.ResponseWriter, frameJSON string) {
	var frameObj interface{}
	if err := json.Unmarshal([]byte(frameJSON), &frameObj); err != nil {
		writeError(w, http.StatusInternalServerError, "PARSE_ERROR", "failed to parse frame")
		return
	}
	writeJSON(w, http.StatusOK, frameObj)
}

// handleV1PointerClick sends a mouse click to an agent.
// POST /api/v1/agents/{id}/pointer-click
// Body: {"x": 100, "y": 200, "button": "left"}
func (s *Server) handleV1PointerClick(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "input"); !ok {
		return
	}
	params, ok := decodeStrict[protocol.InputParams](w, r, allowPointerClick)
	if !ok {
		return
	}
	if !s.preDispatchSelector(w, agentID, params) {
		return
	}
	resp, err := s.forwardToAgent(agentID, protocol.TypePointerClick, params)
	if err != nil {
		if strings.Contains(err.Error(), "timed out") {
			writeError(w, http.StatusGatewayTimeout, "TIMEOUT", err.Error())
		} else {
			writeError(w, http.StatusServiceUnavailable, "AGENT_UNREACHABLE", err.Error())
		}
		return
	}
	if writeAgentRefusal(w, resp) {
		return
	}
	if !s.assertContextRef(w, agentID, params, resp) {
		return
	}
	writeInputOutcome(w, resp)
}

// handleV1KeyPress sends a single key press to an agent.
// POST /api/v1/agents/{id}/key-press
// Body: {"key": "Enter"}
func (s *Server) handleV1KeyPress(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "input"); !ok {
		return
	}
	params, ok := decodeStrict[protocol.InputParams](w, r, allowKeyPress)
	if !ok {
		return
	}
	if !s.preDispatchSelector(w, agentID, params) {
		return
	}
	resp, err := s.forwardToAgent(agentID, protocol.TypeKeyPress, params)
	if err != nil {
		if strings.Contains(err.Error(), "timed out") {
			writeError(w, http.StatusGatewayTimeout, "TIMEOUT", err.Error())
		} else {
			writeError(w, http.StatusServiceUnavailable, "AGENT_UNREACHABLE", err.Error())
		}
		return
	}
	if writeAgentRefusal(w, resp) {
		return
	}
	if !s.assertContextRef(w, agentID, params, resp) {
		return
	}
	writeInputOutcome(w, resp)
}

// handleV1KeyCombo sends a key combination to an agent.
// POST /api/v1/agents/{id}/key-combo
// Body: {"keys": ["Ctrl", "C"]}
func (s *Server) handleV1KeyCombo(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "input"); !ok {
		return
	}
	params, ok := decodeStrict[protocol.InputParams](w, r, allowKeyCombo)
	if !ok {
		return
	}
	if !s.preDispatchSelector(w, agentID, params) {
		return
	}
	resp, err := s.forwardToAgent(agentID, protocol.TypeKeyCombo, params)
	if err != nil {
		if strings.Contains(err.Error(), "timed out") {
			writeError(w, http.StatusGatewayTimeout, "TIMEOUT", err.Error())
		} else {
			writeError(w, http.StatusServiceUnavailable, "AGENT_UNREACHABLE", err.Error())
		}
		return
	}
	if writeAgentRefusal(w, resp) {
		return
	}
	if !s.assertContextRef(w, agentID, params, resp) {
		return
	}
	writeInputOutcome(w, resp)
}

// handleV1TextInput sends text input to an agent.
// POST /api/v1/agents/{id}/text-input
// Body: {"text": "Hello World"}
func (s *Server) handleV1TextInput(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "input"); !ok {
		return
	}
	// §9.4 / P14B-02: `probe must not re-encode` the caller's text. Forwarding
	// the DECODED params re-encoded them, and that re-encode is what destroyed
	// the evidence: encoding/json turns a lone `\ud800` into `\ufffd` on decode,
	// so the agent received a body in which a repair and an honest U+FFFD are
	// the same bytes. The body is read once, validated by decodeStrict exactly
	// as before, and the caller's own bytes are what reaches the agent.
	body, berr := io.ReadAll(io.LimitReader(r.Body, maxStrictBodyBytes))
	if berr != nil {
		writeErrorDetail(w, http.StatusBadRequest, protocol.ErrInvalidParams,
			"failed to read body", map[string]interface{}{"reason": protocol.ReasonTypeMismatch, "ran": false})
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	params, ok := decodeStrict[protocol.InputParams](w, r, allowTextInput)
	if !ok {
		return
	}
	if !s.preDispatchSelector(w, agentID, params) {
		return
	}
	resp, err := s.forwardToAgent(agentID, protocol.TypeTextInput, json.RawMessage(body))
	if err != nil {
		if strings.Contains(err.Error(), "timed out") {
			writeError(w, http.StatusGatewayTimeout, "TIMEOUT", err.Error())
		} else {
			writeError(w, http.StatusServiceUnavailable, "AGENT_UNREACHABLE", err.Error())
		}
		return
	}
	if writeAgentRefusal(w, resp) {
		return
	}
	if !s.assertContextRef(w, agentID, params, resp) {
		return
	}
	writeInputOutcome(w, resp)
}
