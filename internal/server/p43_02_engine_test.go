package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

func p43SHA(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func p43UploadFile(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(p, data, 0644); err != nil {
		t.Fatal(err)
	}
	return p
}

type p43Fake struct {
	mu         sync.Mutex
	writes     []protocol.FSParams
	moves      []protocol.FSParams
	hashes     map[string]string
	hashSizes  map[string]int64
	partExists bool
	partSize   int64
	writeErr   error
	onWrite    func()
	remoteData map[string][]byte
}

func (f *p43Fake) forward(agentID, msgType string, params interface{}) (interface{}, error) {
	p, _ := params.(protocol.FSParams)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch msgType {
	case protocol.TypeFSStat:
		if strings.HasSuffix(p.Path, ".probe-part") {
			return map[string]interface{}{"exists": f.partExists, "size": float64(f.partSize)}, nil
		}
		return map[string]interface{}{"exists": true, "size": float64(f.partSize)}, nil
	case protocol.TypeFileSave:
		if f.writeErr != nil {
			return nil, f.writeErr
		}
		f.writes = append(f.writes, p)
		cb := f.onWrite
		f.mu.Unlock()
		if cb != nil {
			cb()
		}
		f.mu.Lock()
		return map[string]interface{}{"written": len(p.Data) * 3 / 4}, nil
	case protocol.TypeFSMove:
		f.moves = append(f.moves, p)
		return map[string]interface{}{"from": p.From, "to": p.To}, nil
	case protocol.TypeFSHash:
		if f.hashes != nil {
			if sum, ok := f.hashes[p.Path]; ok {
				size := f.hashSizes[p.Path]
				return map[string]interface{}{"sha256": sum, "size": float64(size)}, nil
			}
		}
		if data, ok := f.remoteData[p.Path]; ok {
			return map[string]interface{}{"sha256": p43SHA(data), "size": float64(len(data))}, nil
		}
		return map[string]interface{}{"sha256": strings.Repeat("0", 64), "size": float64(f.partSize)}, nil
	case protocol.TypeFSRead:
		data := f.remoteData[p.Path]
		if p.Offset > len(data) {
			return map[string]interface{}{"error": "offset past eof", "code": "OFFSET_CONFLICT"}, nil
		}
		end := p.Offset + p.Limit
		if end > len(data) {
			end = len(data)
		}
		chunk := data[p.Offset:end]
		return map[string]interface{}{"data": base64.StdEncoding.EncodeToString(chunk), "next_offset": end}, nil
	}
	return map[string]interface{}{}, nil
}

func TestP43_01_ModelFields(t *testing.T) {
	now := time.Now().UTC()
	tr := FileTransfer{
		ID: "xfer-model", AgentID: "agent-1", Direction: "upload",
		RemotePath: "/remote/x", LocalPath: "/local/x", PartPath: "/remote/x.probe-part",
		TotalSize: 10, AckedOffset: 4, ChunkSize: 4096,
		SHA256: "aa", SHA256Done: "aa", State: TransferStateActive, Status: "transferring",
		Reason: "operator", Error: "boom", ErrorCode: "SOURCE_CHANGED", SourceSize: 10, SourceMtimeUnix: 123,
		IdemKey: "key-1", Attempt: 2, CreatedAt: now, StartedAt: now, UpdatedAt: now, CompletedAt: now,
	}
	raw, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"id", "agent_id", "direction", "remote_path", "local_path", "part_path",
		"total_size", "acked_offset", "chunk_size", "sha256", "sha256_done", "state",
		"status", "reason", "error", "error_code", "source_size", "source_mtime",
		"idem_key", "attempt", "created_at", "started_at", "updated_at", "completed_at",
	} {
		if _, ok := got[field]; !ok {
			t.Errorf("FileTransfer JSON missing %q", field)
		}
	}
	mirrors := map[string]string{
		TransferStateQueued: "pending", TransferStateActive: "transferring",
		TransferStateInterrupted: "paused", TransferStateDone: "completed",
		TransferStateFailed: "failed", TransferStateCancelled: "cancelled",
	}
	for state, want := range mirrors {
		if got := legacyStatus(state); got != want {
			t.Errorf("legacyStatus(%s)=%q, want %q", state, got, want)
		}
	}
}

