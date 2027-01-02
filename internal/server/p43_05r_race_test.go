package server

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

type p4305rPartFake struct {
	mu        sync.Mutex
	part      []byte
	writes    int
	firstSave func()
}

func (f *p4305rPartFake) forward(agentID, msgType string, params interface{}) (interface{}, error) {
	p, _ := params.(protocol.FSParams)
	switch msgType {
	case protocol.TypeFSStat:
		f.mu.Lock()
		n := len(f.part)
		f.mu.Unlock()
		return map[string]interface{}{"exists": n > 0, "size": float64(n)}, nil
	case protocol.TypeFileSave:
		raw, _ := base64.StdEncoding.DecodeString(p.Data)
		f.mu.Lock()
		cb := f.firstSave
		f.firstSave = nil
		f.mu.Unlock()
		if cb != nil {
			cb()
		}
		f.mu.Lock()
		if p.Offset > len(f.part) {
			f.mu.Unlock()
			return map[string]interface{}{"error": "offset past eof", "code": "OFFSET_CONFLICT", "actual_size": float64(len(f.part))}, nil
		}
		if p.Offset == len(f.part) {
			f.part = append(f.part, raw...)
		} else {
			end := p.Offset + len(raw)
			if end > len(f.part) {
				f.part = append(f.part, make([]byte, end-len(f.part))...)
			}
			copy(f.part[p.Offset:end], raw)
		}
		f.writes++
		n := len(raw)
		f.mu.Unlock()
		return map[string]interface{}{"written": n}, nil
	case protocol.TypeFSMove:
		f.mu.Lock()
		n := len(f.part)
		f.mu.Unlock()
		return map[string]interface{}{"from": p.From, "to": p.To, "size": float64(n)}, nil
	case protocol.TypeFSHash:
		f.mu.Lock()
		data := append([]byte(nil), f.part...)
		f.mu.Unlock()
		return map[string]interface{}{"sha256": p43SHA(data), "size": float64(len(data))}, nil
	}
	return map[string]interface{}{}, nil
}

// TestP43_05R_ImmediateResumeSerializesExecutor reproduces the live L1 race:
// interrupt while a chunk is in flight, resume immediately, and start the new
// executor before the old one returned. The old attempt must stop at the
// attempt boundary (no concurrent writer), and resume must not fail
// PART_DIVERGED because the part advanced past the snapshot acked offset.
func TestP43_05R_ImmediateResumeSerializesExecutor(t *testing.T) {
	data := []byte("0123456789abcdefghij")
	src := filepath.Join(t.TempDir(), "src.bin")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	tm := NewTransferManager("")
	tr, err := tm.Create("agent-1", "upload", "/remote/dst.bin", src, 4)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	fake := &p4305rPartFake{firstSave: func() {
		close(started)
		<-release
	}}
	oldDone := make(chan error, 1)
	go func() { oldDone <- tm.ExecuteUpload(tr, src, fake.forward) }()
	<-started
	if _, err := tm.Interrupt(tr.ID); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	if err := tm.Resume(tr.ID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	newDone := make(chan error, 1)
	go func() { newDone <- tm.ExecuteUpload(tr, src, fake.forward) }()
	close(release)
	if err := <-oldDone; err != nil {
		t.Fatalf("old executor: %v", err)
	}
	if err := <-newDone; err != nil {
		t.Fatalf("new executor: %v", err)
	}
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateDone {
		t.Fatalf("state=%s error=%s error_code=%s acked=%d", got.State, got.Error, got.ErrorCode, got.AckedOffset)
	}
	if got.SHA256Done != p43SHA(data) || got.SHA256 != got.SHA256Done {
		t.Fatalf("sha mismatch done=%s want=%s", got.SHA256Done, p43SHA(data))
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.writes != len(data)/4 {
		t.Fatalf("writes=%d want %d (old executor must not overlap new attempt)", fake.writes, len(data)/4)
	}
	if string(fake.part) != string(data) {
		t.Fatalf("part bytes mismatch: %q", string(fake.part))
	}
	if !strings.HasPrefix(got.PartPath, "/remote/") {
		t.Fatalf("part_path=%s", got.PartPath)
	}
}
