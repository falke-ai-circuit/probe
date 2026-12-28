package server

// P33-04 — serve-side TLS wiring cells (design §2 posture + §3 issuance).
//
// Acceptance rows covered: A2a (ValidateTLSPosture lives in internal/server,
// unknown value names the flag), A2b (refusal causes a + c), A2c (settings
// state transition), A2d (off unchanged: half pair still plaintext), A2e
// (require + explicit --ca-dir + no pair → TLS listener only), A3a (empty
// explicit ca-dir creates CA + leaf, SAN type rule), A3b (CA fingerprint log
// line), A3c (renewal ≤10d re-issued, >30d untouched), plus a cell that dials
// TLS and asserts a completed handshake.

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// p3304Dir returns a directory that is NOT under /tmp, /var/tmp or
// os.TempDir(): the design's §2 cause (c) refuses temporary paths, so the
// positive cases need a persistent-looking one.
func p3304Dir(t *testing.T) string {
	t.Helper()
	tmp := filepath.Clean(os.TempDir())
	candidates := []string{
		filepath.Dir(tmp), // parent of TMPDIR is never under TMPDIR
		filepath.Join(os.Getenv("HOME"), ".cache"),
	}
	for _, base := range candidates {
		if base == "" || base == "/" || base == "." || tlsIsTempDir(base) {
			continue
		}
		if err := os.MkdirAll(base, 0o755); err != nil {
			continue
		}
		d, err := os.MkdirTemp(base, "p3304-")
		if err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(d) })
			return d
		}
	}
	t.Fatal("no non-temporary test directory available")
	return ""
}

