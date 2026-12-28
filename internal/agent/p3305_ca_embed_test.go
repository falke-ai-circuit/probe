package agent

// P33-05 — CA distribution cells (design §4): the CA travels inside the agent
// config as PEM (`ca_pem`), carries to agent.Config.CAPEM and is resolved in
// ONE order (ca_pem → cert path → P19-01 rule). A verification failure is a
// POLICY answer: the P32-02 walk must not hop to the next candidate.

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3305CACert mints a self-signed CA certificate valid for loopback and
// returns the server certificate (same material, IsCA) and the CA PEM bytes.
func p3305CACert(t *testing.T, serial int64) (tls.Certificate, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "localhost"},
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.IPv6loopback},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("key pair: %v", err)
	}
	return cert, certPEM
}

// p3305WSSServer starts a TLS websocket server with the given certificate,
// accepts agents (holding the connection open) and counts upgrades.
func p3305WSSServer(t *testing.T, cert tls.Certificate) (wsURL string, dials *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()
	})
	ts := httptest.NewUnstartedServer(mux)
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	// count TCP connections too: a failed TLS handshake never reaches the
	// handler, and the A4d cell needs to prove candidate 0 was dialled.
	ts.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			n.Add(1)
		}
	}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return "wss://" + strings.TrimPrefix(ts.URL, "https://") + "/ws", &n
}

// TestP33_04_CAEmbed — A4a: a client config carrying ca_pem (and no cert path)
// completes a wss handshake against the server's leaf; a ca_pem of a DIFFERENT
// CA fails with an x509 error in the dial path.
func TestP33_04_CAEmbed(t *testing.T) {
	t.Run("matching ca_pem connects", func(t *testing.T) {
		cert, caPEM := p3305CACert(t, 11)
		wsURL, dials := p3305WSSServer(t, cert)
		cfg := Config{Mode: "outbound", URL: wsURL, CAPEM: caPEM, Token: "tok",
			BackoffMin: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond}
		conn, err := protocol.DialWithTimeout(cfg.URL, cfg.CertPath, cfg.CAPEM, "", "", cfg.Token, 3*time.Second)
		if err != nil {
			t.Fatalf("dial with matching ca_pem failed: %v", err)
		}
		conn.Close()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && dials.Load() == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		if dials.Load() == 0 {
			t.Fatalf("server saw no upgrade with matching ca_pem")
		}
		tlsCfg, err := protocol.TLSConfigForPEM(caPEM)
		if err != nil || tlsCfg.RootCAs == nil {
			t.Fatalf("TLSConfigForPEM: RootCAs not loaded (err=%v)", err)
		}
	})

	t.Run("mismatched ca_pem fails with x509", func(t *testing.T) {
		cert, _ := p3305CACert(t, 12)
		_, otherCA := p3305CACert(t, 13)
		wsURL, dials := p3305WSSServer(t, cert)
		_, err := protocol.DialWithTimeout(wsURL, "", otherCA, "", "", "tok", 3*time.Second)
		if err == nil {
			t.Fatalf("dial with a DIFFERENT ca_pem succeeded — verification is not enforced")
		}
		if !strings.Contains(err.Error(), "x509") {
			t.Fatalf("mismatch error is not an x509 error: %v", err)
		}
		if dials.Load() == 0 {
			t.Fatalf("mismatch never reached the server — the cell is not measuring the handshake failure")
		}
		if ClassifyDialFailure(err) != failurePolicy {
			t.Fatalf("TLS verification failure classified as transport, want policy: %v", err)
		}
	})
}

// TestP33_04_CA_PEMWinsOverCert — A4c precedence: a config carrying BOTH
// ca_pem and a (nonexistent) cert path resolves ca_pem and never reads the
// cert path.
func TestP33_04_CA_PEMWinsOverCert(t *testing.T) {
	cert, caPEM := p3305CACert(t, 21)
	wsURL, _ := p3305WSSServer(t, cert)
	conn, err := protocol.DialWithTimeout(wsURL, "/nonexistent/ca-cert-path.pem", caPEM, "", "", "tok", 3*time.Second)
	if err != nil {
		t.Fatalf("ca_pem did not win over a nonexistent cert path: %v", err)
	}
	conn.Close()
}

// TestP32_02_CA_MismatchDoesNotFailover — A4d: candidate 0's leaf is signed by
// a CA the agent does not trust; the verification failure is POLICY, so the
// P32-05 walk must NOT hop: candidate 1 dial count == 0.
func TestP32_02_CA_MismatchDoesNotFailover(t *testing.T) {
	badCert, _ := p3305CACert(t, 31)
	badURL, badDials := p3305WSSServer(t, badCert)
	goodCert, goodCA := p3305CACert(t, 32)
	goodURL, goodDials := p3305WSSServer(t, goodCert)

	a := p3205Agent([]string{badURL, goodURL}, 400*time.Millisecond)
	a.cfg.CAPEM = goodCA // trusts the GOOD server only; candidate 0's leaf is foreign
	_, stop := p3205Run(a)
	time.Sleep(1200 * time.Millisecond)
	stop()

	if badDials.Load() < 1 {
		t.Fatalf("candidate 0 never dialled — the cell is not measuring the TLS failure path")
	}
	if got := goodDials.Load(); got != 0 {
		t.Fatalf("TLS verification failure on candidate 0 advanced the walk: candidate 1 dialled %d times, want 0", got)
	}
	err := func() error {
		_, e := protocol.DialWithTimeout(badURL, "", goodCA, "", "", "tok", 2*time.Second)
		return e
	}()
	if err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("expected an x509 verification error from candidate 0, got: %v", err)
	}
	if ClassifyDialFailure(err) != failurePolicy {
		t.Fatalf("TLS mismatch classified as %v, want policy", ClassifyDialFailure(err))
	}
	t.Logf("CA mismatch held the walk: cand0 dials=%d, cand1 dials=%d, states=%v", badDials.Load(), goodDials.Load(), a.CandidateStates())
}
