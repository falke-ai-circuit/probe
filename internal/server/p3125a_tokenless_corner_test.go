package server

// P31-25A — THE TOKENLESS CORNER FAILS CLOSED, and --require-api-auth cannot
// be voided.
//
// The defect, as measured at the base commit: internal/server/server_token.go
// returns TRUE from isValidToken for EVERY value when s.token == "" ("no auth
// configured"). Every admission path consumes that predicate, so a server
// started with `--token "" --require-api-auth` satisfies the enforcement gate
// with an empty header and admits everybody. The flag is not absent, it is
// VOIDED — and the operator reads "auth required" and is wrong.
//
// The ruling this file pins is A1: --require-api-auth wins. The genuine
// "auth deliberately off" configuration (no token AND no flag) still admits —
// that is the no-regression cell below, and breaking it would be A2 by
// accident. What must stop is the empty-token short-circuit standing in for
// the enforcement decision.
//
// Every cell here is BLACK BOX against the pre-existing surface: the mux, the
// /ws upgrade, and the standard logger. Nothing in this file references a
// symbol that does not exist at the base commit, so the RED run below is a
// failing assertion and not a build error.

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// p3125aTokenless builds a server with NO fleet token — the corner — with the
// enforcement flag in the state the case needs, and an e2e posture the caller
// chooses. It deliberately uses only NewServer + the public setters plus the
// same route registration both entrypoints use.
func p3125aTokenless(t *testing.T, requireAuth bool, e2e bool) (*Server, *httptest.Server, *bytes.Buffer, func()) {
	t.Helper()
	t.Setenv("PROBE_SERVERS_DB", t.TempDir()+"/servers.json")
	srv := NewServer("", "", "")
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	// P23-14 precedent: --e2e with an empty token stays inactive, so the
	// e2e=false and e2e=true tokenless configurations are the same wire
	// posture; the flag is set anyway so the caller's intent is explicit.
	srv.SetE2E("", e2e)

	// The warning is a boot-time line, emitted where the entrypoints set the
	// posture. Capturing the log around the setter is how this file observes a
	// boot decision without starting a listener.
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	srv.SetRequireAPIAuth(requireAuth)
	log.SetOutput(prev)

	ts := httptest.NewServer(srv.mux)
	return srv, ts, &buf, func() {
		ts.Close()
		srv.registry.Stop()
	}
}

// p3125aGet drives one request through the real mux and returns the status.
func p3125aGet(t *testing.T, srv *Server, method, path, auth string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	return rec.Code
}

// TestP3125A_TokenlessRequireAPIAuthRefusesHTTP is acceptance floor 1: with no
// token configured and --require-api-auth passed, all three named families
// answer 401. The header variants matter on their own: at the base commit the
// tokenless short-circuit admits the ABSENT header and every Bearer value
// alike, so a fix that only special-cases "" would pass the first row and
// leave the flag voided for the rest.
func TestP3125A_TokenlessRequireAPIAuthRefusesHTTP(t *testing.T) {
	srv, _, _, cleanup := p3125aTokenless(t, true, true)
	defer cleanup()
	if srv.token != "" {
		t.Fatalf("fixture is not tokenless: token = %q", srv.token)
	}

	cases := []struct{ name, method, path, auth string }{
		{"agents, no header", http.MethodGet, "/api/agents", ""},
		{"agents, empty bearer", http.MethodGet, "/api/agents", "Bearer "},
		{"agents, arbitrary bearer", http.MethodGet, "/api/agents", "Bearer anything-at-all"},
		{"agent route, no header", http.MethodPost, "/api/agent/a1/fs-stat", ""},
		{"agent route, arbitrary bearer", http.MethodPost, "/api/agent/a1/fs-stat", "Bearer anything-at-all"},
		{"download, no header", http.MethodGet, "/download/PROBE_v1.exe", ""},
		{"download, arbitrary bearer", http.MethodGet, "/download/PROBE_v1.exe", "Bearer anything-at-all"},
		{"v1 agents, no header", http.MethodGet, "/api/v1/agents", ""},
	}
	for _, tc := range cases {
		got := p3125aGet(t, srv, tc.method, tc.path, tc.auth)
		if got != http.StatusUnauthorized {
			t.Fatalf("%s: %s %s = %d, want 401 — --require-api-auth on a tokenless server must refuse, and a flag that admits everyone is the defect",
				tc.name, tc.method, tc.path, got)
		}
	}
}

