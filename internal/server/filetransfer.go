package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// ---------------------------------------------------------------------------
// P43 — resumable, interruptible file transfer manager
// ---------------------------------------------------------------------------

// Canonical transfer states (P43-01 §1). State is authoritative; Status is the
// legacy mirror read by older callers.
const (
	TransferStateQueued      = "queued"
	TransferStateActive      = "active"
	TransferStateInterrupted = "interrupted"
	TransferStateDone        = "done"
	TransferStateFailed      = "failed"
	TransferStateCancelled   = "cancelled"
)

// Interrupted reasons (P43-01 §1).
const (
	TransferReasonOperator        = "operator"
	TransferReasonAgentDisconnect = "agent_disconnect"
	TransferReasonServerRestart   = "server_restart"
)

// Transfer error codes (P43-01 §1/§3).
const (
	TransferErrSourceChanged = "SOURCE_CHANGED"
	TransferErrSHAMismatch   = "SHA_MISMATCH"
	TransferErrPartDiverged  = "PART_DIVERGED"
	TransferErrAgentGone     = "AGENT_GONE"
)

// isRetryableTransferError reports whether a failed transfer's error code is
// transient and may be resumed by POST /transfers/{id}/resume (P43-03R).
func isRetryableTransferError(code string) bool {
	return code == TransferErrAgentGone
}

var (
	// ErrIdempotencyConflict maps to HTTP 409 IDEMPOTENCY_CONFLICT.
	ErrIdempotencyConflict = errors.New("IDEMPOTENCY_CONFLICT")
	// ErrTransferTerminal reports an operation on a done/failed/cancelled row.
	ErrTransferTerminal = errors.New("transfer is terminal")
)

const (
	transferCheckpointBytes    = 1 << 20
	transferCheckpointInterval = 500 * time.Millisecond
)

