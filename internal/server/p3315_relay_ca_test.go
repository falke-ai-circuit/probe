package server

// P33-15 — peer relay wss:// CA verification (P33-10 §3 measured the gap).
//
// A default_peer uplink may now carry a ca_pem (the same public PEM the
// builder embeds). The peer record persists it, GET/PUT carry it, and
// buildRelay hands it to relay.Config.UpstreamCAPEM so the relay dials a
// wss:// upstream under the recorded CA without PROBE_TLS_SKIP_VERIFY.
// Wrong or missing CA still fails closed: NO skip-verify arm exists on the
// ca_pem path, and a missing CA keeps the P19-01 loud refusal.
//
//	TestP3315_PeerCAPEMRoundTrip   POST/PUT/GET accept and show ca_pem;
//	                               invalid PEM and key material are refused.
//	TestP3315_RelayWSSWithCA       positive: wss peer uplink verifies with the
//	                               recorded ca_pem, skip-verify unset.
//	TestP3315_RelayWSSWrongCA      negative: a different CA fails the handshake.
//	TestP3315_RelayWSSMissingCA    negative: no CA keeps the loud refusal.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// p3315Cert mints a self-signed certificate valid for 127.0.0.1/localhost.
// The same bytes serve as the upstream's TLS identity and as its ca_pem
// trust anchor (the self-signed-leaf anchor the builder accepts, P33-07F).
func p3315Cert(t *testing.T, cn string) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("X509KeyPair: %v", err)
	}
	return pair, string(certPEM)
}

// p3315Upstream is a TLS upstream server that accepts relay_register at /ws.
type p3315Upstream struct {
	srv *httptest.Server
	s   *Server
	url string
}

func p3315StartWSSUpstream(t *testing.T, pair tls.Certificate) *p3315Upstream {
	t.Helper()
	t.Setenv("PROBE_SERVERS_DB", filepath.Join(t.TempDir(), "servers.json"))
	up := NewServer("", "test-token", "")
	up.SetVersion("v1.20.0-p3315")
	up.mux = http.NewServeMux()
	up.registerRoutes()
	srv := httptest.NewUnstartedServer(up.mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
		up.registry.Stop()
		up.closeInventory()
	})
	up.inventory().localID() // pin the upstream doc before the dialer re-points the env
	addr := srv.Listener.Addr().String()
	return &p3315Upstream{srv: srv, s: up, url: "wss://" + addr + "/ws"}
}

// p3315PeerServer builds the dialing server with one peer whose ca_pem is
// set when non-empty. PROBE_TLS_SKIP_VERIFY is forced off for the cell.
func p3315PeerServer(t *testing.T, upstreamURL, caPEM string) *Server {
	t.Helper()
	t.Setenv("PROBE_TLS_SKIP_VERIFY", "")
	protocol.SetSkipVerify(false)
	t.Setenv("PROBE_SERVERS_DB", filepath.Join(t.TempDir(), "servers.json"))
	t.Setenv("PROBE_PEER_SECRET_STORE", filepath.Join(t.TempDir(), "peer-secrets.json"))
	t.Setenv("PROBE_SERVER_NAME", "dialer")
	srv, cleanup := newV1TestServer(t)
	t.Cleanup(cleanup)
	srv.addr = "localhost:7700"
	srv.SetVersion("v1.20.0-p3315")

	body := map[string]any{
		"id": "p3315-peer", "upstream": upstreamURL, "token": "test-token",
		"enabled": true, "max_agents": 8,
	}
	if caPEM != "" {
		body["ca_pem"] = caPEM
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/v1/peers", strings.NewReader(string(raw)))
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/peers: status %d body %s", rec.Code, rec.Body.String())
	}
	t.Cleanup(func() { srv.peerManagerFor().stopRuntime("p3315-peer") })
	return srv
}

func TestP3315_PeerCAPEMRoundTrip(t *testing.T) {
	cur, _ := p3315Cert(t, "p3315-a")
	needle := strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cur.Certificate[0]})))

	t.Setenv("PROBE_PEER_SECRET_STORE", filepath.Join(t.TempDir(), "peer-secrets.json"))
	srv, cleanup := newV1TestServer(t)
	defer cleanup()
	// disabled so the rig never dials while the API shape is checked
	post := `{"id":"ca-peer","upstream":"ws://127.0.0.1:1/ws","token":"test-token","enabled":false}`
	req := httptest.NewRequest("POST", "/api/v1/peers", strings.NewReader(post))
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST: status %d body %s", rec.Code, rec.Body.String())
	}

	// PUT accepts ca_pem and GET shows it
	putBody, _ := json.Marshal(map[string]any{"upstream": "ws://127.0.0.1:1/ws", "ca_pem": needle})
	req = httptest.NewRequest("PUT", "/api/v1/peers/ca-peer", strings.NewReader(string(putBody)))
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT ca_pem: status %d body %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/v1/peers/ca-peer", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: status %d body %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data peerConfigView `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if env.Data.CAPEM != needle {
		t.Fatalf("GET ca_pem = %q, want the posted PEM", env.Data.CAPEM)
	}

	// a PUT that omits ca_pem keeps the stored CA (routine PUT cannot drop it)
	req = httptest.NewRequest("PUT", "/api/v1/peers/ca-peer",
		strings.NewReader(`{"upstream":"ws://127.0.0.1:1/ws"}`))
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT omit ca_pem: status %d body %s", rec.Code, rec.Body.String())
	}
	if got := srv.peerManagerFor().configView("ca-peer"); got == nil || got.CAPEM != needle {
		t.Fatalf("PUT omitting ca_pem dropped the stored CA: %+v", got)
	}

	// explicit empty clears it
	req = httptest.NewRequest("PUT", "/api/v1/peers/ca-peer",
		strings.NewReader(`{"upstream":"ws://127.0.0.1:1/ws","ca_pem":""}`))
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT empty ca_pem: status %d body %s", rec.Code, rec.Body.String())
	}
	if got := srv.peerManagerFor().configView("ca-peer"); got == nil || got.CAPEM != "" {
		t.Fatalf("PUT ca_pem=\"\" did not clear: %+v", got)
	}

	// garbage PEM and key material are refused
	bad := map[string]string{
		"garbage":      "not a pem",
		"private key":  strings.Replace(needle, "CERTIFICATE", "PRIVATE KEY", 1),
		"empty blocks": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
	}
	for name, pemText := range bad {
		b, _ := json.Marshal(map[string]any{"upstream": "ws://127.0.0.1:1/ws", "ca_pem": pemText})
		req = httptest.NewRequest("PUT", "/api/v1/peers/ca-peer", strings.NewReader(string(b)))
		rec = httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "PEER_CA_INVALID") {
			t.Fatalf("%s: PUT ca_pem status %d body %s, want 400 PEER_CA_INVALID",
				name, rec.Code, rec.Body.String())
		}
	}
}

