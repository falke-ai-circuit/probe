package agent

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestP43_05H_TruncateToTruncatesPartBeforeWrite(t *testing.T) {
	a := fsAgentOnDisk(t)
	path := filepath.Join(t.TempDir(), "part.bin")
	if err := os.WriteFile(path, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	envelope := writeEnvelope(t, map[string]interface{}{
		"path": path, "data": "", "truncate_to": 4, "expected_size": 4,
	})
	res := decodeWrite(t, a.handleFSWrite(envelope))
	if res.Size != 4 || !res.Verified {
		t.Fatalf("size=%d verified=%v, want 4/true", res.Size, res.Verified)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != "0123" {
		t.Fatalf("on disk %q, want 0123", string(onDisk))
	}
}

func TestP43_05H_TruncateToThenChunkWrite(t *testing.T) {
	a := fsAgentOnDisk(t)
	path := filepath.Join(t.TempDir(), "part.bin")
	if err := os.WriteFile(path, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	envelope := writeEnvelope(t, map[string]interface{}{
		"path": path, "offset": 4, "data": base64.StdEncoding.EncodeToString([]byte("XY")),
		"truncate_to": 4, "expected_size": 6,
	})
	res := decodeWrite(t, a.handleFSWrite(envelope))
	if res.Written != 2 || res.Size != 6 {
		t.Fatalf("written=%d size=%d, want 2/6", res.Written, res.Size)
	}
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != "0123XY" {
		t.Fatalf("on disk %q, want 0123XY", string(onDisk))
	}
}