func TestP43_02_StateMachine(t *testing.T) {
	newQueued := func(tm *TransferManager) *FileTransfer {
		tr, err := tm.Create("a1", "download", "/remote/f", "", 4096)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	t.Run("queued to active", func(t *testing.T) {
		tm := NewTransferManager("")
		tr := newQueued(tm)
		if _, err := tm.beginExecution(tr.ID); err != nil {
			t.Fatal(err)
		}
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateActive || got.Attempt != 1 || got.StartedAt.IsZero() {
			t.Fatalf("state=%s attempt=%d started=%v", got.State, got.Attempt, got.StartedAt)
		}
	})
	t.Run("active to interrupted to active", func(t *testing.T) {
		tm := NewTransferManager("")
		tr := newQueued(tm)
		_, _ = tm.beginExecution(tr.ID)
		if _, err := tm.Interrupt(tr.ID); err != nil {
			t.Fatal(err)
		}
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateInterrupted || got.Reason != TransferReasonOperator || got.Status != "paused" {
			t.Fatalf("after interrupt: state=%s reason=%s status=%s", got.State, got.Reason, got.Status)
		}
		if err := tm.Resume(tr.ID); err != nil {
			t.Fatal(err)
		}
		got, _ = tm.Get(tr.ID)
		if got.State != TransferStateActive || got.Attempt != 2 {
			t.Fatalf("after resume: state=%s attempt=%d", got.State, got.Attempt)
		}
	})
	t.Run("active to cancelled done failed", func(t *testing.T) {
		tm := NewTransferManager("")
		tr := newQueued(tm)
		_, _ = tm.beginExecution(tr.ID)
		if err := tm.Cancel(tr.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := tm.Get(tr.ID); got.State != TransferStateCancelled {
			t.Fatalf("cancel: state=%s", got.State)
		}
		tr2 := newQueued(tm)
		_, _ = tm.beginExecution(tr2.ID)
		tm.MarkCompleted(tr2.ID)
		if got, _ := tm.Get(tr2.ID); got.State != TransferStateDone || got.CompletedAt.IsZero() {
			t.Fatalf("done: state=%s completed=%v", got.State, got.CompletedAt)
		}
		tr3 := newQueued(tm)
		_, _ = tm.beginExecution(tr3.ID)
		tm.MarkFailedCode(tr3.ID, "AGENT_GONE", "gone")
		if got, _ := tm.Get(tr3.ID); got.State != TransferStateFailed || got.ErrorCode != "AGENT_GONE" {
			t.Fatalf("failed: state=%s code=%s", got.State, got.ErrorCode)
		}
	})
	t.Run("interrupted to cancelled/failed", func(t *testing.T) {
		tm := NewTransferManager("")
		tr := newQueued(tm)
		_, _ = tm.beginExecution(tr.ID)
		_, _ = tm.Interrupt(tr.ID)
		if err := tm.Cancel(tr.ID); err != nil {
			t.Fatal(err)
		}
		if got, _ := tm.Get(tr.ID); got.State != TransferStateCancelled {
			t.Fatalf("interrupted->cancelled state=%s", got.State)
		}
		tr2 := newQueued(tm)
		_, _ = tm.beginExecution(tr2.ID)
		_, _ = tm.Interrupt(tr2.ID)
		tm.MarkFailedCode(tr2.ID, "SOURCE_CHANGED", "changed")
		if got, _ := tm.Get(tr2.ID); got.State != TransferStateFailed {
			t.Fatalf("interrupted->failed state=%s", got.State)
		}
	})
	t.Run("illegal transitions", func(t *testing.T) {
		tm := NewTransferManager("")
		tr := newQueued(tm)
		_, _ = tm.beginExecution(tr.ID)
		if err := tm.Resume(tr.ID); err == nil {
			t.Error("active->active via Resume should be illegal")
		}
		trDone := newQueued(tm)
		_, _ = tm.beginExecution(trDone.ID)
		tm.MarkCompleted(trDone.ID)
		if _, err := tm.Interrupt(trDone.ID); err == nil {
			t.Error("done->interrupted should be illegal")
		}
		if err := tm.Resume(trDone.ID); err == nil {
			t.Error("done->active should be illegal")
		}
		trCancelled := newQueued(tm)
		_, _ = tm.beginExecution(trCancelled.ID)
		_ = tm.Cancel(trCancelled.ID)
		if err := tm.Resume(trCancelled.ID); err == nil {
			t.Error("cancelled->active should be illegal")
		}
		trFailed := newQueued(tm)
		_, _ = tm.beginExecution(trFailed.ID)
		tm.MarkFailedCode(trFailed.ID, "X", "x")
		if _, err := tm.Interrupt(trFailed.ID); err == nil {
			t.Error("failed->interrupted should be illegal")
		}
	})
}

func TestP43_02_InterruptMidTransfer(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "transfers.json")
	data := []byte("0123456789")
	local := p43UploadFile(t, data)
	tm := NewTransferManager(statePath)
	tr, err := tm.Create("a1", "upload", "/remote/out.bin", local, 4)
	if err != nil {
		t.Fatal(err)
	}
	fake := &p43Fake{}
	fake.onWrite = func() { _, _ = tm.Interrupt(tr.ID) }
	if err := tm.ExecuteUpload(tr, local, fake.forward); err != nil {
		t.Fatalf("ExecuteUpload: %v", err)
	}
	fake.mu.Lock()
	nwrites := len(fake.writes)
	fake.mu.Unlock()
	if nwrites > 1 {
		t.Fatalf("writes after interrupt = %d, want <= 1", nwrites)
	}
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateInterrupted || got.Reason != TransferReasonOperator {
		t.Fatalf("state=%s reason=%s", got.State, got.Reason)
	}
	if got.AckedOffset != 4 {
		t.Fatalf("acked_offset=%d, want 4", got.AckedOffset)
	}
	reloaded := NewTransferManager(statePath)
	rd, ok := reloaded.Get(tr.ID)
	if !ok {
		t.Fatal("transfer missing after reload")
	}
	if rd.State != TransferStateInterrupted || rd.AckedOffset != 4 || rd.Status != "paused" {
		t.Fatalf("reloaded: state=%s acked=%d status=%s", rd.State, rd.AckedOffset, rd.Status)
	}
}

func TestP43_02_ResumeFromAcked(t *testing.T) {
	data := []byte("0123456789")
	local := p43UploadFile(t, data)
	tm := NewTransferManager("")
	tr, err := tm.Create("a1", "upload", "/remote/out.bin", local, 4)
	if err != nil {
		t.Fatal(err)
	}
	tm.AckOffset(tr.ID, 4)
	if _, err := tm.Interrupt(tr.ID); err != nil {
		t.Fatal(err)
	}
	if err := tm.Resume(tr.ID); err != nil {
		t.Fatal(err)
	}
	fake := &p43Fake{partExists: true, partSize: 4, hashes: map[string]string{"/remote/out.bin": p43SHA(data)}, hashSizes: map[string]int64{"/remote/out.bin": int64(len(data))}}
	if err := tm.ExecuteUpload(tr, local, fake.forward); err != nil {
		t.Fatalf("ExecuteUpload: %v", err)
	}
	fake.mu.Lock()
	if len(fake.writes) == 0 {
		fake.mu.Unlock()
		t.Fatal("no fs_write issued on resume")
	}
	first := fake.writes[0].Offset
	fake.mu.Unlock()
	if first != 4 {
		t.Fatalf("first fs_write offset = %d, want 4 (AckedOffset)", first)
	}
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateDone || got.SHA256Done != got.SHA256 {
		t.Fatalf("state=%s done=%s sha=%s", got.State, got.SHA256Done, got.SHA256)
	}
}

func TestP43_02_AgentDisconnectIsInterrupted(t *testing.T) {
	data := []byte("0123456789")
	local := p43UploadFile(t, data)
	tm := NewTransferManager("")
	tr, err := tm.Create("a1", "upload", "/remote/out.bin", local, 4)
	if err != nil {
		t.Fatal(err)
	}
	fake := &p43Fake{writeErr: &ForwardRefusal{Code: RefusalAgentNotConnected, AgentID: "a1", Message: "agent not connected"}}
	_ = tm.ExecuteUpload(tr, local, fake.forward)
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateInterrupted || got.Reason != TransferReasonAgentDisconnect {
		t.Fatalf("state=%s reason=%s error=%s", got.State, got.Reason, got.Error)
	}
	if got.State == TransferStateFailed {
		t.Fatal("agent disconnect must be interrupted, not failed")
	}
}

func TestP43_02_ServerRestartMarksInterrupted(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "transfers.json")
	local := p43UploadFile(t, []byte("0123456789"))
	tm := NewTransferManager(statePath)
	tr, _ := tm.Create("a1", "upload", "/remote/out.bin", local, 4)
	_, _ = tm.beginExecution(tr.ID)
	before, _ := tm.Get(tr.ID)
	if before.State != TransferStateActive {
		t.Fatalf("precondition state=%s", before.State)
	}
	updated := before.UpdatedAt
	reloaded := NewTransferManager(statePath)
	got, ok := reloaded.Get(tr.ID)
	if !ok {
		t.Fatal("record missing after reload")
	}
	if got.State != TransferStateInterrupted || got.Reason != TransferReasonServerRestart {
		t.Fatalf("state=%s reason=%s", got.State, got.Reason)
	}
	if !got.UpdatedAt.Equal(updated) {
		t.Fatalf("UpdatedAt changed on load: %v -> %v", updated, got.UpdatedAt)
	}
}

