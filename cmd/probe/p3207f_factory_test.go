package main

// P32-07F — F1 cell: the supervisor connect factory (the mgmt-API payload
// boundary) must refuse an unknown failover_revocation with the value named,
// before building agent.Config. P32-07 passed the raw string through to
// agent.New's degraded fallback — a typo of "strict" became hop-allowed.

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/modes"
)

// TestP3207F_ConnectFactoryRefusesUnknownFailoverRevocation: the factory behind
// POST /api/mgmt/start returns an error naming the offending value for
// failover_revocation "strcit", and no connect mode is registered/started.
func TestP3207F_ConnectFactoryRefusesUnknownFailoverRevocation(t *testing.T) {
	mgr := modes.NewManager("127.0.0.1:0")
	registerFactories(mgr)
	cfg := json.RawMessage(`{"server":"ws://127.0.0.1:1/ws","token":"t","name":"p3207f-mgmt","failover_revocation":"strcit"}`)
	err := mgr.StartMode("connect", cfg)
	if err == nil {
		t.Fatal("StartMode(connect) accepted failover_revocation=strcit, want a named error")
	}
	if !strings.Contains(err.Error(), `"strcit"`) {
		t.Fatalf("error %q does not name the offending value", err.Error())
	}
	if !strings.Contains(err.Error(), "degraded") || !strings.Contains(err.Error(), "strict") {
		t.Fatalf("error %q does not name the valid values", err.Error())
	}
	if m := mgr.GetMode("connect"); m != nil {
		t.Fatalf("a connect mode was registered after the refused start: %v (running=%v)", m, m.IsRunning())
	}
	t.Logf("factory refused: %v", err)
}

// TestP3207F_ConnectFactoryAcceptsValidFailoverRevocation: the same factory
// accepts the valid values (normalised "degraded"/"strict", case-folded, "").
// The mode is built but not started here — only the factory is under test.
func TestP3207F_ConnectFactoryAcceptsValidFailoverRevocation(t *testing.T) {
	mgr := modes.NewManager("127.0.0.1:0")
	registerFactories(mgr)
	for _, tc := range []struct {
		name string
		val  string
	}{
		{"empty-default", ""},
		{"degraded", `"degraded"`},
		{"strict", `"strict"`},
		{"strict-whitespace-case", `" Strict "`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"server":"ws://127.0.0.1:1/ws","token":"t","name":"p3207f-ok"`
			if tc.val != "" {
				raw += `,"failover_revocation":` + tc.val
			}
			raw += "}"
			if err := mgr.StartMode("connect", json.RawMessage(raw)); err != nil {
				t.Fatalf("factory rejected valid failover_revocation=%s: %v", tc.val, err)
			}
			if err := mgr.StopMode("connect"); err != nil {
				t.Fatalf("stop connect mode: %v", err)
			}
		})
	}
}

// TestP3207F_MgmtStartHTTP400NamesValue: the real HTTP boundary — POST
// /api/mgmt/start with an unknown failover_revocation answers 400 with the
// value named, not {"ok":true}.
func TestP3207F_MgmtStartHTTP400NamesValue(t *testing.T) {
	ln, lerr := net.Listen("tcp", "127.0.0.1:0")
	if lerr != nil {
		t.Fatalf("reserve port: %v", lerr)
	}
	addr := ln.Addr().String()
	ln.Close()

	mgr := modes.NewManager(addr)
	registerFactories(mgr)
	go func() { _ = mgr.StartManagementAPI() }()
	defer mgr.StopManagementAPI()

	url := "http://" + addr + "/api/mgmt/start"
	body := `{"mode":"connect","config":{"server":"ws://127.0.0.1:1/ws","token":"t","name":"p3207f-http","failover_revocation":"strcit"}}`
	var resp *http.Response
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, rerr := http.Post(url, "application/json", strings.NewReader(body))
		if rerr == nil {
			resp = r
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if resp == nil {
		t.Fatal("mgmt API did not come up on " + addr)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /api/mgmt/start with failover_revocation=strcit → HTTP %d, want 400\nbody: %s", resp.StatusCode, data)
	}
	// JSON-encoded body escapes the quotes in the error string.
	if !strings.Contains(string(data), `strcit`) {
		t.Fatalf("400 body does not name the offending value: %s", data)
	}
	if strings.Contains(string(data), `"ok":true`) {
		t.Fatalf("400 body reports ok:true: %s", data)
	}
	if m := mgr.GetMode("connect"); m != nil {
		t.Fatalf("connect mode exists after HTTP 400: %v", m)
	}
	t.Logf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(data)))
}
