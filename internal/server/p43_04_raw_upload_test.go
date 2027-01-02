package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p4304RawConn is a minimal fake agent for the raw chunk upload route: it
// answers fs_stat with the part size and fs_write by advancing that size.
type p4304RawConn struct {
	srv  *Server
	mu   sync.Mutex
	size int64
}

func (c *p4304RawConn) reply(env protocol.Envelope, typ string, result interface{}) error {
	raw, _ := json.Marshal(result)
	c.srv.pendingMu.Lock()
	ch := c.srv.pendingReqs[env.ID]
	c.srv.pendingMu.Unlock()
	if ch != nil {
		ch <- protocol.Envelope{ID: env.ID, Type: typ, Result: raw}
	}
	return nil
}

func (c *p4304RawConn) WriteJSON(v interface{}) error {
	env, ok := v.(protocol.Envelope)
	if !ok {
		return nil
	}
	switch env.Type {
	case protocol.TypeFSStat:
		c.mu.Lock()
		size := c.size
		c.mu.Unlock()
		return c.reply(env, protocol.TypeFSStatResult, map[string]interface{}{
			"exists": true, "size": float64(size),
		})
	case protocol.TypeFileSave:
		var p protocol.FSParams
		_ = json.Unmarshal(env.Params, &p)
		raw, _ := base64.StdEncoding.DecodeString(p.Data)
		c.mu.Lock()
		c.size = int64(p.Offset) + int64(len(raw))
		c.mu.Unlock()
		return c.reply(env, protocol.TypeFileSaveResult, map[string]interface{}{"written": len(raw)})
	}
	return nil
}

func (c *p4304RawConn) WriteMessage(int, []byte) error { return nil }
func (c *p4304RawConn) Close() error                   { return nil }

// TestP43_04_RawUploadIdempotencyKey verifies the browser raw-upload leg
// carries Idempotency-Key into one transfer record: the same key across two
// chunks returns the same upload_id and leaves exactly one row, with the
// direction and remote path the Transfers list will show.
func TestP43_04_RawUploadIdempotencyKey(t *testing.T) {
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	attachConn(srv, "raw-agent", &p4304RawConn{srv: srv})

	post := func(offset int, body string) (int, map[string]interface{}) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/agents/raw-agent/fs/upload?path=/remote/raw.bin", strings.NewReader(body))
		req.Header.Set("X-Probe-Offset", strconv.Itoa(offset))
		req.Header.Set("Idempotency-Key", "raw-key-1")
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		var resp APIResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v body=%s", err, rec.Body.String())
		}
		data, _ := resp.Data.(map[string]interface{})
		return rec.Code, data
	}

	code1, d1 := post(0, "abc")
	if code1 != http.StatusAccepted {
		t.Fatalf("first chunk status=%d data=%+v", code1, d1)
	}
	code2, d2 := post(3, "def")
	if code2 != http.StatusAccepted {
		t.Fatalf("second chunk status=%d data=%+v", code2, d2)
	}
	id1, _ := d1["upload_id"].(string)
	id2, _ := d2["upload_id"].(string)
	if id1 == "" || id1 != id2 {
		t.Fatalf("upload_id first=%q second=%q; same Idempotency-Key must reuse one record", id1, id2)
	}
	list := srv.transferMgr.List()
	if len(list) != 1 {
		t.Fatalf("transfer rows = %d, want 1", len(list))
	}
	tr := list[0]
	if tr.IdemKey != "raw-key-1" || tr.Direction != "upload" || tr.RemotePath != "/remote/raw.bin" {
		t.Fatalf("record key=%q direction=%q remote=%q", tr.IdemKey, tr.Direction, tr.RemotePath)
	}
	if tr.AckedOffset != 6 {
		t.Fatalf("acked_offset = %d, want 6", tr.AckedOffset)
	}
}