func TestP43_02_SourceChangedUpload(t *testing.T) {
	local := p43UploadFile(t, []byte("original"))
	tm := NewTransferManager("")
	tr, err := tm.Create("a1", "upload", "/remote/out.bin", local, 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("modified"), 0644); err != nil {
		t.Fatal(err)
	}
	_ = tm.ExecuteUpload(tr, local, (&p43Fake{}).forward)
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateFailed || got.ErrorCode != TransferErrSourceChanged {
		t.Fatalf("state=%s code=%s error=%s", got.State, got.ErrorCode, got.Error)
	}
}

func TestP43_02_SourceChangedDownload(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "dst.bin")
	original := []byte("original")
	tm := NewTransferManager("")
	tr, _, err := tm.CreateWithOptions("a1", "download", "/remote/src.bin", local, 4, TransferCreateOptions{
		PrecomputedSHA: p43SHA(original), PrecomputedSize: int64(len(original)),
	})
	if err != nil {
		t.Fatal(err)
	}
	fake := &p43Fake{hashes: map[string]string{"/remote/src.bin": p43SHA([]byte("modified"))}, hashSizes: map[string]int64{"/remote/src.bin": 8}}
	_ = tm.ExecuteDownload(tr, local, fake.forward)
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateFailed || got.ErrorCode != TransferErrSourceChanged {
		t.Fatalf("state=%s code=%s error=%s", got.State, got.ErrorCode, got.Error)
	}
}

