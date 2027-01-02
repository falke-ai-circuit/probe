package server

import (
	"bytes"
	"encoding/base64"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p43hFake is an agent stand-in for the P43-05H resume-preflight tests. It
// keeps the part bytes in memory and lets each test select how an old or
// misbehaving agent answers TruncateTo / file_remove.
type p43hFake struct {
	mu           sync.Mutex
	part         []byte
	exists       bool
	isDir        bool
	statErr      map[string]interface{}
	truncateMode string // "", "ok", "ignore", "error"
	removeMode   string // "", "ok", "error", "noop"
	final        []byte
	moved        bool

	writes    []protocol.FSParams
	truncAt   []int64
	removeCnt int
}

func (f *p43hFake) forward(agentID, msgType string, params interface{}) (interface{}, error) {
	p, _ := params.(protocol.FSParams)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch msgType {
	case protocol.TypeFSStat:
		if f.statErr != nil {
			return f.statErr, nil
		}
		if !f.exists {
			return map[string]interface{}{"exists": false, "size": float64(0)}, nil
		}
		mode := "-rw-r--r--"
		if f.isDir {
			mode = "drwxr-xr-x"
		}
		return map[string]interface{}{
			"exists": true, "size": float64(len(f.part)),
			"is_dir": f.isDir, "mode": mode,
		}, nil
	case protocol.TypeFileSave:
		if p.TruncateTo != nil {
			f.truncAt = append(f.truncAt, *p.TruncateTo)
			switch f.truncateMode {
			case "error":
				return map[string]interface{}{"error": "empty data contradicts expected_size", "code": protocol.ErrFSWriteSizeMismatch}, nil
			case "ignore":
				return map[string]interface{}{"written": 0}, nil
			default:
				if len(f.part) > int(*p.TruncateTo) {
					f.part = append([]byte(nil), f.part[:*p.TruncateTo]...)
				}
				f.exists = true
				return map[string]interface{}{"written": 0, "size": float64(len(f.part))}, nil
			}
		}
		f.writes = append(f.writes, p)
		raw, _ := base64.StdEncoding.DecodeString(p.Data)
		if p.Offset > len(f.part) {
			return map[string]interface{}{"error": "offset past eof", "code": "OFFSET_CONFLICT", "actual_size": float64(len(f.part))}, nil
		}
		if p.Offset == 0 && p.Mode == "create" {
			f.part = nil
		}
		if p.Offset+len(raw) > len(f.part) {
			f.part = append(f.part, make([]byte, p.Offset+len(raw)-len(f.part))...)
		}
		copy(f.part[p.Offset:], raw)
		f.exists = true
		return map[string]interface{}{"written": len(raw)}, nil
	case protocol.TypeFileRemove:
		f.removeCnt++
		switch f.removeMode {
		case "error":
			return map[string]interface{}{"error": "remove denied", "code": protocol.ErrInternal}, nil
		case "noop":
			return map[string]interface{}{"deleted": true, "path": p.Path}, nil
		default:
			f.part = nil
			f.exists = false
			return map[string]interface{}{"deleted": true, "path": p.Path}, nil
		}
	case protocol.TypeFSMove:
		f.final = append([]byte(nil), f.part...)
		f.moved = true
		return map[string]interface{}{"moved": true, "from": p.From, "to": p.To}, nil
	case protocol.TypeFSHash:
		data := f.final
		if strings.HasSuffix(p.Path, ".probe-part") {
			data = f.part
		}
		return map[string]interface{}{"sha256": p43SHA(data), "size": float64(len(data))}, nil
	}
	return map[string]interface{}{}, nil
}

func p43hResumeUpload(t *testing.T, data []byte, acked int64, part []byte) (*TransferManager, *FileTransfer, string) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	tm := NewTransferManager("")
	tr, err := tm.Create("a1", "upload", "/remote/out.bin", src, 4)
	if err != nil {
		t.Fatal(err)
	}
	tm.AckOffset(tr.ID, acked)
	if _, err := tm.Interrupt(tr.ID); err != nil {
		t.Fatal(err)
	}
	if err := tm.Resume(tr.ID); err != nil {
		t.Fatal(err)
	}
	_ = part
	return tm, tr, src
}

func TestP43_05H_UploadPartAheadTruncatesAndCompletes(t *testing.T) {
	data := []byte("0123456789")
	part := append([]byte(nil), data[:8]...)
	tm, tr, src := p43hResumeUpload(t, data, 4, part)
	fake := &p43hFake{part: part, exists: true, truncateMode: "ok"}
	if err := tm.ExecuteUpload(tr, src, fake.forward); err != nil {
		t.Fatalf("ExecuteUpload: %v", err)
	}
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateDone || got.SHA256Done != got.SHA256 {
		t.Fatalf("state=%s done=%s sha=%s err=%s", got.State, got.SHA256Done, got.SHA256, got.Error)
	}
	if !bytes.Equal(fake.final, data) {
		t.Fatalf("final bytes %q, want %q", fake.final, data)
	}
	if len(fake.truncAt) != 1 || fake.truncAt[0] != 4 {
		t.Fatalf("truncate calls = %v, want [4]", fake.truncAt)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.writes) != 2 || fake.writes[0].Offset != 4 || fake.writes[1].Offset != 8 {
		t.Fatalf("writes = %+v, want offsets 4,8", fake.writes)
	}
}