func p3304CaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(prev, &buf))
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func TestP33_02_TLSPosture(t *testing.T) {
	dir := p3304Dir(t)
	cases := []struct {
		name        string
		posture     string
		cert, key   string
		caDir, tlsD string
		caExplicit  bool
		transition  bool
		tlsAddrSet  bool
		wantErr     string // substring; "" = nil expected
	}{
		{name: "off-default", posture: "off"},
		{name: "off-empty", posture: ""},
		{name: "off-tls-addr", posture: "off", tlsAddrSet: true, wantErr: "--tls-addr requires --tls-posture require"},
		{name: "off-transition", posture: "off", transition: true, wantErr: "--tls-addr requires --tls-posture require"},
		{name: "unknown", posture: "yes", wantErr: "--tls-posture"},
		{name: "require-pair", posture: "require", cert: "/c.pem", key: "/k.pem"},
		// a pair with a stray /tmp ca-dir is NOT refused by cause (c)
		{name: "require-pair-stray-tmp-ca", posture: "require", cert: "/c.pem", key: "/k.pem", caDir: "/tmp/x", caExplicit: true},
		{name: "require-half-cert", posture: "require", cert: "/c.pem", wantErr: "--cert-file given without --key-file"},
		{name: "require-half-key", posture: "require", key: "/k.pem", wantErr: "--key-file given without --cert-file"},
		{name: "require-no-cert", posture: "require", caDir: "/tmp/probe-ca", wantErr: "no certificate"},
		{name: "require-tmp-ca", posture: "require", caDir: "/tmp/x", caExplicit: true, wantErr: "is a temporary path"},
		{name: "require-vartmp-ca", posture: "require", caDir: "/var/tmp/ca", caExplicit: true, wantErr: "is a temporary path"},
		{name: "require-tmp-tlsdir", posture: "require", caDir: dir, caExplicit: true, tlsD: "/tmp/leaf", wantErr: "is a temporary path"},
		{name: "require-transition-no-addr", posture: "require", cert: "/c.pem", key: "/k.pem", transition: true, wantErr: "--tls-transition requires --tls-addr"},
		{name: "require-transition-and-addr", posture: "require", cert: "/c.pem", key: "/k.pem", transition: true, tlsAddrSet: true},
		{name: "require-ca-explicit-ok", posture: "require", caDir: dir, caExplicit: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateTLSPosture(tc.posture, tc.cert, tc.key, tc.caDir, tc.tlsD, tc.caExplicit, tc.transition, tc.tlsAddrSet)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("want nil, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("want error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestP33_02_OffUnchanged(t *testing.T) {
	// A2d: off preserves today — a half pair still starts plaintext (no
	// refusal), a full pair is TLS, an absent pair is plaintext.
	half, err := ResolveTLS(TLSWiring{Posture: TLSPostureOff, CertFile: "/c.pem"})
	if err != nil {
		t.Fatalf("off half pair must not refuse: %v", err)
	}
	if half.UseTLS {
		t.Fatal("off half pair must stay plaintext (UseTLS=false)")
	}
	pair, err := ResolveTLS(TLSWiring{Posture: TLSPostureOff, CertFile: "/c.pem", KeyFile: "/k.pem"})
	if err != nil {
		t.Fatalf("off pair: %v", err)
	}
	if !pair.UseTLS || pair.CertFile != "/c.pem" || pair.KeyFile != "/k.pem" {
		t.Fatalf("off pair resolved wrong: %+v", pair)
	}
	none, err := ResolveTLS(TLSWiring{Posture: TLSPostureOff})
	if err != nil || none.UseTLS {
		t.Fatalf("off absent pair: %+v err=%v", none, err)
	}
}

// p3304ReadLeaf parses server.crt from tlsDir.
func p3304ReadLeaf(t *testing.T, tlsDir string) *x509.Certificate {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(tlsDir, "server.crt"))
	if err != nil {
		t.Fatalf("read leaf: %v", err)
	}
	blk, _ := pem.Decode(raw)
	if blk == nil {
		t.Fatal("leaf not PEM")
	}
	c, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		t.Fatalf("parse leaf: %v", err)
	}
	return c
}

func p3304CAPool(t *testing.T, caDir string) *x509.CertPool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(caDir, "ca.crt"))
	if err != nil {
		t.Fatalf("read ca.crt: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		t.Fatal("ca.crt not parseable")
	}
	return pool
}

// p3304WriteLeafWithLifetime re-signs a leaf for the CA in caDir with the given
// lifetime (used to stage the renewal cases of A3c).
func p3304WriteLeafWithLifetime(t *testing.T, caDir, tlsDir string, lifetime time.Duration) *big.Int {
	t.Helper()
	cm := &CAManager{caDir: caDir}
	if err := cm.loadForRequire(); err != nil {
		t.Fatalf("load CA: %v", err)
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	ecKey, err := ecdsa.GenerateKey(curveForCA(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "probe-server"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(lifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"renew.test"},
	}, cm.caCert, &ecKey.PublicKey, cm.caKey)
	if err != nil {
		t.Fatalf("sign leaf: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := writeFileAtomic(filepath.Join(tlsDir, "server.crt"), certPEM, 0o644); err != nil {
		t.Fatalf("write leaf: %v", err)
	}
	if err := writeFileAtomic(filepath.Join(tlsDir, "server.key"), keyPEM, 0o600); err != nil {
		t.Fatalf("write leaf key: %v", err)
	}
	return serial
}

func TestP33_03_IssueLeaf(t *testing.T) {
	dir := p3304Dir(t)
	caDir := filepath.Join(dir, "ca")
	if err := os.MkdirAll(caDir, 0o755); err != nil { // EMPTY but explicit
		t.Fatal(err)
	}
	buf := p3304CaptureLog(t)

	res, err := ResolveTLS(TLSWiring{
		Posture:       TLSPostureRequire,
		CADir:         caDir,
		CADirExplicit: true,
		Addr:          "0.0.0.0:7743",
		TLSHosts:      []string{"139.99.209.235", "probe.example.net"},
	})
	if err != nil {
		t.Fatalf("ResolveTLS: %v", err)
	}
	if !res.UseTLS || !res.FromCA {
		t.Fatalf("want CA-issued TLS, got %+v", res)
	}
	if res.CertFile != filepath.Join(caDir, "tls", "server.crt") {
		t.Fatalf("leaf path = %q", res.CertFile)
	}
	// CA + leaf file modes (§3)
	for path, want := range map[string]os.FileMode{
		filepath.Join(caDir, "ca.key"):            0o600,
		filepath.Join(caDir, "ca.crt"):            0o644,
		filepath.Join(caDir, "tls", "server.key"): 0o600,
		filepath.Join(caDir, "tls", "server.crt"): 0o644,
	} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", path, st.Mode().Perm(), want)
		}
	}
	leaf := p3304ReadLeaf(t, filepath.Join(caDir, "tls"))
	pool := p3304CAPool(t, caDir)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "probe.example.net"}); err != nil {
		t.Fatalf("leaf does not verify against CA: %v", err)
	}
	// SAN type rule: IP only in IPAddresses, hostname only in DNSNames
	if len(leaf.IPAddresses) != 1 || leaf.IPAddresses[0].String() != "139.99.209.235" {
		t.Fatalf("IPAddresses = %v", leaf.IPAddresses)
	}
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "probe.example.net" {
		t.Fatalf("DNSNames = %v", leaf.DNSNames)
	}
	for _, d := range leaf.DNSNames {
		if d == "139.99.209.235" {
			t.Fatal("IP literal leaked into DNSNames")
		}
	}
	if err := leaf.VerifyHostname("139.99.209.235"); err != nil {
		t.Fatalf("VerifyHostname(IP) = %v", err)
	}
	if err := leaf.VerifyHostname("probe.example.net"); err != nil {
		t.Fatalf("VerifyHostname(hostname) = %v", err)
	}
	if leaf.NotAfter.Before(time.Now().Add(80 * 24 * time.Hour)) {
		t.Fatalf("leaf lifetime too short: %v", leaf.NotAfter)
	}
	// A3b: the CA fingerprint log line + leaf issuance line
	reCA := regexp.MustCompile(`\[ca\] ca\.crt sha256=[0-9a-f]{64} serial=`)
	if n := len(reCA.FindAllString(buf.String(), -1)); n != 1 {
		t.Fatalf("CA fingerprint lines = %d (want 1)\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "[tls] issued server leaf serial=") {
		t.Fatalf("no leaf issuance log line\n%s", buf.String())
	}

	// A3a default SANs: --addr host when not 0.0.0.0, else advertised host
	t.Run("default-sans-from-addr", func(t *testing.T) {
		d2 := p3304Dir(t)
		ca2 := filepath.Join(d2, "ca")
		res2, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: ca2, CADirExplicit: true, Addr: "127.0.0.1:7743"})
		if err != nil {
			t.Fatalf("ResolveTLS: %v", err)
		}
		l2 := p3304ReadLeaf(t, filepath.Dir(res2.CertFile))
		if len(l2.IPAddresses) != 1 || l2.IPAddresses[0].String() != "127.0.0.1" {
			t.Fatalf("IPAddresses = %v", l2.IPAddresses)
		}
		d3 := p3304Dir(t)
		ca3 := filepath.Join(d3, "ca")
		res3, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: ca3, CADirExplicit: true, Addr: "0.0.0.0:7743", FallbackHost: "advertised.example.net"})
		if err != nil {
			t.Fatalf("ResolveTLS: %v", err)
		}
		l3 := p3304ReadLeaf(t, filepath.Dir(res3.CertFile))
		if len(l3.DNSNames) != 1 || l3.DNSNames[0] != "advertised.example.net" {
			t.Fatalf("DNSNames = %v", l3.DNSNames)
		}
	})

	t.Run("bad-san-value", func(t *testing.T) {
		d := p3304Dir(t)
		_, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: filepath.Join(d, "ca"), CADirExplicit: true, TLSHosts: []string{"host:443"}})
		if err == nil || !strings.Contains(err.Error(), "invalid --tls-host value") {
			t.Fatalf("want invalid --tls-host error, got %v", err)
		}
	})

	t.Run("ca-init-failed-malformed", func(t *testing.T) {
		d := p3304Dir(t)
		_ = os.WriteFile(filepath.Join(d, "ca.crt"), []byte("not a cert"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "ca.key"), []byte("not a key"), 0o600)
		_, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: d, CADirExplicit: true})
		if err == nil || !strings.Contains(err.Error(), "CA init failed in") || !strings.Contains(err.Error(), "refusing to serve plaintext") {
			t.Fatalf("want CA init failed error, got %v", err)
		}
	})

	t.Run("ca-init-failed-half-material", func(t *testing.T) {
		d := p3304Dir(t)
		_ = os.WriteFile(filepath.Join(d, "ca.crt"), []byte("x"), 0o644)
		_, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: d, CADirExplicit: true})
		if err == nil || !strings.Contains(err.Error(), "CA init failed in") {
			t.Fatalf("want CA init failed error for half CA, got %v", err)
		}
	})

	t.Run("leaf-unusable-reissue-failed", func(t *testing.T) {
		d := p3304Dir(t)
		caDir := filepath.Join(d, "ca")
		// Block the tls dir with a regular file: issuing the leaf cannot write.
		block := filepath.Join(d, "tlsblock")
		if err := os.WriteFile(block, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, TLSDir: block, CADirExplicit: true, TLSHosts: []string{"127.0.0.1"}})
		if err == nil || !strings.Contains(err.Error(), "unusable and re-issue failed") || !strings.Contains(err.Error(), "refusing to serve plaintext") {
			t.Fatalf("want leaf re-issue failed error, got %v", err)
		}
	})
}