func TestP43_02_AssembleVerify(t *testing.T) {
	t.Run("upload match", func(t *testing.T) {
		data := []byte("0123456789")
		local := p43UploadFile(t, data)
		tm := NewTransferManager("")
		tr, _ := tm.Create("a1", "upload", "/remote/out.bin", local, 4)
		fake := &p43Fake{hashes: map[string]string{"/remote/out.bin": p43SHA(data)}, hashSizes: map[string]int64{"/remote/out.bin": int64(len(data))}}
		if err := tm.ExecuteUpload(tr, local, fake.forward); err != nil {
			t.Fatal(err)
		}
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateDone || got.SHA256Done != got.SHA256 || got.CompletedAt.IsZero() {
			t.Fatalf("state=%s done=%s sha=%s", got.State, got.SHA256Done, got.SHA256)
		}
		fake.mu.Lock()
		if len(fake.moves) != 1 || fake.moves[0].From != "/remote/out.bin.probe-part" || fake.moves[0].To != "/remote/out.bin" {
			t.Fatalf("moves=%+v", fake.moves)
		}
		fake.mu.Unlock()
	})
	t.Run("upload mismatch", func(t *testing.T) {
		local := p43UploadFile(t, []byte("0123456789"))
		tm := NewTransferManager("")
		tr, _ := tm.Create("a1", "upload", "/remote/out.bin", local, 4)
		fake := &p43Fake{hashes: map[string]string{"/remote/out.bin": strings.Repeat("f", 64)}, hashSizes: map[string]int64{"/remote/out.bin": 10}}
		_ = tm.ExecuteUpload(tr, local, fake.forward)
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateFailed || got.ErrorCode != TransferErrSHAMismatch {
			t.Fatalf("state=%s code=%s", got.State, got.ErrorCode)
		}
	})
	t.Run("download match", func(t *testing.T) {
		data := []byte("0123456789")
		dir := t.TempDir()
		local := filepath.Join(dir, "dst.bin")
		tm := NewTransferManager("")
		tr, _, err := tm.CreateWithOptions("a1", "download", "/remote/src.bin", local, 4, TransferCreateOptions{
			PrecomputedSHA: p43SHA(data), PrecomputedSize: int64(len(data)),
		})
		if err != nil {
			t.Fatal(err)
		}
		fake := &p43Fake{remoteData: map[string][]byte{"/remote/src.bin": data}, hashes: map[string]string{"/remote/src.bin": p43SHA(data)}, hashSizes: map[string]int64{"/remote/src.bin": int64(len(data))}}
		if err := tm.ExecuteDownload(tr, local, fake.forward); err != nil {
			t.Fatal(err)
		}
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateDone || got.SHA256Done != got.SHA256 {
			t.Fatalf("state=%s done=%s sha=%s", got.State, got.SHA256Done, got.SHA256)
		}
		out, err := os.ReadFile(local)
		if err != nil || !bytes.Equal(out, data) {
			t.Fatalf("local result %q err=%v", out, err)
		}
		if _, err := os.Stat(local + ".probe-part"); !os.IsNotExist(err) {
			t.Fatalf("part should be renamed away: err=%v", err)
		}
	})
	t.Run("download mismatch", func(t *testing.T) {
		data := []byte("0123456789")
		bad := []byte("0123456788")
		dir := t.TempDir()
		local := filepath.Join(dir, "dst.bin")
		tm := NewTransferManager("")
		tr, _, _ := tm.CreateWithOptions("a1", "download", "/remote/src.bin", local, 4, TransferCreateOptions{
			PrecomputedSHA: p43SHA(data), PrecomputedSize: int64(len(data)),
		})
		fake := &p43Fake{remoteData: map[string][]byte{"/remote/src.bin": bad}, hashes: map[string]string{"/remote/src.bin": p43SHA(data)}, hashSizes: map[string]int64{"/remote/src.bin": int64(len(data))}}
		_ = tm.ExecuteDownload(tr, local, fake.forward)
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateFailed || got.ErrorCode != TransferErrSHAMismatch {
			t.Fatalf("state=%s code=%s", got.State, got.ErrorCode)
		}
	})
}