func TestP3315_RelayWSSWithCA(t *testing.T) {
	pair, caPEM := p3315Cert(t, "p3315-upstream")
	up := p3315StartWSSUpstream(t, pair)
	readLog, restore := p3306LogCapture(t)
	srv := p3315PeerServer(t, up.url, caPEM)

	data := p1702AwaitState(t, srv, "p3315-peer", peerStateConnected, 12*time.Second)
	if st, _ := data["link_state"].(string); st != peerStateConnected {
		t.Fatalf("peer with ca_pem did not reach connected (skip-verify off): %v", data)
	}
	if got, _ := data["ca_pem"].(string); got != strings.TrimSpace(caPEM) {
		t.Fatalf("GET ca_pem = %q, want the posted PEM", got)
	}
	up.s.relayMu.RLock()
	registered := len(up.s.relays) > 0
	up.s.relayMu.RUnlock()
	if !registered {
		t.Fatalf("upstream has no relay_register row after connected")
	}
	restore()
	logs := readLog()
	if strings.Contains(logs, "wss upstream without CA") || strings.Contains(logs, "verification SKIPPED") {
		t.Fatalf("positive wss dial logged a refusal or a skip-verify line:\n%s", logs)
	}
	t.Logf("positive cell: link_state=connected ca_pem=%d bytes redirect_to=%v; relay_register present; skip-verify off",
		len(caPEM), data["redirect_to"])
}

func TestP3315_RelayWSSWrongCA(t *testing.T) {
	pair, _ := p3315Cert(t, "p3315-upstream")
	_, wrongCA := p3315Cert(t, "p3315-wrong-ca")
	up := p3315StartWSSUpstream(t, pair)
	readLog, restore := p3306LogCapture(t)
	srv := p3315PeerServer(t, up.url, wrongCA)

	deadline := time.Now().Add(12 * time.Second)
	var data map[string]any
	for time.Now().Before(deadline) {
		data = p1702AwaitState(t, srv, "p3315-peer", peerStateConnected, 500*time.Millisecond)
		if st, _ := data["link_state"].(string); st == peerStateConnected {
			t.Fatalf("wrong CA connected — the handshake must fail closed: %v", data)
		}
		restore()
		if strings.Contains(readLog(), "certificate signed by unknown authority") {
			break
		}
	}
	restore()
	logs := readLog()
	if !strings.Contains(logs, "x509: certificate signed by unknown authority") {
		t.Fatalf("wrong CA did not fail the TLS handshake with unknown authority:\n%s", logs)
	}
	if strings.Contains(logs, "verification SKIPPED") {
		t.Fatalf("wrong CA fell into skip-verify:\n%s", logs)
	}
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "skipped:") && strings.Contains(line, "unknown authority") {
			t.Logf("negative wrong-CA log: %s", line)
			break
		}
	}
}

func TestP3315_RelayWSSMissingCA(t *testing.T) {
	pair, _ := p3315Cert(t, "p3315-upstream")
	up := p3315StartWSSUpstream(t, pair)
	readLog, restore := p3306LogCapture(t)
	srv := p3315PeerServer(t, up.url, "")

	deadline := time.Now().Add(12 * time.Second)
	var data map[string]any
	for time.Now().Before(deadline) {
		data = p1702AwaitState(t, srv, "p3315-peer", peerStateConnected, 500*time.Millisecond)
		if st, _ := data["link_state"].(string); st == peerStateConnected {
			t.Fatalf("missing CA connected — must fail closed: %v", data)
		}
		restore()
		if strings.Contains(readLog(), "wss upstream without CA") {
			break
		}
	}
	restore()
	logs := readLog()
	if !strings.Contains(logs, "wss upstream without CA") ||
		!strings.Contains(logs, "PROBE_TLS_SKIP_VERIFY") {
		t.Fatalf("missing CA did not keep the P19-01 loud refusal:\n%s", logs)
	}
	if strings.Contains(logs, "verification SKIPPED") {
		t.Fatalf("missing CA dialled with skip-verify:\n%s", logs)
	}
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, "wss upstream without CA") {
			t.Logf("negative missing-CA log: %s", line)
			break
		}
	}
}