func TestP33_03_LeafRenewal(t *testing.T) {
	dir := p3304Dir(t)
	caDir := filepath.Join(dir, "ca")
	tlsDir := filepath.Join(caDir, "tls")

	first, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true, TLSHosts: []string{"renew.test"}})
	if err != nil {
		t.Fatalf("first issue: %v", err)
	}
	l0 := p3304ReadLeaf(t, tlsDir)
	serial0 := new(big.Int).Set(l0.SerialNumber)

	// >30 days left → untouched (same serial and mtime).
	st0, _ := os.Stat(first.CertFile)
	time.Sleep(20 * time.Millisecond)
	if _, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true, TLSHosts: []string{"renew.test"}}); err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	l1 := p3304ReadLeaf(t, tlsDir)
	st1, _ := os.Stat(first.CertFile)
	if l1.SerialNumber.Cmp(serial0) != 0 || !st1.ModTime().Equal(st0.ModTime()) {
		t.Fatalf("leaf with >30d left was touched (serial %v→%v, mtime equal=%v)", serial0, l1.SerialNumber, st1.ModTime().Equal(st0.ModTime()))
	}

	// ≤10 days left → re-issued at startup with a new serial and ≥ 90d life.
	shortSerial := p3304WriteLeafWithLifetime(t, caDir, tlsDir, 10*24*time.Hour)
	before := p3304ReadLeaf(t, tlsDir)
	if before.SerialNumber.Cmp(shortSerial) != 0 {
		t.Fatalf("staged leaf serial = %v want %v", before.SerialNumber, shortSerial)
	}
	if _, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true, TLSHosts: []string{"renew.test"}}); err != nil {
		t.Fatalf("renew resolve: %v", err)
	}
	after := p3304ReadLeaf(t, tlsDir)
	if after.SerialNumber.Cmp(shortSerial) == 0 {
		t.Fatal("expiring leaf was NOT re-issued (serial unchanged)")
	}
	if after.NotAfter.Before(time.Now().Add(80 * 24 * time.Hour)) {
		t.Fatalf("re-issued leaf lifetime too short: %v", after.NotAfter)
	}
}