func TestV1_P43_CreateIdempotent(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	local := p43UploadFile(t, []byte("idempotent-body"))
	body := map[string]interface{}{"direction": "upload", "remote_path": "/remote/idem.bin", "local_path": local, "chunk_size": 4}
	do := func(key string, payload map[string]interface{}) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/agents/a1/transfer", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		srv.mux.ServeHTTP(rec, req)
		return rec
	}
	first := do("idem-key-1", body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first create = %d body=%s", first.Code, first.Body.String())
	}
	var r1 APIResponse
	_ = json.Unmarshal(first.Body.Bytes(), &r1)
	d1, _ := r1.Data.(map[string]interface{})
	id1, _ := d1["id"].(string)
	second := do("idem-key-1", body)
	if second.Code != http.StatusOK {
		t.Fatalf("second create = %d body=%s", second.Code, second.Body.String())
	}
	var r2 APIResponse
	_ = json.Unmarshal(second.Body.Bytes(), &r2)
	d2, _ := r2.Data.(map[string]interface{})
	if id2, _ := d2["id"].(string); id2 != id1 || id1 == "" {
		t.Fatalf("idempotent id mismatch: %q vs %q", id1, id2)
	}
	other := p43UploadFile(t, []byte("different-body"))
	conflict := do("idem-key-1", map[string]interface{}{"direction": "upload", "remote_path": "/remote/idem.bin", "local_path": other, "chunk_size": 4})
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict create = %d body=%s", conflict.Code, conflict.Body.String())
	}
	var rc APIResponse
	_ = json.Unmarshal(conflict.Body.Bytes(), &rc)
	if rc.Error == nil || rc.Error.Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("conflict error = %+v", rc.Error)
	}
}