// FileTransfer represents the durable state of a single file transfer.
// Existing JSON field names are kept; P43 adds the canonical State/AckedOffset
// model while Offset and Status remain as legacy mirrors.
type FileTransfer struct {
	ID              string    `json:"id"`
	AgentID         string    `json:"agent_id"`
	Direction       string    `json:"direction"` // "upload" (server→agent) or "download" (agent→server)
	RemotePath      string    `json:"remote_path"`
	LocalPath       string    `json:"local_path"`
	PartPath        string    `json:"part_path,omitempty"`
	TotalSize       int64     `json:"total_size"`
	AckedOffset     int64     `json:"acked_offset"`     // last chunk CONFIRMED by the peer
	Offset          int64     `json:"offset,omitempty"` // legacy mirror of AckedOffset
	ChunkSize       int       `json:"chunk_size"`
	SHA256          string    `json:"sha256,omitempty"`
	SHA256Done      string    `json:"sha256_done,omitempty"`
	State           string    `json:"state"`
	Status          string    `json:"status"` // legacy mirror of State, read-only
	Reason          string    `json:"reason,omitempty"`
	Error           string    `json:"error,omitempty"`
	ErrorCode       string    `json:"error_code,omitempty"`
	SourceSize      int64     `json:"source_size,omitempty"`
	SourceMtimeUnix int64     `json:"source_mtime,omitempty"`
	IdemKey         string    `json:"idem_key,omitempty"`
	Attempt         int       `json:"attempt"`
	CreatedAt       time.Time `json:"created_at"`
	StartedAt       time.Time `json:"started_at,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
	CompletedAt     time.Time `json:"completed_at,omitempty"`
}

// TransferCreateOptions carries create-time options (P43-01 §1/§2.1).
type TransferCreateOptions struct {
	IdemKey         string
	TransferID      string
	PrecomputedSHA  string
	PrecomputedSize int64
}

// transferStatePath is where transfer state is persisted.
const transferStatePath = "transfers.json"

// TransferManager manages resumable file transfers between server and agents.
type TransferManager struct {
	mu               sync.Mutex
	transfers        map[string]*FileTransfer
	execDone         map[string]chan struct{}
	savePath         string
	writeCount       int
	lastCheckpointAt time.Time
	persistedOffset  map[string]int64
}

// NewTransferManager creates a new transfer manager. If savePath is non-empty,
// transfer state is loaded from and persisted to that file.
func NewTransferManager(savePath string) *TransferManager {
	tm := &TransferManager{
		transfers:       make(map[string]*FileTransfer),
		execDone:        make(map[string]chan struct{}),
		savePath:        savePath,
		persistedOffset: make(map[string]int64),
	}
	if savePath != "" {
		tm.load()
	}
	return tm
}

// legacyStatus maps a canonical State to the legacy Status vocabulary.
func legacyStatus(state string) string {
	switch state {
	case TransferStateQueued:
		return "pending"
	case TransferStateActive:
		return "transferring"
	case TransferStateInterrupted:
		return "paused"
	case TransferStateDone:
		return "completed"
	case TransferStateFailed, TransferStateCancelled:
		return state
	}
	return state
}

func stateFromLegacy(status string) string {
	switch status {
	case "pending", "":
		return TransferStateQueued
	case "transferring":
		return TransferStateActive
	case "paused":
		return TransferStateInterrupted
	case "completed":
		return TransferStateDone
	case "failed":
		return TransferStateFailed
	case "cancelled":
		return TransferStateCancelled
	}
	return status
}

// canTransition reports whether P43-01 §1 permits from→to.
func canTransition(from, to string) bool {
	if from == "" {
		return true
	}
	if from == to {
		return true
	}
	switch from {
	case TransferStateQueued:
		return to == TransferStateActive || to == TransferStateInterrupted || to == TransferStateCancelled
	case TransferStateActive:
		return to == TransferStateInterrupted || to == TransferStateDone ||
			to == TransferStateFailed || to == TransferStateCancelled
	case TransferStateInterrupted:
		return to == TransferStateActive || to == TransferStateFailed || to == TransferStateCancelled
	}
	return false
}

func isTerminalState(state string) bool {
	return state == TransferStateDone || state == TransferStateFailed || state == TransferStateCancelled
}

func (tm *TransferManager) setStateLocked(t *FileTransfer, state, reason, code, msg string) {
	t.State = state
	t.Status = legacyStatus(state)
	t.UpdatedAt = time.Now().UTC()
	if state == TransferStateInterrupted {
		t.Reason = reason
	} else {
		t.Reason = ""
	}
	if code != "" {
		t.ErrorCode = code
	}
	if msg != "" {
		t.Error = msg
	}
	if state == TransferStateDone {
		t.CompletedAt = t.UpdatedAt
	}
}

// Create initiates a new file transfer (legacy wrapper).
func (tm *TransferManager) Create(agentID, direction, remotePath, localPath string, chunkSize int) (*FileTransfer, error) {
	t, _, err := tm.CreateWithOptions(agentID, direction, remotePath, localPath, chunkSize, TransferCreateOptions{})
	return t, err
}

// CreateWithOptions initiates a transfer, honouring Idempotency-Key semantics.
// The bool is true when an existing matching record was returned.
func (tm *TransferManager) CreateWithOptions(agentID, direction, remotePath, localPath string, chunkSize int, opts TransferCreateOptions) (*FileTransfer, bool, error) {
	if agentID == "" {
		return nil, false, fmt.Errorf("agent_id is required")
	}
	if direction != "upload" && direction != "download" {
		return nil, false, fmt.Errorf("direction must be 'upload' or 'download'")
	}
	if remotePath == "" {
		return nil, false, fmt.Errorf("remote_path is required")
	}
	if chunkSize <= 0 {
		chunkSize = 64 * 1024
	}
	if chunkSize > 512*1024 {
		chunkSize = 512 * 1024
	}

	var total, sourceSize, sourceMtime int64
	var sum string
	if direction == "upload" {
		if localPath == "" {
			return nil, false, fmt.Errorf("local_path is required for upload")
		}
		info, err := os.Stat(localPath)
		if err != nil {
			return nil, false, fmt.Errorf("stat local file: %w", err)
		}
		total, sourceSize, sourceMtime = info.Size(), info.Size(), info.ModTime().Unix()
		sum, err = hashFileForTransfer(localPath)
		if err != nil {
			return nil, false, fmt.Errorf("hash local file: %w", err)
		}
	} else if opts.PrecomputedSHA != "" || opts.PrecomputedSize > 0 {
		sum, total, sourceSize = opts.PrecomputedSHA, opts.PrecomputedSize, opts.PrecomputedSize
	}

	key := strings.TrimSpace(opts.IdemKey)
	checkExisting := func() (*FileTransfer, bool, error) {
		if key == "" {
			return nil, false, nil
		}
		for _, ex := range tm.transfers {
			if ex.IdemKey != key {
				continue
			}
			if ex.AgentID == agentID && ex.Direction == direction && ex.RemotePath == remotePath &&
				ex.TotalSize == total && ex.SHA256 == sum {
				return ex, true, nil
			}
			return nil, false, fmt.Errorf("%w: idempotency key %q was used with a different payload", ErrIdempotencyConflict, key)
		}
		return nil, false, nil
	}

	tm.mu.Lock()
	defer tm.mu.Unlock()
	if ex, found, err := checkExisting(); err != nil || found {
		return ex, found, err
	}

	partPath := ""
	if direction == "upload" {
		partPath = remotePath + ".probe-part"
	} else if localPath != "" {
		partPath = localPath + ".probe-part"
	}
	now := time.Now().UTC()
	transfer := &FileTransfer{
		ID:              generateTransferID(),
		AgentID:         agentID,
		Direction:       direction,
		RemotePath:      remotePath,
		LocalPath:       localPath,
		PartPath:        partPath,
		TotalSize:       total,
		ChunkSize:       chunkSize,
		SHA256:          sum,
		State:           TransferStateQueued,
		Status:          legacyStatus(TransferStateQueued),
		SourceSize:      sourceSize,
		SourceMtimeUnix: sourceMtime,
		IdemKey:         key,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	tm.transfers[transfer.ID] = transfer
	tm.saveLocked()
	return transfer, false, nil
}

// SetDownloadSource records the agent-side source digest/size captured at create.
func (tm *TransferManager) SetDownloadSource(id, sum string, size int64) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		if sum != "" {
			t.SHA256 = sum
		}
		if size > 0 {
			t.TotalSize = size
			t.SourceSize = size
		}
		t.UpdatedAt = time.Now().UTC()
		tm.saveLocked()
	}
}

// TrackRawUpload registers (or advances) the session record for a raw-body
// upload so GET /api/v1/transfers/{id} can report offset/percent for it.
func (tm *TransferManager) TrackRawUpload(agentID, remotePath, partPath string, total, offset int64, idemKey ...string) *FileTransfer {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	key := ""
	if len(idemKey) > 0 {
		key = strings.TrimSpace(idemKey[0])
	}
	// P43-04: Idempotency-Key makes the browser raw-upload leg one record
	// across retries/chunks. Same key -> same row; a later offset advances it.
	if key != "" {
		for _, t := range tm.transfers {
			if t.AgentID != agentID || t.IdemKey != key {
				continue
			}
			t.PartPath = partPath
			if total > 0 {
				t.TotalSize = total
			}
			if offset >= t.AckedOffset {
				t.AckedOffset = offset
				t.Offset = offset
			}
			t.UpdatedAt = time.Now().UTC()
			if t.TotalSize > 0 && t.AckedOffset >= t.TotalSize {
				if t.State != TransferStateDone {
					tm.setStateLocked(t, TransferStateDone, "", "", "")
				}
			} else if !isTerminalState(t.State) {
				tm.setStateLocked(t, TransferStateActive, "", "", "")
			}
			tm.saveLocked()
			return t
		}
	}
	for _, t := range tm.transfers {
		if t.AgentID == agentID && t.RemotePath == remotePath && t.Direction == "upload" &&
			!isTerminalState(t.State) {
			t.AckedOffset = offset
			t.Offset = offset
			if total > 0 {
				t.TotalSize = total
			}
			t.PartPath = partPath
			if key != "" && t.IdemKey == "" {
				t.IdemKey = key
			}
			t.UpdatedAt = time.Now().UTC()
			if total > 0 && offset >= total {
				tm.setStateLocked(t, TransferStateDone, "", "", "")
			} else {
				tm.setStateLocked(t, TransferStateActive, "", "", "")
			}
			tm.saveLocked()
			return t
		}
	}
	t := &FileTransfer{
		ID:          generateTransferID(),
		AgentID:     agentID,
		Direction:   "upload",
		RemotePath:  remotePath,
		PartPath:    partPath,
		TotalSize:   total,
		AckedOffset: offset,
		Offset:      offset,
		State:       TransferStateActive,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if key != "" {
		t.IdemKey = key
	}
	if total > 0 && offset >= total {
		t.State = TransferStateDone
		t.CompletedAt = time.Now().UTC()
	}
	t.Status = legacyStatus(t.State)
	tm.transfers[t.ID] = t
	tm.saveLocked()
	return t
}

// Get returns a transfer by ID.
func (tm *TransferManager) Get(id string) (*FileTransfer, bool) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.transfers[id]
	return t, ok
}

// List returns all transfers.
func (tm *TransferManager) List() []*FileTransfer {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	result := make([]*FileTransfer, 0, len(tm.transfers))
	for _, t := range tm.transfers {
		result = append(result, t)
	}
	return result
}

// ListFiltered returns transfers matching optional state and agent filters.
func (tm *TransferManager) ListFiltered(state, agentID string) []*FileTransfer {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	result := make([]*FileTransfer, 0, len(tm.transfers))
	for _, t := range tm.transfers {
		if state != "" && t.State != state {
			continue
		}
		if agentID != "" && t.AgentID != agentID {
			continue
		}
		result = append(result, t)
	}
	return result
}

// Activity returns the three indicator counts without making the caller scan rows.
func (tm *TransferManager) Activity() (active, interrupted, failed int, updated time.Time) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	for _, t := range tm.transfers {
		switch t.State {
		case TransferStateQueued, TransferStateActive:
			active++
		case TransferStateInterrupted:
			interrupted++
		case TransferStateFailed:
			failed++
		}
		if t.UpdatedAt.After(updated) {
			updated = t.UpdatedAt
		}
	}
	return
}

// Pause is the legacy name for Interrupt.
func (tm *TransferManager) Pause(id string) error {
	_, err := tm.Interrupt(id)
	return err
}

// Interrupt stops an active/queued transfer at the next chunk boundary.
func (tm *TransferManager) Interrupt(id string) (int64, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.transfers[id]
	if !ok {
		return 0, fmt.Errorf("transfer %s not found", id)
	}
	if !canTransition(t.State, TransferStateInterrupted) || t.State == TransferStateInterrupted {
		return 0, fmt.Errorf("cannot interrupt transfer in state %s", t.State)
	}
	tm.setStateLocked(t, TransferStateInterrupted, TransferReasonOperator, "", "")
	t.Offset = t.AckedOffset
	tm.saveLocked()
	return t.AckedOffset, nil
}

// Resume moves an interrupted transfer, or a failed transfer whose error code
// is retryable (AGENT_GONE), back to active and increments Attempt. Other
// failed codes stay terminal; callers surface that as HTTP 409.
func (tm *TransferManager) Resume(id string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.transfers[id]
	if !ok {
		return fmt.Errorf("transfer %s not found", id)
	}
	if t.State != TransferStateInterrupted &&
		!(t.State == TransferStateFailed && isRetryableTransferError(t.ErrorCode)) {
		return fmt.Errorf("cannot resume transfer in state %s", t.State)
	}
	t.Error = ""
	t.ErrorCode = ""
	t.Reason = ""
	tm.setStateLocked(t, TransferStateActive, "", "", "")
	t.Error = ""
	t.ErrorCode = ""
	if t.StartedAt.IsZero() {
		t.StartedAt = time.Now().UTC()
	}
	t.Attempt++
	tm.saveLocked()
	return nil
}

// Cancel marks a transfer as cancelled.
func (tm *TransferManager) Cancel(id string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.transfers[id]
	if !ok {
		return fmt.Errorf("transfer %s not found", id)
	}
	if !canTransition(t.State, TransferStateCancelled) || isTerminalState(t.State) {
		return fmt.Errorf("cannot cancel transfer in state %s", t.State)
	}
	tm.setStateLocked(t, TransferStateCancelled, "", "", "")
	t.Offset = t.AckedOffset
	tm.saveLocked()
	return nil
}

// UpdateOffset is the legacy per-chunk offset updater used by old callers.
func (tm *TransferManager) UpdateOffset(id string, offset int64) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		t.AckedOffset = offset
		t.Offset = offset
		t.UpdatedAt = time.Now().UTC()
		if t.TotalSize > 0 && offset >= t.TotalSize {
			tm.setStateLocked(t, TransferStateDone, "", "", "")
		} else if t.State == TransferStateQueued {
			tm.setStateLocked(t, TransferStateActive, "", "", "")
		}
		tm.saveLocked()
	}
}

// AckOffset records a confirmed chunk offset; durable writes are throttled.
func (tm *TransferManager) AckOffset(id string, offset int64) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		t.AckedOffset = offset
		t.Offset = offset
		t.UpdatedAt = time.Now().UTC()
		if t.State == TransferStateInterrupted {
			// An ack that lands after an interrupt is part of the interrupted
			// record: it must be durable, not left in the throttled window.
			tm.saveLocked()
		} else {
			tm.checkpointLocked(t)
		}
	}
}

// MarkFailed marks a transfer failed without a typed code.
func (tm *TransferManager) MarkFailed(id string, errMsg string) {
	tm.MarkFailedCode(id, "", errMsg)
}

// MarkFailedCode marks a transfer failed with a typed error code.
func (tm *TransferManager) MarkFailedCode(id, code, errMsg string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		if isTerminalState(t.State) {
			return
		}
		tm.setStateLocked(t, TransferStateFailed, "", code, errMsg)
		t.Offset = t.AckedOffset
		tm.saveLocked()
	}
}

// MarkInterrupted marks a non-terminal transfer interrupted with a reason.
func (tm *TransferManager) MarkInterrupted(id, reason string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		if isTerminalState(t.State) || t.State == TransferStateInterrupted {
			return
		}
		tm.setStateLocked(t, TransferStateInterrupted, reason, "", "")
		t.Offset = t.AckedOffset
		tm.saveLocked()
	}
}

// MarkCompleted marks a transfer done.
func (tm *TransferManager) MarkCompleted(id string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		if t.TotalSize > 0 {
			t.AckedOffset = t.TotalSize
			t.Offset = t.TotalSize
		}
		tm.setStateLocked(t, TransferStateDone, "", "", "")
		tm.saveLocked()
	}
}

// SetStatus is the legacy setter; it maps old vocabulary into State.
func (tm *TransferManager) SetStatus(id, status string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		tm.setStateLocked(t, stateFromLegacy(status), "", "", "")
		tm.saveLocked()
	}
}

// Verify checks the SHA256 of the transferred file against the stored hash.
func (tm *TransferManager) Verify(id string, verifyPath string) (bool, string, error) {
	tm.mu.Lock()
	t, ok := tm.transfers[id]
	var expected string
	if ok {
		expected = t.SHA256
	}
	tm.mu.Unlock()
	if !ok {
		return false, "", fmt.Errorf("transfer %s not found", id)
	}
	if expected == "" {
		return false, "", fmt.Errorf("no SHA256 stored for transfer %s", id)
	}
	actualHash, err := hashFileForTransfer(verifyPath)
	if err != nil {
		return false, actualHash, fmt.Errorf("hash failed: %w", err)
	}
	return actualHash == expected, actualHash, nil
}

// Delete removes a transfer unconditionally (legacy helper).
func (tm *TransferManager) Delete(id string) {
	tm.mu.Lock()
	delete(tm.transfers, id)
	delete(tm.persistedOffset, id)
	tm.saveLocked()
	tm.mu.Unlock()
}

// DeleteTerminal removes a transfer only when it is in a terminal state.
func (tm *TransferManager) DeleteTerminal(id string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.transfers[id]
	if !ok {
		return fmt.Errorf("transfer %s not found", id)
	}
	if !isTerminalState(t.State) {
		return fmt.Errorf("%w: cannot delete transfer in state %s", ErrTransferTerminal, t.State)
	}
	delete(tm.transfers, id)
	delete(tm.persistedOffset, id)
	tm.saveLocked()
	return nil
}

// ---------------------------------------------------------------------------
// Execution — upload / download
// ---------------------------------------------------------------------------

// acquireExecution serializes executors for one transfer. An interrupt followed
// by an immediate resume must not start a second executor while the old one is
// still finishing an in-flight chunk: wait for it to exit, then snapshot the
// acked offset it persisted.
func (tm *TransferManager) acquireExecution(id string) func() {
	for {
		tm.mu.Lock()
		ch, busy := tm.execDone[id]
		if !busy {
			ch = make(chan struct{})
			tm.execDone[id] = ch
			tm.mu.Unlock()
			return func() {
				tm.mu.Lock()
				if tm.execDone[id] == ch {
					delete(tm.execDone, id)
				}
				tm.mu.Unlock()
				close(ch)
			}
		}
		tm.mu.Unlock()
		<-ch
	}
}

func (tm *TransferManager) beginExecution(id string) (*FileTransfer, error) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	t, ok := tm.transfers[id]
	if !ok {
		return nil, fmt.Errorf("transfer %s not found", id)
	}
	switch t.State {
	case TransferStateQueued:
		tm.setStateLocked(t, TransferStateActive, "", "", "")
		if t.StartedAt.IsZero() {
			t.StartedAt = time.Now().UTC()
		}
		t.Attempt++
		tm.saveLocked()
	case TransferStateActive:
		if t.StartedAt.IsZero() {
			t.StartedAt = time.Now().UTC()
		}
	default:
		return nil, fmt.Errorf("cannot execute transfer in state %s", t.State)
	}
	cp := *t
	return &cp, nil
}

func isTransportTransferError(err error) bool {
	if err == nil {
		return false
	}
	var fr *ForwardRefusal
	if errors.As(err, &fr) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, needle := range []string{"timed out", "timeout", "connection", "broken pipe", "eof",
		"agent not connected", "unreachable", "route gone", "closed", "send to agent"} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func retryForward(forwardFn func(string, string, interface{}) (interface{}, error), agentID, msgType string, params interface{}) (interface{}, error) {
	var resp interface{}
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		resp, err = forwardFn(agentID, msgType, params)
		if err == nil {
			return resp, nil
		}
		log.Printf("[transfer] %s attempt %d failed: %v", msgType, attempt+1, err)
		if attempt < 2 {
			time.Sleep(time.Second)
		}
	}
	return resp, err
}

func agentError(resp interface{}) (code, msg string, actual int64, has bool) {
	m, ok := resp.(map[string]interface{})
	if !ok {
		return "", "", 0, false
	}
	raw, hasErr := m["error"]
	if !hasErr {
		return "", "", 0, false
	}
	msg = fmt.Sprint(raw)
	code, _ = m["code"].(string)
	if detail, ok := m["detail"].(map[string]interface{}); ok {
		if v, ok := detail["actual_size"].(float64); ok {
			actual = int64(v)
		}
	}
	if v, ok := m["actual_size"].(float64); ok {
		actual = int64(v)
	}
	return code, msg, actual, true
}

func remoteStatResp(resp interface{}) (size int64, exists bool) {
	if m, ok := resp.(map[string]interface{}); ok {
		if v, ok := m["size"].(float64); ok {
			size = int64(v)
		}
		if v, ok := m["exists"].(bool); ok {
			exists = v
		}
	}
	return
}

// remoteStatIsRegular rejects part paths that are not regular files (§1 P43-05S
// terminal case ii): directory, socket, FIFO, device or symlink.
func remoteStatIsRegular(resp interface{}) bool {
	m, ok := resp.(map[string]interface{})
	if !ok {
		return true
	}
	if v, ok := m["is_dir"].(bool); ok && v {
		return false
	}
	if mode, ok := m["mode"].(string); ok && mode != "" {
		switch mode[0] {
		case 'd', 'p', 'S', 'c', 'b', 'l', 'L':
			return false
		}
	}
	return true
}

// statUploadPart issues fs_stat for the agent part and applies the P43-05S §1
// preflight error rules. Errors are marked on the transfer before returning:
// transport failures interrupt, an fs_stat error other than not-exist while
// AckedOffset>0 is terminal PART_DIVERGED (case i), and a non-regular part is
// terminal PART_DIVERGED (case ii).
func (tm *TransferManager) statUploadPart(rec *FileTransfer, forwardFn func(string, string, interface{}) (interface{}, error), acked int64) (int64, bool, error) {
	statResp, ferr := forwardFn(rec.AgentID, protocol.TypeFSStat, protocol.FSParams{Path: rec.PartPath})
	if ferr != nil {
		if isTransportTransferError(ferr) {
			tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
			return 0, false, ferr
		}
		if acked > 0 {
			tm.MarkFailedCode(rec.ID, TransferErrPartDiverged, fmt.Sprintf("stat part: %v", ferr))
			return 0, false, fmt.Errorf("part diverged")
		}
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("stat part: %v", ferr))
		return 0, false, ferr
	}
	if code, msg, _, hasErr := agentError(statResp); hasErr {
		if code == protocol.ErrNotFound {
			return 0, false, nil
		}
		if acked > 0 {
			tm.MarkFailedCode(rec.ID, TransferErrPartDiverged, fmt.Sprintf("stat part: %s", msg))
			return 0, false, fmt.Errorf("part diverged")
		}
		tm.MarkFailedCode(rec.ID, code, fmt.Sprintf("stat part: %s", msg))
		return 0, false, fmt.Errorf("agent error: %s", msg)
	}
	size, exists := remoteStatResp(statResp)
	if !exists {
		return 0, false, nil
	}
	if !remoteStatIsRegular(statResp) {
		tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
			fmt.Sprintf("part %s is not a regular file", rec.PartPath))
		return 0, true, fmt.Errorf("part diverged")
	}
	return size, true, nil
}

// preflightUploadPart reconciles the agent part with the durable AckedOffset
// (P43-05S §1/D-8). A part ahead of AckedOffset is truncated through the
// additive FSParams.TruncateTo field; a pre-field agent that ignores it is
// detected by re-fs_stat and repaired by remove + restart from 0. Only the
// four §3 cases fail the transfer with PART_DIVERGED.
func (tm *TransferManager) preflightUploadPart(rec *FileTransfer, forwardFn func(string, string, interface{}) (interface{}, error)) (int64, error) {
	acked := rec.AckedOffset
	partSize, exists, err := tm.statUploadPart(rec, forwardFn, acked)
	if err != nil {
		return acked, err
	}
	if !exists {
		partSize = 0
	}
	if partSize > acked {
		ahead := partSize - acked
		target := acked
		tparams := protocol.FSParams{
			Path:         rec.PartPath,
			TruncateTo:   &target,
			ExpectedSize: &target,
		}
		truncResp, terr := forwardFn(rec.AgentID, protocol.TypeFileSave, tparams)
		truncErr := false
		if terr != nil {
			if isTransportTransferError(terr) {
				tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
				return acked, terr
			}
			truncErr = true
		} else if _, _, _, hasErr := agentError(truncResp); hasErr {
			truncErr = true
		}

		newSize, exists2, serr := tm.statUploadPart(rec, forwardFn, acked)
		if serr != nil {
			return acked, serr
		}
		if exists2 && newSize > acked {
			// The truncate did not take (an old agent ignored TruncateTo, or
			// the agent reported an error). Fall back to file_remove + restart.
			remResp, rerr := forwardFn(rec.AgentID, protocol.TypeFileRemove, protocol.FSParams{Path: rec.PartPath})
			if rerr != nil {
				if isTransportTransferError(rerr) {
					tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
					return acked, rerr
				}
				tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
					fmt.Sprintf("part ahead: truncate did not take (%v) and file_remove failed: %v", truncErr, rerr))
				return acked, fmt.Errorf("part diverged")
			}
			if _, msg, _, hasErr := agentError(remResp); hasErr {
				tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
					fmt.Sprintf("part ahead: truncate did not take (%v) and file_remove failed: %s", truncErr, msg))
				return acked, fmt.Errorf("part diverged")
			}
			afterSize, exists3, serr3 := tm.statUploadPart(rec, forwardFn, acked)
			if serr3 != nil {
				return acked, serr3
			}
			if exists3 && afterSize > acked {
				tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
					fmt.Sprintf("part ahead: file_remove reported success but part still holds %d bytes, acked offset is %d", afterSize, acked))
				return acked, fmt.Errorf("part diverged")
			}
			log.Printf("[transfer] %s: part ahead by %d bytes, truncate unsupported — restarting from 0", rec.ID, ahead)
			tm.AckOffset(rec.ID, 0)
			tm.forceCheckpoint(rec.ID, 0)
			return 0, nil
		}
		if !exists2 {
			tm.AckOffset(rec.ID, 0)
			tm.forceCheckpoint(rec.ID, 0)
			return 0, nil
		}
		if newSize < acked {
			acked = newSize
			tm.AckOffset(rec.ID, acked)
			tm.forceCheckpoint(rec.ID, acked)
		}
	} else if partSize < acked {
		acked = partSize
		tm.AckOffset(rec.ID, acked)
		tm.forceCheckpoint(rec.ID, acked)
	}
	return acked, nil
}

func remoteHashResp(resp interface{}) (sum string, size int64, ok bool) {
	m, ok := resp.(map[string]interface{})
	if !ok {
		return "", 0, false
	}
	sum, _ = m["sha256"].(string)
	if v, ok := m["size"].(float64); ok {
		size = int64(v)
	}
	return sum, size, true
}

// ExecuteUpload sends localPath to the agent in chunks through a part file.
func (tm *TransferManager) ExecuteUpload(transfer *FileTransfer, localPath string, forwardFn func(agentID, msgType string, params interface{}) (interface{}, error)) error {
	if transfer.Direction != "upload" {
		return fmt.Errorf("ExecuteUpload called on non-upload transfer")
	}
	releaseExec := tm.acquireExecution(transfer.ID)
	defer releaseExec()
	rec, err := tm.beginExecution(transfer.ID)
	if err != nil {
		return err
	}
	if localPath == "" {
		localPath = rec.LocalPath
	}
	if localPath == "" {
		tm.MarkFailedCode(rec.ID, "", "local_path is required for upload")
		return fmt.Errorf("local_path is required for upload")
	}
	if rec.PartPath == "" {
		rec.PartPath = rec.RemotePath + ".probe-part"
	}

	info, statErr := os.Stat(localPath)
	if statErr != nil {
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("stat local file: %v", statErr))
		return statErr
	}
	srcHash, hashErr := hashFileForTransfer(localPath)
	if hashErr != nil {
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("hash local file: %v", hashErr))
		return hashErr
	}
	if rec.SHA256 != "" && (srcHash != rec.SHA256 || (rec.SourceSize > 0 && info.Size() != rec.SourceSize)) {
		tm.MarkFailedCode(rec.ID, TransferErrSourceChanged,
			fmt.Sprintf("source changed: size %d (want %d), sha256 %s (want %s)", info.Size(), rec.SourceSize, srcHash, rec.SHA256))
		return fmt.Errorf("source changed")
	}
	if rec.SHA256 == "" {
		rec.SHA256 = srcHash
		rec.TotalSize = info.Size()
		rec.SourceSize = info.Size()
		rec.SourceMtimeUnix = info.ModTime().Unix()
	}

	// Preflight agent part size (P43-05S §1): the part may legitimately run
	// ahead of the durable AckedOffset; reconcile it to AckedOffset before the
	// first chunk is sent.
	acked, preErr := tm.preflightUploadPart(rec, forwardFn)
	if preErr != nil {
		return preErr
	}

	f, err := os.Open(localPath)
	if err != nil {
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("open local file: %v", err))
		return err
	}
	defer f.Close()
	if acked > 0 {
		if _, err := f.Seek(acked, 0); err != nil {
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("seek to offset: %v", err))
			return err
		}
	}

	buf := make([]byte, rec.ChunkSize)
	if rec.ChunkSize <= 0 {
		buf = make([]byte, 64*1024)
	}
	offset := acked
	conflicts := 0
	for {
		cur, ok := tm.Get(rec.ID)
		if !ok {
			return fmt.Errorf("transfer %s not found", rec.ID)
		}
		if cur.State != TransferStateActive || cur.Attempt != rec.Attempt {
			if cur.State == TransferStateInterrupted {
				log.Printf("[transfer] %s interrupted at offset %d", rec.ID, offset)
			}
			return nil
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			mode := ""
			if offset == 0 {
				mode = "create"
			}
			params := protocol.FSParams{
				Path:   rec.PartPath,
				Offset: int(offset),
				Data:   base64.StdEncoding.EncodeToString(buf[:n]),
				Mode:   mode,
			}
			resp, fwdErr := retryForward(forwardFn, rec.AgentID, protocol.TypeFileSave, params)
			if fwdErr != nil {
				if isTransportTransferError(fwdErr) {
					tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
				} else {
					tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("chunk write at offset %d: %v", offset, fwdErr))
				}
				return fwdErr
			}
			if code, msg, actual, hasErr := agentError(resp); hasErr {
				if code == "OFFSET_CONFLICT" && conflicts < 3 {
					conflicts++
					next := actual
					if next > offset {
						next = offset
					}
					if next < 0 {
						next = 0
					}
					offset = next
					tm.AckOffset(rec.ID, offset)
					tm.forceCheckpoint(rec.ID, offset)
					if _, serr := f.Seek(offset, 0); serr != nil {
						tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("seek after offset conflict: %v", serr))
						return serr
					}
					continue
				}
				tm.MarkFailedCode(rec.ID, code, fmt.Sprintf("agent error at offset %d: %s", offset, msg))
				return fmt.Errorf("agent error: %s", msg)
			}
			offset += int64(n)
			tm.AckOffset(rec.ID, offset)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("read local file: %v", rerr))
			return rerr
		}
	}

	cur, ok := tm.Get(rec.ID)
	if !ok || cur.State != TransferStateActive || cur.Attempt != rec.Attempt {
		return nil
	}

	// Assembly: move part → final, then hash the final and compare.
	moveResp, err := forwardFn(rec.AgentID, protocol.TypeFSMove, protocol.FSParams{From: rec.PartPath, To: rec.RemotePath})
	if err != nil {
		if isTransportTransferError(err) {
			tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
		} else {
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("move part to final: %v", err))
		}
		return err
	}
	if code, msg, _, hasErr := agentError(moveResp); hasErr {
		tm.MarkFailedCode(rec.ID, code, fmt.Sprintf("move part to final: %s", msg))
		return fmt.Errorf("agent error: %s", msg)
	}
	hashResp, err := forwardFn(rec.AgentID, protocol.TypeFSHash, protocol.FSParams{Path: rec.RemotePath})
	if err != nil {
		if isTransportTransferError(err) {
			tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
		} else {
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("hash final: %v", err))
		}
		return err
	}
	if code, msg, _, hasErr := agentError(hashResp); hasErr {
		tm.MarkFailedCode(rec.ID, code, fmt.Sprintf("hash final: %s", msg))
		return fmt.Errorf("agent error: %s", msg)
	}
	doneHash, _, _ := remoteHashResp(hashResp)
	tm.setSHA256Done(rec.ID, doneHash)
	if doneHash != rec.SHA256 {
		tm.MarkFailedCode(rec.ID, TransferErrSHAMismatch,
			fmt.Sprintf("assembled sha256 %s != source %s", doneHash, rec.SHA256))
		return fmt.Errorf("sha mismatch")
	}
	tm.MarkCompleted(rec.ID)
	log.Printf("[transfer] %s upload completed: %d bytes to %s", rec.ID, offset, rec.RemotePath)
	return nil
}

// ExecuteDownload reads remotePath from the agent into a local part file, then
// renames the part to LocalPath and verifies the captured source digest.
func (tm *TransferManager) ExecuteDownload(transfer *FileTransfer, localPath string, forwardFn func(agentID, msgType string, params interface{}) (interface{}, error)) error {
	if transfer.Direction != "download" {
		return fmt.Errorf("ExecuteDownload called on non-download transfer")
	}
	releaseExec := tm.acquireExecution(transfer.ID)
	defer releaseExec()
	rec, err := tm.beginExecution(transfer.ID)
	if err != nil {
		return err
	}
	if localPath == "" {
		localPath = rec.LocalPath
	}
	if localPath == "" {
		tm.MarkFailedCode(rec.ID, "", "local_path is required for download")
		return fmt.Errorf("local_path is required for download")
	}
	if rec.PartPath == "" {
		rec.PartPath = localPath + ".probe-part"
	}

	// Source hash: capture at first execution, compare on every later attempt.
	hashResp, ferr := forwardFn(rec.AgentID, protocol.TypeFSHash, protocol.FSParams{Path: rec.RemotePath})
	if ferr != nil {
		if isTransportTransferError(ferr) {
			tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
		} else {
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("hash remote source: %v", ferr))
		}
		return ferr
	}
	if code, msg, _, hasErr := agentError(hashResp); hasErr {
		tm.MarkFailedCode(rec.ID, code, fmt.Sprintf("hash remote source: %s", msg))
		return fmt.Errorf("agent error: %s", msg)
	}
	srcHash, srcSize, _ := remoteHashResp(hashResp)
	if rec.SHA256 == "" {
		rec.SHA256 = srcHash
		rec.TotalSize = srcSize
		rec.SourceSize = srcSize
		tm.SetDownloadSource(rec.ID, srcHash, srcSize)
	} else if srcHash != rec.SHA256 || (rec.TotalSize > 0 && srcSize != rec.TotalSize) {
		tm.MarkFailedCode(rec.ID, TransferErrSourceChanged,
			fmt.Sprintf("remote source changed: size %d (want %d), sha256 %s (want %s)", srcSize, rec.TotalSize, srcHash, rec.SHA256))
		return fmt.Errorf("source changed")
	}
	if rec.TotalSize == 0 && srcSize > 0 {
		rec.TotalSize = srcSize
	}

	acked := rec.AckedOffset
	if info, statErr := os.Stat(rec.PartPath); statErr == nil {
		if !info.Mode().IsRegular() {
			tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
				fmt.Sprintf("local part %s is not a regular file", rec.PartPath))
			return fmt.Errorf("part diverged")
		}
		if info.Size() > acked {
			// P43-05S §1 download leg: the part is server-local, so truncate
			// it in place and re-fs_stat before continuing from AckedOffset.
			if terr := os.Truncate(rec.PartPath, acked); terr != nil {
				if rerr := os.Remove(rec.PartPath); rerr != nil {
					tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
						fmt.Sprintf("local part ahead: truncate failed (%v) and remove failed (%v)", terr, rerr))
					return fmt.Errorf("part diverged")
				}
				acked = 0
				tm.AckOffset(rec.ID, acked)
				tm.forceCheckpoint(rec.ID, acked)
			} else {
				info2, statErr2 := os.Stat(rec.PartPath)
				if statErr2 != nil {
					if os.IsNotExist(statErr2) {
						tm.AckOffset(rec.ID, 0)
						tm.forceCheckpoint(rec.ID, 0)
						acked = 0
					} else if acked > 0 {
						tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
							fmt.Sprintf("stat local part after truncate: %v", statErr2))
						return fmt.Errorf("part diverged")
					} else {
						acked = 0
					}
				} else if info2.Size() > acked {
					tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
						fmt.Sprintf("local part ahead: truncate reported success but part still holds %d bytes, acked offset is %d", info2.Size(), acked))
					return fmt.Errorf("part diverged")
				} else if info2.Size() < acked {
					acked = info2.Size()
					tm.AckOffset(rec.ID, acked)
					tm.forceCheckpoint(rec.ID, acked)
				}
			}
		} else if info.Size() < acked {
			acked = info.Size()
			tm.AckOffset(rec.ID, acked)
			tm.forceCheckpoint(rec.ID, acked)
		}
	} else if os.IsNotExist(statErr) {
		if acked > 0 {
			acked = 0
			tm.AckOffset(rec.ID, 0)
			tm.forceCheckpoint(rec.ID, 0)
		}
	} else if acked > 0 {
		tm.MarkFailedCode(rec.ID, TransferErrPartDiverged,
			fmt.Sprintf("stat local part: %v", statErr))
		return fmt.Errorf("part diverged")
	}

	flags := os.O_CREATE | os.O_WRONLY
	if acked == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(rec.PartPath, flags, 0644)
	if err != nil {
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("open local part: %v", err))
		return err
	}
	if acked > 0 {
		if _, err := f.Seek(acked, 0); err != nil {
			f.Close()
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("seek local part: %v", err))
			return err
		}
	}

	offset := acked
	chunkSize := rec.ChunkSize
	if chunkSize <= 0 {
		chunkSize = 64 * 1024
	}
	closed := false
	for {
		cur, ok := tm.Get(rec.ID)
		if !ok {
			f.Close()
			return fmt.Errorf("transfer %s not found", rec.ID)
		}
		if cur.State != TransferStateActive || cur.Attempt != rec.Attempt {
			f.Close()
			if cur.State == TransferStateInterrupted {
				log.Printf("[transfer] %s interrupted at offset %d", rec.ID, offset)
			}
			return nil
		}
		params := protocol.FSParams{Path: rec.RemotePath, Offset: int(offset), Limit: chunkSize}
		resp, rerr := retryForward(forwardFn, rec.AgentID, protocol.TypeFSRead, params)
		if rerr != nil {
			f.Close()
			if isTransportTransferError(rerr) {
				tm.MarkInterrupted(rec.ID, TransferReasonAgentDisconnect)
			} else {
				tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("chunk read at offset %d: %v", offset, rerr))
			}
			return rerr
		}
		if code, msg, _, hasErr := agentError(resp); hasErr {
			f.Close()
			tm.MarkFailedCode(rec.ID, code, fmt.Sprintf("agent error at offset %d: %s", offset, msg))
			return fmt.Errorf("agent error: %s", msg)
		}
		m, ok := resp.(map[string]interface{})
		if !ok {
			f.Close()
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("unexpected fs-read response type at offset %d", offset))
			return fmt.Errorf("unexpected response type")
		}
		enc, _ := m["data"].(string)
		chunk, derr := base64.StdEncoding.DecodeString(enc)
		if derr != nil {
			f.Close()
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("decode chunk at offset %d: %v", offset, derr))
			return derr
		}
		if len(chunk) == 0 {
			break
		}
		if _, werr := f.Write(chunk); werr != nil {
			f.Close()
			tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("write local at offset %d: %v", offset, werr))
			return werr
		}
		offset += int64(len(chunk))
		tm.AckOffset(rec.ID, offset)
		if rec.TotalSize > 0 && offset >= rec.TotalSize {
			break
		}
		if len(chunk) < chunkSize {
			break
		}
	}
	if err := f.Close(); err != nil {
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("close local part: %v", err))
		return err
	}
	closed = true
	_ = closed

	cur, ok := tm.Get(rec.ID)
	if !ok || cur.State != TransferStateActive || cur.Attempt != rec.Attempt {
		return nil
	}
	if err := os.Rename(rec.PartPath, localPath); err != nil {
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("rename local part: %v", err))
		return err
	}
	doneHash, err := hashFileForTransfer(localPath)
	if err != nil {
		tm.MarkFailedCode(rec.ID, "", fmt.Sprintf("hash result: %v", err))
		return err
	}
	tm.setSHA256Done(rec.ID, doneHash)
	if doneHash != rec.SHA256 {
		tm.MarkFailedCode(rec.ID, TransferErrSHAMismatch,
			fmt.Sprintf("downloaded sha256 %s != source %s", doneHash, rec.SHA256))
		return fmt.Errorf("sha mismatch")
	}
	tm.MarkCompleted(rec.ID)
	log.Printf("[transfer] %s download completed: %d bytes from %s", rec.ID, offset, rec.RemotePath)
	return nil
}

func (tm *TransferManager) setSHA256Done(id, sum string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		t.SHA256Done = sum
		t.UpdatedAt = time.Now().UTC()
	}
}

// ---------------------------------------------------------------------------
// Persistence — atomic writes and throttled checkpoints
// ---------------------------------------------------------------------------

func (tm *TransferManager) forceCheckpoint(id string, offset int64) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if _, ok := tm.transfers[id]; ok {
		tm.saveLocked()
		tm.persistedOffset[id] = offset
	}
}

func transferAutoResumeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PROBE_TRANSFER_AUTO_RESUME"))) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// autoResumeTransfers is the D-4 opt-in: on agent reconnect, resume at most
// MaxAttempts (3) rows interrupted by agent_disconnect. Default off — operator
// /resume is the normal verb.
func (s *Server) autoResumeTransfers(agentID string) {
	if !transferAutoResumeEnabled() {
		return
	}
	for _, t := range s.transferMgr.ListFiltered(TransferStateInterrupted, agentID) {
		if t.Reason != TransferReasonAgentDisconnect || t.Attempt >= 3 || t.LocalPath == "" {
			continue
		}
		if err := s.transferMgr.Resume(t.ID); err != nil {
			continue
		}
		switch t.Direction {
		case "upload":
			go func(rec *FileTransfer) { _ = s.transferMgr.ExecuteUpload(rec, rec.LocalPath, s.forwardToAgent) }(t)
		case "download":
			go func(rec *FileTransfer) { _ = s.transferMgr.ExecuteDownload(rec, rec.LocalPath, s.forwardToAgent) }(t)
		}
	}
}

// SetLocalPath updates the durable server-side path for a transfer.
func (tm *TransferManager) SetLocalPath(id, localPath string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if t, ok := tm.transfers[id]; ok {
		t.LocalPath = localPath
		if t.Direction == "download" {
			t.PartPath = localPath + ".probe-part"
		}
		t.UpdatedAt = time.Now().UTC()
		tm.saveLocked()
	}
}

func (tm *TransferManager) checkpointLocked(t *FileTransfer) {
	if tm.savePath == "" {
		return
	}
	delta := t.AckedOffset - tm.persistedOffset[t.ID]
	if delta < 0 {
		delta = -delta
	}
	if delta >= transferCheckpointBytes || time.Since(tm.lastCheckpointAt) >= transferCheckpointInterval {
		tm.saveLocked()
	}
}

func (tm *TransferManager) save() {
	if tm.savePath == "" {
		return
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.saveLocked()
}

// saveLocked persists state atomically without acquiring the mutex. Caller
// must hold tm.mu.
func (tm *TransferManager) saveLocked() {
	if tm.savePath == "" {
		return
	}
	data, err := json.MarshalIndent(tm.transfers, "", "  ")
	if err != nil {
		log.Printf("[transfer] failed to marshal state: %v", err)
		return
	}
	if err := writeFileAtomic(tm.savePath, data, 0644); err != nil {
		log.Printf("[transfer] failed to persist state: %v", err)
		return
	}
	tm.writeCount++
	tm.lastCheckpointAt = time.Now()
	if tm.persistedOffset == nil {
		tm.persistedOffset = make(map[string]int64)
	}
	for id, t := range tm.transfers {
		tm.persistedOffset[id] = t.AckedOffset
	}
}

func (tm *TransferManager) load() {
	if tm.savePath == "" {
		return
	}
	data, err := os.ReadFile(tm.savePath)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[transfer] failed to load state: %v", err)
		}
		return
	}
	var transfers map[string]*FileTransfer
	if err := json.Unmarshal(data, &transfers); err != nil {
		log.Printf("[transfer] failed to unmarshal state: %v", err)
		return
	}
	if transfers == nil {
		transfers = make(map[string]*FileTransfer)
	}
	if tm.persistedOffset == nil {
		tm.persistedOffset = make(map[string]int64)
	}
	changed := false
	for id, t := range transfers {
		if t.State == "" {
			t.State = stateFromLegacy(t.Status)
			changed = true
		}
		if t.AckedOffset == 0 && t.Offset > 0 {
			t.AckedOffset = t.Offset
			changed = true
		}
		if t.State == TransferStateActive {
			// A restart cannot resume the goroutine; date the row when it was
			// last alive, not when it was loaded (P43-01 §2.3).
			t.State = TransferStateInterrupted
			t.Status = legacyStatus(TransferStateInterrupted)
			t.Reason = TransferReasonServerRestart
			t.Offset = t.AckedOffset
			changed = true
		}
		if t.Status != legacyStatus(t.State) {
			t.Status = legacyStatus(t.State)
			changed = true
		}
		tm.persistedOffset[id] = t.AckedOffset
	}
	tm.transfers = transfers
	if changed {
		tm.saveLocked()
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func generateTransferID() string {
	return fmt.Sprintf("xfer-%d", time.Now().UnixNano())
}

func hashFileForTransfer(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// safeFilePath ensures a download path is within the download directory.
func safeFilePath(dir, filename string) (string, error) {
	full := filepath.Join(dir, filename)
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if len(absFull) < len(absDir) || absFull[:len(absDir)] != absDir {
		return "", fmt.Errorf("path escapes download directory")
	}
	return absFull, nil
}
