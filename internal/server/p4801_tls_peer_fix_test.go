package server

// P48-01 — field bugfix v1.21.1 regression + listen-validation battery.
//
// The two field findings:
//   1. StartTLS never called bootstrapPeers, so a TLS-mode server restart
//      returned an empty peers view and never dialled persisted default_peers.
//   2. A peer listen equal to the server's own --addr/--tls-addr was accepted
//      at config time and then retried bind 35 times before giving up.
//
// These cells pin the startup parity (restart dials + reaches connected), the
// listen normalisation/collision rules, the API's named rejection, and the
// single fatal boot log line.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestP48_01_NormalizePeerListen(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{":7701", "*:7701"},
		{"0.0.0.0:7701", "*:7701"},
		{"[::]:7701", "*:7701"},
		{"localhost:7701", "loopback:7701"},
		{"LOCALHOST.:7701", "loopback:7701"},
		{"127.0.0.1:7701", "loopback:7701"},
		{"127.1.2.3:7701", "loopback:7701"},
		{"[::1]:7701", "loopback:7701"},
		{"192.168.1.5:7701", "192.168.1.5:7701"},
		{"EXAMPLE.COM:7701", "example.com:7701"},
		{"", ""},
	}
	for _, tc := range cases {
		got, err := normalizePeerListen(tc.in)
		if err != nil {
			t.Errorf("normalizePeerListen(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("normalizePeerListen(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"7701", ":", ":abc", ":70000"} {
		if _, err := normalizePeerListen(bad); err == nil {
			t.Errorf("normalizePeerListen(%q) accepted malformed listen", bad)
		}
	}

	collide := []struct {
		a, b string
		want bool
	}{
		{":7701", "0.0.0.0:7701", true},
		{":7701", "localhost:7701", true},
		{"0.0.0.0:7701", "192.168.1.5:7701", true},
		{"localhost:7701", "127.0.0.1:7701", true},
		{"[::]:7701", "[::1]:7701", true},
		{"127.0.0.1:7701", "192.168.1.5:7701", false},
		{":7701", ":7702", false},
		{"127.0.0.1:0", "127.0.0.1:0", false},
	}
	for _, tc := range collide {
		na, errA := normalizePeerListen(tc.a)
		nb, errB := normalizePeerListen(tc.b)
		if errA != nil || errB != nil {
			t.Fatalf("normalize(%q,%q): %v / %v", tc.a, tc.b, errA, errB)
		}
		if got := peerListenCollides(na, nb); got != tc.want {
			t.Errorf("collide(%q,%q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func p4801PeerBody(id, listen string, enabled bool) string {
	return fmt.Sprintf(`{"id":%q,"upstream":"ws://127.0.0.1:1/ws","token":"test-token","enabled":%t,"max_agents":8,"listen":%q}`,
		id, enabled, listen)
}

func p4801APIErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Error *APIError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, rec.Body.String())
	}
	if env.Error == nil {
		return ""
	}
	return env.Error.Code
}

func p4801PostPeer(srv *Server, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/peers", strings.NewReader(body)))
	return rec
}

func TestP48_01_PeerListenCollisionRejectedByAPI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", filepath.Join(dir, "servers.json"))
	t.Setenv("PROBE_PEER_SECRET_STORE", filepath.Join(dir, "peer-secrets.json"))
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	srv.addr = "0.0.0.0:7701"
	srv.tlsAddr = "0.0.0.0:7743"

	conflicts := []struct {
		id, listen string
	}{
		{"c-colon", ":7701"},
		{"c-zero", "0.0.0.0:7701"},
		{"c-local", "localhost:7701"},
		{"c-loop", "127.0.0.1:7701"},
		{"c-v6", "[::]:7701"},
		{"c-tls", ":7743"},
		{"c-tls-local", "localhost:7743"},
	}
	for _, tc := range conflicts {
		rec := p4801PostPeer(srv, p4801PeerBody(tc.id, tc.listen, false))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s listen %q: status %d body %s", tc.id, tc.listen, rec.Code, rec.Body.String())
		}
		if code := p4801APIErrorCode(t, rec); code != "PEER_LISTEN_CONFLICT" {
			t.Fatalf("POST %s listen %q: error code %q, want PEER_LISTEN_CONFLICT (%s)", tc.id, tc.listen, code, rec.Body.String())
		}
	}

	rec := p4801PostPeer(srv, p4801PeerBody("c-bad", "7701", false))
	if rec.Code != http.StatusBadRequest || p4801APIErrorCode(t, rec) != "PEER_LISTEN_INVALID" {
		t.Fatalf("POST malformed listen: %d %s", rec.Code, rec.Body.String())
	}

	rec = p4801PostPeer(srv, p4801PeerBody("c-ok", "127.0.0.1:7799", false))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST non-colliding listen: %d %s", rec.Code, rec.Body.String())
	}

	// PUT refuses the same collision and leaves the stored record untouched.
	putRec := httptest.NewRecorder()
	putBody := p4801PeerBody("c-ok", ":7701", false)
	srv.mux.ServeHTTP(putRec, httptest.NewRequest("PUT", "/api/v1/peers/c-ok", strings.NewReader(putBody)))
	if putRec.Code != http.StatusBadRequest || p4801APIErrorCode(t, putRec) != "PEER_LISTEN_CONFLICT" {
		t.Fatalf("PUT colliding listen: %d %s", putRec.Code, putRec.Body.String())
	}
	getRec := httptest.NewRecorder()
	srv.mux.ServeHTTP(getRec, httptest.NewRequest("GET", "/api/v1/peers/c-ok", nil))
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"listen":"127.0.0.1:7799"`) {
		t.Fatalf("stored listen changed after rejected PUT: %d %s", getRec.Code, getRec.Body.String())
	}
}

func TestP48_01_BootPersistedListenCollisionLogsOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "servers.json")
	t.Setenv("PROBE_SERVERS_DB", path)
	t.Setenv("PROBE_PEER_SECRET_STORE", filepath.Join(dir, "peer-secrets.json"))
	doc := serversDoc{
		Version: DefaultPeersDocVersion,
		Local:   serversLocalRecord{ID: "srv-p4801-boot"},
		Peers:   map[string]*peerRecord{},
		DefaultPeers: map[string]*defaultPeerRecord{
			"boot-conflict": {
				ID: "boot-conflict", Upstream: "ws://127.0.0.1:1/ws",
				TokenSealed: "sealed", TokenFP: "fp", Enabled: true,
				Listen: ":7701",
			},
		},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, raw, 0o600); err != nil {
		t.Fatalf("seed servers.json: %v", err)
	}

	buf := p3304CaptureLog(t)
	s := NewServer("0.0.0.0:7701", "test-token", "")
	s.SetTLSPosture(TLSPostureRequire, "0.0.0.0:7743", false)
	s.mux = http.NewServeMux()
	s.registerRoutes()
	defer func() {
		if pm := s.existingPeerManager(); pm != nil {
			pm.stopRuntime("boot-conflict")
		}
		s.registry.Stop()
		s.closeInventory()
	}()

	s.bootstrapPeers()
	time.Sleep(100 * time.Millisecond)

	out := buf.String()
	if got := strings.Count(out, "[peers] boot-conflict: fatal config error:"); got != 1 {
		t.Fatalf("fatal config-time lines = %d, want 1\n%s", got, out)
	}
	if strings.Contains(out, "downstream listener attempt") {
		t.Fatalf("boot collision started a downstream bind retry loop\n%s", out)
	}
	if !strings.Contains(out, "conflicts with server listen") {
		t.Fatalf("fatal line does not name the collision\n%s", out)
	}
	views := s.peerManagerFor().snapshot()
	if len(views) != 1 || views[0].ID != "boot-conflict" {
		t.Fatalf("persisted peer missing from config view: %+v", views)
	}
	if views[0].LinkState == peerStateConnected {
		t.Fatalf("colliding boot peer reported connected: %+v", views[0])
	}
}

func p4801StartTLSTestServer(t *testing.T, tlsAddr, certFile, keyFile string) (*Server, chan error) {
	t.Helper()
	srv := NewServerWithTLSRateLimit("127.0.0.1:1", "test-token", "", certFile, keyFile, "",
		RateLimitConfig{RatePerSec: 10, Burst: 20, MaxConcurrent: 5})
	srv.SetTLSPosture(TLSPostureRequire, tlsAddr, false)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.StartTLS("", "") }()
	if !p3304WaitTCP(t, tlsAddr, true) {
		t.Fatalf("TLS listener %s did not open (err: %v)", tlsAddr, func() error {
			select {
			case e := <-errCh:
				return e
			default:
				return nil
			}
		}())
	}
	return srv, errCh
}

// TestP48_01_TLSRestartBootstrapsDefaultPeer is the field regression: a
// TLS-mode server with one enabled default_peer persisted in servers.json is
// restarted; the new process must bootstrap it, dial the upstream and reach
// link_state connected without any API write.
func TestP48_01_TLSRestartBootstrapsDefaultPeer(t *testing.T) {
	up := p1702StartUpstream(t)
	dir := t.TempDir()
	t.Setenv("PROBE_SERVERS_DB", filepath.Join(dir, "servers.json"))
	t.Setenv("PROBE_PEER_SECRET_STORE", filepath.Join(dir, "peer-secrets.json"))
	t.Setenv("PROBE_SERVER_NAME", "p4801-before")

	caDir := filepath.Join(p3304Dir(t), "ca")
	addr1 := p3304FreeAddr(t)
	res, err := ResolveTLS(TLSWiring{
		Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true,
		TLSAddr: addr1, Addr: "127.0.0.1:1", TLSHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("ResolveTLS: %v", err)
	}

	const id = "p4801-tls-peer"
	srv1, _ := p4801StartTLSTestServer(t, addr1, res.CertFile, res.KeyFile)
	rec := httptest.NewRecorder()
	body := fmt.Sprintf(`{"id":%q,"upstream":%q,"token":"test-token","enabled":true,"max_agents":8}`, id, up.url)
	srv1.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/peers", strings.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("seed POST /api/v1/peers: %d %s", rec.Code, rec.Body.String())
	}
	if p1702AwaitState(t, srv1, id, peerStateConnected, 15*time.Second) == nil {
		t.Fatalf("pre-restart TLS peer never connected")
	}

	// Stop process 1: runtime + TLS listener + stores, leaving only the
	// persisted servers.json + sealed credential store.
	up.s.relayMu.RLock()
	for _, sess := range up.s.relays {
		_ = sess.conn.Close()
	}
	up.s.relayMu.RUnlock()
	srv1.peerManagerFor().stopRuntime(id)
	_ = srv1.Close()
	srv1.closeInventory()
	t.Logf("P48-01 restart: TLS server 1 stopped; persisted default_peer remains in servers.json")

	// Restart into a NEW TLS-mode server from the same document — no POST.
	t.Setenv("PROBE_SERVER_NAME", "p4801-after")
	addr2 := p3304FreeAddr(t)
	srv2, _ := p4801StartTLSTestServer(t, addr2, res.CertFile, res.KeyFile)
	defer func() {
		srv2.peerManagerFor().stopRuntime(id)
		_ = srv2.Close()
		srv2.closeInventory()
	}()

	data := p1702AwaitState(t, srv2, id, peerStateConnected, 20*time.Second)
	if data == nil {
		t.Fatalf("post-restart TLS peer never re-connected (bootstrap gap)")
	}
	if got, _ := data["link_state"].(string); got != peerStateConnected {
		t.Fatalf("post-restart link_state = %q, want %q (last=%v)", got, peerStateConnected, data)
	}
	t.Logf("P48-01 PASS: TLS restart bootstrapped default_peer %s -> link_state=%s", id, peerStateConnected)
}