func TestV1_P43_Activity(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	active, _ := srv.transferMgr.Create("a1", "download", "/r/active", "", 4096)
	_, _ = srv.transferMgr.beginExecution(active.ID)
	interrupted, _ := srv.transferMgr.Create("a1", "download", "/r/interrupted", "", 4096)
	_, _ = srv.transferMgr.Interrupt(interrupted.ID)
	failed, _ := srv.transferMgr.Create("a1", "download", "/r/failed", "", 4096)
	srv.transferMgr.MarkFailedCode(failed.ID, "SOURCE_CHANGED", "changed")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/transfers/activity", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("activity = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	data, _ := resp.Data.(map[string]interface{})
	if data["active"] != float64(1) || data["interrupted"] != float64(1) || data["failed"] != float64(1) {
		t.Fatalf("activity data = %+v", data)
	}
	if s, _ := data["updated_at"].(string); s == "" {
		t.Fatalf("activity updated_at missing: %+v", data)
	}
}

func TestV1_P43_ResumeNoBody(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	local := p43UploadFile(t, []byte("resume-me-without-body"))
	tr, _, err := srv.transferMgr.CreateWithOptions("a1", "upload", "/remote/resume.bin", local, 4, TransferCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = srv.transferMgr.beginExecution(tr.ID)
	if _, err := srv.transferMgr.Interrupt(tr.ID); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/transfers/"+tr.ID+"/resume", nil)
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp APIResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	data, _ := resp.Data.(map[string]interface{})
	if data["resumed"] != tr.ID || data["local_path"] != local {
		t.Fatalf("resume data = %+v", data)
	}
	got, _ := srv.transferMgr.Get(tr.ID)
	if got.Attempt < 1 || got.LocalPath != local {
		t.Fatalf("attempt=%d local_path=%q", got.Attempt, got.LocalPath)
	}
}

func TestP43_02_CheckpointCadence(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "transfers.json")
	local := p43UploadFile(t, []byte("checkpoint payload"))
	tm := NewTransferManager(statePath)
	tr, err := tm.Create("a1", "upload", "/remote/cp.bin", local, 65536)
	if err != nil {
		t.Fatal(err)
	}
	baseline := tm.writeCount
	const chunks = 20
	for i := 1; i <= chunks; i++ {
		tm.AckOffset(tr.ID, int64(i)*64*1024)
	}
	writes := tm.writeCount - baseline
	if writes > 3 {
		t.Fatalf("durable writes for %d chunks = %d, want <= 3 (throttled)", chunks, writes)
	}
	if _, err := tm.Interrupt(tr.ID); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var docs map[string]FileTransfer
	if err := json.Unmarshal(raw, &docs); err != nil {
		t.Fatalf("state not valid JSON after atomic write: %v", err)
	}
	got := docs[tr.ID]
	if got.State != TransferStateInterrupted || got.AckedOffset != chunks*64*1024 {
		t.Fatalf("persisted state=%s acked=%d", got.State, got.AckedOffset)
	}
	leftovers, _ := filepath.Glob(statePath + ".tmp-*")
	if len(leftovers) != 0 {
		t.Fatalf("atomic temp files left: %v", leftovers)
	}
}