func TestP43_05H_PartDivergedCases(t *testing.T) {
	data := []byte("0123456789")
	part := append([]byte(nil), data[:8]...)

	t.Run("i fs_stat error while acked>0", func(t *testing.T) {
		tm, tr, src := p43hResumeUpload(t, data, 4, part)
		fake := &p43hFake{part: part, exists: true, truncateMode: "ok", statErr: map[string]interface{}{"error": "permission denied", "code": protocol.ErrInternal}}
		_ = tm.ExecuteUpload(tr, src, fake.forward)
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateFailed || got.ErrorCode != TransferErrPartDiverged {
			t.Fatalf("state=%s code=%s err=%s", got.State, got.ErrorCode, got.Error)
		}
	})

	t.Run("ii part is not a regular file", func(t *testing.T) {
		tm, tr, src := p43hResumeUpload(t, data, 4, part)
		fake := &p43hFake{part: part, exists: true, isDir: true, truncateMode: "ok"}
		_ = tm.ExecuteUpload(tr, src, fake.forward)
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateFailed || got.ErrorCode != TransferErrPartDiverged {
			t.Fatalf("state=%s code=%s err=%s", got.State, got.ErrorCode, got.Error)
		}
	})

	t.Run("iii remove reports success but part still ahead", func(t *testing.T) {
		tm, tr, src := p43hResumeUpload(t, data, 4, part)
		fake := &p43hFake{part: part, exists: true, truncateMode: "ignore", removeMode: "noop"}
		_ = tm.ExecuteUpload(tr, src, fake.forward)
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateFailed || got.ErrorCode != TransferErrPartDiverged {
			t.Fatalf("state=%s code=%s err=%s", got.State, got.ErrorCode, got.Error)
		}
		if !strings.Contains(got.Error, "file_remove reported success") {
			t.Fatalf("error=%q, want still-ahead message", got.Error)
		}
	})

	t.Run("iv truncate and remove both error", func(t *testing.T) {
		tm, tr, src := p43hResumeUpload(t, data, 4, part)
		fake := &p43hFake{part: part, exists: true, truncateMode: "error", removeMode: "error"}
		_ = tm.ExecuteUpload(tr, src, fake.forward)
		got, _ := tm.Get(tr.ID)
		if got.State != TransferStateFailed || got.ErrorCode != TransferErrPartDiverged {
			t.Fatalf("state=%s code=%s err=%s", got.State, got.ErrorCode, got.Error)
		}
		if len(fake.truncAt) != 1 || fake.removeCnt != 1 {
			t.Fatalf("truncate=%d remove=%d, want 1/1", len(fake.truncAt), fake.removeCnt)
		}
	})
}

func TestP43_05H_OldAgentFallbackRemovesAndRestartsFromZero(t *testing.T) {
	data := []byte("0123456789")
	part := append([]byte(nil), data[:8]...)
	tm, tr, src := p43hResumeUpload(t, data, 4, part)
	// An old agent ignores truncate_to: the call reports success but the part
	// still holds the old bytes, so the re-fs_stat catches it.
	fake := &p43hFake{part: part, exists: true, truncateMode: "ignore", removeMode: "ok"}

	var logBuf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(oldOut)

	if err := tm.ExecuteUpload(tr, src, fake.forward); err != nil {
		t.Fatalf("ExecuteUpload: %v", err)
	}
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateDone || got.SHA256Done != got.SHA256 {
		t.Fatalf("state=%s done=%s sha=%s err=%s", got.State, got.SHA256Done, got.SHA256, got.Error)
	}
	if !bytes.Equal(fake.final, data) {
		t.Fatalf("final bytes %q, want %q", fake.final, data)
	}
	if fake.removeCnt != 1 || len(fake.truncAt) != 1 {
		t.Fatalf("remove=%d truncate=%d, want 1/1", fake.removeCnt, len(fake.truncAt))
	}
	if len(fake.writes) == 0 || fake.writes[0].Offset != 0 {
		t.Fatalf("restart first write offset = %+v, want 0", fake.writes)
	}
	wantLog := "part ahead by 4 bytes, truncate unsupported — restarting from 0"
	if !strings.Contains(logBuf.String(), wantLog) {
		t.Fatalf("log missing %q: %s", wantLog, logBuf.String())
	}
}

func TestP43_05H_DownloadLegTruncatesLocalPart(t *testing.T) {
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
	tm.AckOffset(tr.ID, 4)
	if _, err := tm.Interrupt(tr.ID); err != nil {
		t.Fatal(err)
	}
	if err := tm.Resume(tr.ID); err != nil {
		t.Fatal(err)
	}
	partPath := local + ".probe-part"
	if err := os.WriteFile(partPath, append(append([]byte(nil), data[:4]...), []byte("XXXX")...), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := &p43Fake{
		remoteData: map[string][]byte{"/remote/src.bin": data},
		hashes:     map[string]string{"/remote/src.bin": p43SHA(data)},
		hashSizes:  map[string]int64{"/remote/src.bin": int64(len(data))},
	}
	if err := tm.ExecuteDownload(tr, local, fake.forward); err != nil {
		t.Fatalf("ExecuteDownload: %v", err)
	}
	got, _ := tm.Get(tr.ID)
	if got.State != TransferStateDone || got.SHA256Done != got.SHA256 {
		t.Fatalf("state=%s done=%s sha=%s err=%s", got.State, got.SHA256Done, got.SHA256, got.Error)
	}
	result, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result, data) {
		t.Fatalf("downloaded bytes %q, want %q", result, data)
	}
}
