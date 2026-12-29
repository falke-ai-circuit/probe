package server

// P33-18 cells: GET /api/v1/agents/{id}/audit is bounded like GET /api/v1/audit
// (P37-01). Before this unit the handler called s.audit.Query with no limit:
// on the OVH host the gorproxmox audit response was 224 MB in 14.5 s, and the
// agent page waited on it alongside the 909-byte agent row.
//
//   - default bound: no ?limit returns at most DefaultAuditQueryLimit newest rows
//   - clamped ceiling: ?limit= above MaxAuditQueryLimit clamps; invalid → default
//   - agent filter kept: only rows for the path id; ?agent_id cannot override it
//   - from/to windows still apply; response shape is unchanged (ok/data array)

import (
	"fmt"
	"testing"
	"time"
)

// p3318Fixture writes n entries for agent "a1" and n entries for "a2",
// interleaved with a large blob so an unbounded response would be obvious.
func p3318Fixture(t *testing.T, n, payloadBytes int) *AuditLogger {
	t.Helper()
	dir := t.TempDir()
	al := NewAuditLogger(dir + "/audit.jsonl")
	blob := ""
	for i := 0; i < payloadBytes; i++ {
		blob += "x"
	}
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		al.Log(AuditEntry{
			Timestamp: base.Add(time.Duration(i) * time.Second),
			AgentID:   "a2",
			Action:    fmt.Sprintf("a2-act-%04d", i),
			Params:    map[string]any{"blob": blob},
			Result:    "success",
		})
		al.Log(AuditEntry{
			Timestamp:  base.Add(time.Duration(i)*time.Second + time.Millisecond),
			AgentID:    "a1",
			OperatorID: "op1",
			Action:     fmt.Sprintf("act-%04d", i),
			Params:     map[string]any{"blob": blob},
			Result:     "success",
		})
	}
	return al
}

// TestP3318_AgentAuditBoundedByDefault: an unbounded call returns the default
// window of the newest rows for the path agent, not the whole log.
func TestP3318_AgentAuditBoundedByDefault(t *testing.T) {
	n := DefaultAuditQueryLimit + 50
	al := p3318Fixture(t, n, 256)
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	rec := doAuditGET(t, srv, "/api/v1/agents/a1/audit")
	rows := auditRows(t, rec)
	if len(rows) != DefaultAuditQueryLimit {
		t.Fatalf("default agent audit returned %d rows, want default cap %d", len(rows), DefaultAuditQueryLimit)
	}
	wantFirst := fmt.Sprintf("act-%04d", n-DefaultAuditQueryLimit)
	if rows[0]["action"] != wantFirst {
		t.Fatalf("first row = %v, want %s (newest window)", rows[0]["action"], wantFirst)
	}
	if rows[len(rows)-1]["action"] != fmt.Sprintf("act-%04d", n-1) {
		t.Fatalf("last row = %v, want act-%04d", rows[len(rows)-1]["action"], n-1)
	}
	for _, row := range rows {
		if row["agent_id"] != "a1" {
			t.Fatalf("bounded agent audit leaked a row for agent %v", row["agent_id"])
		}
	}
}

// TestP3318_AgentAuditLimitClamped: ?limit= is clamped to the P37-01 ceiling
// and an invalid value falls back to the default, never unbounded.
func TestP3318_AgentAuditLimitClamped(t *testing.T) {
	n := MaxAuditQueryLimit + 100
	al := p3318Fixture(t, n, 16)
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	rec := doAuditGET(t, srv, "/api/v1/agents/a1/audit?limit=999999")
	rows := auditRows(t, rec)
	if len(rows) != MaxAuditQueryLimit {
		t.Fatalf("limit=999999 returned %d rows, want clamped %d", len(rows), MaxAuditQueryLimit)
	}
	if rows[len(rows)-1]["action"] != fmt.Sprintf("act-%04d", n-1) {
		t.Fatalf("last row = %v, want act-%04d", rows[len(rows)-1]["action"], n-1)
	}

	rec = doAuditGET(t, srv, "/api/v1/agents/a1/audit?limit=5")
	if got := len(auditRows(t, rec)); got != 5 {
		t.Fatalf("limit=5 returned %d rows, want 5", got)
	}

	for _, bad := range []string{"abc", "0", "-3", ""} {
		rec = doAuditGET(t, srv, "/api/v1/agents/a1/audit?limit="+bad)
		if got := len(auditRows(t, rec)); got != DefaultAuditQueryLimit {
			t.Fatalf("limit=%q returned %d rows, want default %d", bad, got, DefaultAuditQueryLimit)
		}
	}
}

// TestP3318_AgentAuditFilterKept: the path id is the only agent identity filter
// (?agent_id cannot widen it), and from/to still narrow on the tail path.
func TestP3318_AgentAuditFilterKept(t *testing.T) {
	al := p3318Fixture(t, 30, 32)
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.audit = al

	// ?agent_id=a2 must not override the path id
	rec := doAuditGET(t, srv, "/api/v1/agents/a1/audit?agent_id=a2&limit=10")
	rows := auditRows(t, rec)
	if len(rows) != 10 {
		t.Fatalf("agent_id override attempt returned %d rows, want 10", len(rows))
	}
	for _, row := range rows {
		if row["agent_id"] != "a1" {
			t.Fatalf("agent filter widened to %v", row["agent_id"])
		}
	}

	// from/to window: a1 rows are at base + i*s + 1ms
	rec = doAuditGET(t, srv,
		"/api/v1/agents/a1/audit?from=2026-06-01T00:00:20Z&to=2026-06-01T00:00:25Z&limit=10")
	rows = auditRows(t, rec)
	if len(rows) != 5 {
		t.Fatalf("from/to window returned %d rows, want 5", len(rows))
	}
	if rows[0]["action"] != "act-0020" || rows[4]["action"] != "act-0024" {
		t.Fatalf("from/to window = %v..%v, want act-0020..act-0024", rows[0]["action"], rows[4]["action"])
	}
}