// p3304FreeAddr returns a free 127.0.0.1:port address.
func p3304FreeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func p3304WaitTCP(t *testing.T, addr string, wantOpen bool) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		open := err == nil
		if c != nil {
			_ = c.Close()
		}
		if open == wantOpen {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

func p3304StartServer(t *testing.T, addr, certFile, keyFile, posture, tlsAddr string, transition bool) (*Server, chan error) {
	t.Helper()
	srv := NewServerWithTLSRateLimit(addr, "test-token", "", certFile, keyFile, "", RateLimitConfig{RatePerSec: 10, Burst: 20, MaxConcurrent: 5})
	srv.SetTLSPosture(posture, tlsAddr, transition)
	errCh := make(chan error, 1)
	go func() { errCh <- srv.StartTLS("", "") }()
	t.Cleanup(func() { _ = srv.Close() })
	return srv, errCh
}

func TestP33_04_ListenerMatrixAndHandshake(t *testing.T) {
	dir := p3304Dir(t)
	caDir := filepath.Join(dir, "ca")
	tlsAddr := p3304FreeAddr(t)
	res, err := ResolveTLS(TLSWiring{
		Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true,
		TLSAddr: tlsAddr, Addr: "127.0.0.1:1",
		TLSHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("ResolveTLS: %v", err)
	}
	_, errCh := p3304StartServer(t, "127.0.0.1:1", res.CertFile, res.KeyFile, TLSPostureRequire, tlsAddr, false)
	if !p3304WaitTCP(t, tlsAddr, true) {
		t.Fatalf("TLS listener on %s did not open (err: %v)", tlsAddr, func() error {
			select {
			case e := <-errCh:
				return e
			default:
				return nil
			}
		}())
	}

	// The completed-handshake cell: dial TLS with the CA pool and assert the
	// handshake finished (plus an HTTPS GET over the same server).
	pool := p3304CAPool(t, caDir)
	conn, err := tls.Dial("tcp", tlsAddr, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatalf("TLS dial failed: %v", err)
	}
	st := conn.ConnectionState()
	if !st.HandshakeComplete || st.Version != tls.VersionTLS13 {
		t.Fatalf("handshake not complete: %+v", st)
	}
	_ = conn.Close()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}, Timeout: 5 * time.Second}
	resp, err := client.Get("https://" + tlsAddr + "/health")
	if err != nil {
		t.Fatalf("https GET over the CA-issued leaf failed: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("https /health = %d body=%s", resp.StatusCode, b)
	}

	// Plaintext on the same port must not answer (the TLS listener is TLS-only).
	if pc, err := net.DialTimeout("tcp", tlsAddr, 500*time.Millisecond); err == nil {
		// the TCP socket exists; a plaintext HTTP request over it must NOT get
		// a plaintext response.
		_, _ = pc.Write([]byte("GET /health HTTP/1.1\r\nHost: x\r\n\r\n"))
		_ = pc.SetReadDeadline(time.Now().Add(1 * time.Second))
		line, _ := bufio.NewReader(pc).ReadString('\n')
		_ = pc.Close()
		if strings.Contains(line, "200") {
			t.Fatalf("plaintext HTTP was served on the TLS listener: %q", line)
		}
	}
}

func TestP33_04_TransitionTwoListeners(t *testing.T) {
	dir := p3304Dir(t)
	caDir := filepath.Join(dir, "ca")
	plainAddr := p3304FreeAddr(t)
	tlsAddr := p3304FreeAddr(t)
	res, err := ResolveTLS(TLSWiring{
		Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true,
		TLSAddr: tlsAddr, Addr: plainAddr, Transition: true,
		TLSHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("ResolveTLS: %v", err)
	}
	buf := p3304CaptureLog(t)
	_, _ = p3304StartServer(t, plainAddr, res.CertFile, res.KeyFile, TLSPostureRequire, tlsAddr, true)
	if !p3304WaitTCP(t, tlsAddr, true) || !p3304WaitTCP(t, plainAddr, true) {
		t.Fatalf("transition listeners not both open (tls=%s plain=%s)", tlsAddr, plainAddr)
	}
	resp, err := http.Get("http://" + plainAddr + "/health")
	if err != nil {
		t.Fatalf("plaintext GET in transition mode: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("plaintext /health = %d", resp.StatusCode)
	}
	pool := p3304CAPool(t, caDir)
	conn, err := tls.Dial("tcp", tlsAddr, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatalf("TLS dial in transition mode: %v", err)
	}
	_ = conn.Close()
	if !strings.Contains(buf.String(), "WARNING: transition mode") {
		t.Fatalf("no transition WARNING line\n%s", buf.String())
	}
}

func TestP33_04_SettingsState(t *testing.T) {
	cases := []struct {
		posture    string
		transition bool
		cert, key  string
		ca         string
		want       string
	}{
		{"off", false, "", "", "", "ok_plain_http"},
		{"off", false, "/c", "/k", "", "tls_without_client_ca"},
		{"off", false, "/c", "/k", "/ca", "ok_tls_mtls"},
		{"require", false, "/c", "/k", "", "require_tls"},
		{"require", false, "/ca/server.crt", "/ca/server.key", "", "require_tls"},
		{"require", true, "/ca/server.crt", "/ca/server.key", "", "transition"},
	}
	for _, tc := range cases {
		if got := tlsStateFor(tc.posture, tc.transition, tc.cert, tc.key, tc.ca); got != tc.want {
			t.Errorf("tlsStateFor(%q, %v) = %q, want %q", tc.posture, tc.transition, got, tc.want)
		}
	}

	// A2c at the HTTP surface: require + transition reports tls.state=transition.
	srv, _, _ := newCredTestServer(t)
	srv.certFile, srv.keyFile = "/ca/server.crt", "/ca/server.key"
	srv.SetTLSPosture(TLSPostureRequire, "0.0.0.0:7743", true)
	rec := doJSON(srv, "GET", "/api/v1/settings", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"transition"`) {
		t.Fatalf("settings state = %d %s", rec.Code, rec.Body.String())
	}
	srv.SetTLSPosture(TLSPostureRequire, "", false)
	rec = doJSON(srv, "GET", "/api/v1/settings", nil)
	if !strings.Contains(rec.Body.String(), `"state":"require_tls"`) {
		t.Fatalf("settings state (no transition) = %s", rec.Body.String())
	}
}

var _ = fmt.Sprintf
