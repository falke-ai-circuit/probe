package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// P37-01 cells: GET /api/v1/audit must never return an unbounded payload and a
// limited query must not scan the whole JSONL file.
//
//   - limit=5 on a fixture of large rows → exactly 5 rows, body < 1 MB
//   - no limit → DefaultAuditQueryLimit rows (the newest ones), not the whole log
//   - limit above the ceiling → clamped to MaxAuditQueryLimit
//   - from/to filters still apply on the tail path

// auditQueryFixture writes n entries with a payload of payloadBytes each and
// returns the AuditLogger plus the actions in write order.
func auditQueryFixture(t *testing.T, n, payloadBytes int) (*AuditLogger, []string) {
	t.Helper()
	dir := t.TempDir()
	al := NewAuditLogger(dir + "/audit.jsonl")
	blob := strings.Repeat("x", payloadBytes)
	actions := make([]string, 0, n)
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		action := fmt.Sprintf("act-%04d", i)
		al.Log(AuditEntry{
			Timestamp:  base.Add(time.Duration(i) * time.Second),
			AgentID:    "a1",
			OperatorID: "op1",
			Action:     action,
			Params:     map[string]any{"blob": blob},
			Result:     "success",
		})
		actions = append(actions, action)
	}
	return al, actions
}

func doAuditGET(t *testing.T, srv *Server, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", target, nil)
	srv.mux.ServeHTTP(rec, req)
	return rec
}

func auditRows(t *testing.T, rec *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var apiResp APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &apiResp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !apiResp.OK {
		t.Fatalf("expected ok=true")
	}
	data, ok := apiResp.Data.([]interface{})
	if !ok {
		t.Fatalf("expected array data, got %T", apiResp.Data)
	}
	rows := make([]map[string]any, 0, len(data))
	for _, d := range data {
		rows = append(rows, d.(map[string]any))
	}
	return rows
}

// TestP37_01_LimitSmallPayload is cell (a): limit=5 on rows of ~150 KB returns
// exactly 5 rows and a body under 1 MB — the old handler returned 231 MB on the
// real file and >300 KB even with limit=5.
func TestP37_01_LimitSmallPayload(t *testing.T) {
	al, actions := auditQueryFixture(t, 20, 150_000)
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	rec := doAuditGET(t, srv, "/api/v1/audit?limit=5")
	rows := auditRows(t, rec)

	if len(rows) != 5 {
		t.Fatalf("limit=5 returned %d rows, want 5", len(rows))
	}
	if got := len(rec.Body.Bytes()); got >= 1024*1024 {
		t.Fatalf("limit=5 body = %d bytes, want < 1 MB", got)
	}
	// The 5 rows must be the newest 5, in chronological order.
	for i, row := range rows {
		want := actions[len(actions)-5+i]
		if row["action"] != want {
			t.Fatalf("row %d action = %v, want %s", i, row["action"], want)
		}
	}
}

// TestP37_01_UnboundedIsCapped is cell (b): a GET with no limit returns the
// DefaultAuditQueryLimit newest rows, never the whole log.
func TestP37_01_UnboundedIsCapped(t *testing.T) {
	n := DefaultAuditQueryLimit + 50
	al, actions := auditQueryFixture(t, n, 16)
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	rec := doAuditGET(t, srv, "/api/v1/audit")
	rows := auditRows(t, rec)

	if len(rows) != DefaultAuditQueryLimit {
		t.Fatalf("unbounded GET returned %d rows, want default cap %d", len(rows), DefaultAuditQueryLimit)
	}
	if rows[0]["action"] != actions[n-DefaultAuditQueryLimit] {
		t.Fatalf("first row = %v, want %s (the newest window)", rows[0]["action"], actions[n-DefaultAuditQueryLimit])
	}
	if rows[len(rows)-1]["action"] != actions[n-1] {
		t.Fatalf("last row = %v, want %s", rows[len(rows)-1]["action"], actions[n-1])
	}
}