// TestP3125A_TokenlessAuthOffStillAdmits is the no-regression half of A1. No
// token and the flag UNSET is the genuine "auth deliberately off" deployment;
// it must keep admitting. If this cell goes red the unit has implemented A2 by
// accident, which was rejected: it converts a security fix into a fleet-wide
// deploy event.
func TestP3125A_TokenlessAuthOffStillAdmits(t *testing.T) {
	srv, _, _, cleanup := p3125aTokenless(t, false, true)
	defer cleanup()

	if got := p3125aGet(t, srv, http.MethodGet, "/api/agents", ""); got == http.StatusUnauthorized {
		t.Fatalf("GET /api/agents = 401 on a tokenless server with the flag UNSET — the deliberately-off configuration must still admit, or this unit shipped A2")
	}
	// And a download request gets past admission too (404 for a missing file
	// is fine; 401 is not).
	if got := p3125aGet(t, srv, http.MethodGet, "/download/absent.exe", ""); got == http.StatusUnauthorized {
		t.Fatalf("GET /download/absent.exe = 401 on the deliberately-off configuration — admission was broken by the fix")
	}
}

// TestP3125A_TokenlessWSUpgradeRefusedByFlag is acceptance floor 2. The
// adjacent cell at p3121_f5_token_test.go:404 ("absent header refused") passes
// at the base commit only because its fixture carries a token; the TOKENLESS
// variant is the unowned corner this cell adds.
func TestP3125A_TokenlessWSUpgradeRefusedByFlag(t *testing.T) {
	srv, ts, _, cleanup := p3125aTokenless(t, true, true)
	defer cleanup()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err == nil {
		conn.Close()
		t.Fatalf("tokenless WS upgrade with NO Authorization header SUCCEEDED under --require-api-auth — the flag was voided at the socket the sealed handshake runs on")
	}
	code := 0
	if resp != nil {
		code = resp.StatusCode
	}
	if code != http.StatusUnauthorized {
		t.Fatalf("tokenless WS refusal status = %d, want 401", code)
	}
	if srv.requireAPIAuth != true {
		t.Fatalf("fixture lost the flag: requireAPIAuth = %v", srv.requireAPIAuth)
	}
}

// TestP3125A_TokenlessWSAuthOffStillUpgrades is floor 2's negative control and
// the WS half of the no-regression rule: the flag unset and no token keeps the
// socket open, exactly as p3110_open_door_test.go measures B3 at the base
// commit. A fix that closes this is A2 wearing A1's clothes.
func TestP3125A_TokenlessWSAuthOffStillUpgrades(t *testing.T) {
	_, ts, _, cleanup := p3125aTokenless(t, false, true)
	defer cleanup()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("tokenless WS upgrade with the flag UNSET was refused (%d, %v) — the deliberately-off configuration must still admit", code, err)
	}
	conn.Close()
}

// TestP3125A_TokenlessBootNamesAuthOff is acceptance floor 3: the tokenless
// posture is NAMED at boot, not left to a generic log line. The warning is
// emitted by the same setter both entrypoints call for the posture
// (cmd/probe/serve.go, cmd/probe-server/main.go -> SetRequireAPIAuth), so this
// cell observes the boot decision at the one place a boot can make it.
func TestP3125A_TokenlessBootNamesAuthOff(t *testing.T) {
	_, _, offLog, cleanup := p3125aTokenless(t, false, true)
	defer cleanup()
	if !strings.Contains(offLog.String(), "tokenless: API auth OFF") {
		t.Fatalf("boot with no token and no --require-api-auth did not name the posture; log was:\n%s", offLog.String())
	}

	_, _, onLog, cleanup2 := p3125aTokenless(t, true, true)
	defer cleanup2()
	if !strings.Contains(onLog.String(), "tokenless: API auth ON") {
		t.Fatalf("boot with no token AND --require-api-auth did not name the refuse-all posture; log was:\n%s", onLog.String())
	}
}

// TestP3125A_TokenlessE2EOffCannotBeSilent is acceptance floor 4. --e2e=false
// with no token is the maximally open configuration: no credential and no
// encryption. It may exist (A2 was rejected), but it cannot arise SILENTLY —
// the boot must name it — and the enforcement flag must still bite on it, so
// the same server can never be both unlabelled and unguardable.
func TestP3125A_TokenlessE2EOffCannotBeSilent(t *testing.T) {
	srv, _, buf, cleanup := p3125aTokenless(t, false, false)
	defer cleanup()

	if got := buf.String(); !strings.Contains(got, "TOKENLESS_OPEN_PLAINTEXT") {
		t.Fatalf("tokenless + --e2e=false produced no NAMED open-plaintext warning; log was:\n%s", got)
	}
	if srv.token != "" {
		t.Fatalf("fixture is not tokenless: token = %q", srv.token)
	}

	// The same corner WITH the flag: the declaration changes to the refuse-all
	// name and the enforcement bites, so the open posture is never the only
	// reachable state of a tokenless server.
	srv2, _, buf2, cleanup2 := p3125aTokenless(t, true, false)
	defer cleanup2()
	if got := buf2.String(); strings.Contains(got, "API auth OFF") {
		t.Fatalf("tokenless + --e2e=false + --require-api-auth still declared auth OFF; log was:\n%s", got)
	}
	if code := p3125aGet(t, srv2, http.MethodGet, "/api/agents", ""); code != http.StatusUnauthorized {
		t.Fatalf("tokenless + --e2e=false + --require-api-auth: GET /api/agents = %d, want 401", code)
	}
}