// TestP37_01_LimitAboveCapClamped is cell (c): ?limit= above MaxAuditQueryLimit
// is clamped to the ceiling (chosen semantics: clamp, not 400).
func TestP37_01_LimitAboveCapClamped(t *testing.T) {
	if ClampAuditLimit(0) != DefaultAuditQueryLimit || ClampAuditLimit(-3) != DefaultAuditQueryLimit {
		t.Fatalf("ClampAuditLimit(0/-3) must give the default %d", DefaultAuditQueryLimit)
	}
	if ClampAuditLimit(MaxAuditQueryLimit+1) != MaxAuditQueryLimit {
		t.Fatalf("ClampAuditLimit(above cap) must clamp to %d", MaxAuditQueryLimit)
	}
	if ClampAuditLimit(7) != 7 {
		t.Fatalf("ClampAuditLimit(7) must be 7")
	}

	n := MaxAuditQueryLimit + 100
	al, actions := auditQueryFixture(t, n, 8)
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	rec := doAuditGET(t, srv, "/api/v1/audit?limit=999999")
	rows := auditRows(t, rec)
	if len(rows) != MaxAuditQueryLimit {
		t.Fatalf("limit=999999 returned %d rows, want clamped %d", len(rows), MaxAuditQueryLimit)
	}
	if rows[len(rows)-1]["action"] != actions[n-1] {
		t.Fatalf("last row = %v, want %s", rows[len(rows)-1]["action"], actions[n-1])
	}

	// A non-numeric limit falls back to the default rather than unbounded.
	rec = doAuditGET(t, srv, "/api/v1/audit?limit=abc")
	if got := len(auditRows(t, rec)); got != DefaultAuditQueryLimit {
		t.Fatalf("limit=abc returned %d rows, want default %d", got, DefaultAuditQueryLimit)
	}
}

// TestP37_01_TailPathFilters keeps the filtered semantics: from/to, agent_id
// and action still narrow the result on the tail reader, in chronological order.
func TestP37_01_TailPathFilters(t *testing.T) {
	al, _ := auditQueryFixture(t, 30, 64)
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	// Entries are at 2026-06-01T00:00:00Z + i seconds.
	rec := doAuditGET(t, srv, "/api/v1/audit?from=2026-06-01T00:00:20Z&to=2026-06-01T00:00:24Z&limit=10")
	rows := auditRows(t, rec)
	if len(rows) != 5 {
		t.Fatalf("from/to window returned %d rows, want 5", len(rows))
	}
	if rows[0]["action"] != "act-0020" || rows[4]["action"] != "act-0024" {
		t.Fatalf("from/to window = %v..%v, want act-0020..act-0024", rows[0]["action"], rows[4]["action"])
	}

	rec = doAuditGET(t, srv, "/api/v1/audit?action=act-0007&limit=10")
	rows = auditRows(t, rec)
	if len(rows) != 1 || rows[0]["action"] != "act-0007" {
		t.Fatalf("action filter returned %d rows, want 1 (act-0007)", len(rows))
	}

	rec = doAuditGET(t, srv, "/api/v1/audit?agent_id=nobody&limit=10")
	if got := len(auditRows(t, rec)); got != 0 {
		t.Fatalf("agent_id=nobody returned %d rows, want 0", got)
	}
}

// TestP37_01_LimitedQueryReadsTailOnly pins the read bound itself: on a file
// much larger than one window, ?limit=5 must read only tail bytes (the old
// Query scanned every line of the whole file to return 5 rows).
func TestP37_01_LimitedQueryReadsTailOnly(t *testing.T) {
	al, actions := auditQueryFixture(t, 4000, 600) // ~2.4 MB file, 4000 lines
	info, err := os.Stat(al.filePath)
	if err != nil {
		t.Fatalf("stat fixture: %v", err)
	}
	if info.Size() < 1<<20 {
		t.Fatalf("fixture too small: %d bytes", info.Size())
	}
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	rec := doAuditGET(t, srv, "/api/v1/audit?limit=5")
	rows := auditRows(t, rec)
	if len(rows) != 5 {
		t.Fatalf("limit=5 returned %d rows, want 5", len(rows))
	}
	if rows[4]["action"] != actions[len(actions)-1] {
		t.Fatalf("last row = %v, want %s", rows[4]["action"], actions[len(actions)-1])
	}

	al.mu.Lock()
	read := al.scanBytes
	al.mu.Unlock()
	if read == 0 {
		t.Fatalf("limited query read 0 bytes counted — tail path not taken (full scan?)")
	}
	if read >= info.Size()/4 {
		t.Fatalf("limit=5 read %d of %d bytes — not a tail read", read, info.Size())
	}
}

// TestP37_01_TailReaderBoundary exercises the chunk boundary directly: a line
// that straddles a 256 KB window must still parse, and the reader must not need
// the whole file to return the last rows.
func TestP37_01_TailReaderBoundary(t *testing.T) {
	// 9 rows of ~100 KB → ~900 KB: the tail window lands mid-line.
	al, actions := auditQueryFixture(t, 9, 100_000)
	// Sanity: the file really is larger than one 256 KB window.
	info, err := os.Stat(al.filePath)
	if err != nil || info.Size() <= 256*1024 {
		t.Fatalf("fixture too small for the boundary cell: %v %v", info, err)
	}

	got := al.Query(AuditFilter{Limit: 3})
	if len(got) != 3 {
		t.Fatalf("tail query returned %d rows, want 3", len(got))
	}
	for i, e := range got {
		if want := actions[len(actions)-3+i]; e.Action != want {
			t.Fatalf("row %d action = %q, want %q", i, e.Action, want)
		}
	}
}
