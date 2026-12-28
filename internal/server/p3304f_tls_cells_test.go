package server

// P33-04F — cells for the three P33-04 serve-side branches the P33-04G gate
// named unpinned (test-only; no production change):
//
//   (a) §2 listener-matrix row `require | --tls-addr absent | --tls-transition
//       absent`: ONE TLS listener on --addr, no plaintext listener opened.
//   (b) a malformed/unreadable leaf file is RE-ISSUED from the CA at startup
//       and the server starts — never a refusal.
//   (c) a leaf signed by a superseded/foreign CA is re-issued the same way and
//       the new leaf verifies against the current CA.
//
// All through the real ResolveTLS / StartTLS path (no internals mocked).

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestP33_04F_RequireAbsentAbsent is branch (a): require + no --tls-addr +
// no --tls-transition opens ONE TLS listener on --addr and NO plaintext
// listener. Asserted by: TLS handshake + HTTPS GET on --addr succeed, a
// plaintext HTTP request on the same address gets no answer (connection
// closed), the server carries no plaintext listener (plainSrv nil), and no
// second socket is bound by this server.
func TestP33_04F_RequireAbsentAbsent(t *testing.T) {
	dir := p3304Dir(t)
	caDir := filepath.Join(dir, "ca")
	addr := p3304FreeAddr(t)

	res, err := ResolveTLS(TLSWiring{
		Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true,
		Addr: addr, TLSHosts: []string{"127.0.0.1"},
		// TLSAddr absent, Transition false — the matrix row under test.
	})
	if err != nil {
		t.Fatalf("ResolveTLS: %v", err)
	}
	if res.TLSAddr != "" || res.Transition {
		t.Fatalf("resolved wrong row: %+v", res)
	}
	srv, _ := p3304StartServer(t, addr, res.CertFile, res.KeyFile, TLSPostureRequire, "", false)
	if !p3304WaitTCP(t, addr, true) {
		t.Fatal("address did not come up")
	}
	// no plaintext listener: the transition server must not exist
	if srv.plainSrv != nil {
		t.Fatal("plainSrv must be nil when --tls-transition is absent")
	}
	if srv.srv == nil || srv.srv.Addr != addr {
		t.Fatalf("TLS server addr = %v, want %s", srv.srv, addr)
	}

	// TLS handshake + HTTPS GET on --addr itself
	pool := p3304CAPool(t, caDir)
	conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatalf("TLS handshake on --addr failed: %v", err)
	}
	if st := conn.ConnectionState(); !st.HandshakeComplete {
		t.Fatal("handshake not complete")
	}
	_ = conn.Close()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}, Timeout: 5 * time.Second}
	resp, err := client.Get("https://" + addr + "/health")
	if err != nil {
		t.Fatalf("HTTPS GET: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("https /health = %d", resp.StatusCode)
	}

	// plaintext HTTP on the SAME address gets no response: the sniff listener
	// closes a non-handshake first byte, so the read must end in an ERROR (EOF /
	// reset), not a response and not a timeout.
	pc, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("plaintext TCP dial failed (the TLS socket must accept then close): %v", err)
	}
	_, _ = pc.Write([]byte("GET /health HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"))
	_ = pc.SetReadDeadline(time.Now().Add(2000 * time.Millisecond))
	line, rerr := bufio.NewReader(pc).ReadString('\n')
	_ = pc.Close()
	if strings.HasPrefix(line, "HTTP/") {
		t.Fatalf("plaintext HTTP answered on the require|absent|absent listener: %q", line)
	}
	if rerr == nil {
		t.Fatalf("plaintext read on the TLS listener returned data/no error: %q", line)
	}
	if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
		t.Fatalf("plaintext on the TLS listener timed out instead of being closed: %v", rerr)
	}

	// no second listener: the server owns --addr alone (a second bind on it
	// must fail) and no plaintext listener was opened (plainSrv nil above).
	if ln, err := net.Listen("tcp", addr); err == nil {
		_ = ln.Close()
		t.Fatalf("a second listener could bind %s — the server did not own the address alone", addr)
	}
}

func x509VerifyOptions(pool *x509.CertPool) x509.VerifyOptions {
	return x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
}

// TestP33_04F_MalformedLeafReissued is branch (b): a garbage server.crt (and a
// garbage key) is re-issued from the CA at startup and the server starts —
// never a refusal.
func TestP33_04F_MalformedLeafReissued(t *testing.T) {
	dir := p3304Dir(t)
	caDir := filepath.Join(dir, "ca")
	tlsDir := filepath.Join(caDir, "tls")

	first, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true, TLSHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("initial resolve: %v", err)
	}
	serial0 := p3304ReadLeaf(t, tlsDir).SerialNumber

	// corrupt both files: not a certificate / not a key
	if err := os.WriteFile(first.CertFile, []byte("this is not a certificate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(first.KeyFile, []byte("this is not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	buf := p3304CaptureLog(t)
	res, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true, TLSHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("malformed leaf must be re-issued, not refused: %v", err)
	}
	if !res.UseTLS || res.CertFile != first.CertFile {
		t.Fatalf("resolved = %+v", res)
	}
	leaf := p3304ReadLeaf(t, tlsDir)
	if leaf.SerialNumber.Cmp(serial0) == 0 {
		t.Fatal("malformed leaf was not re-issued (serial unchanged)")
	}
	pool := p3304CAPool(t, caDir)
	if _, err := leaf.Verify(x509VerifyOptions(pool)); err != nil {
		t.Fatalf("re-issued leaf does not verify against the CA: %v", err)
	}
	if !strings.Contains(buf.String(), "[tls] issued server leaf serial=") {
		t.Fatalf("no re-issue log line\n%s", buf.String())
	}

	// the server STARTS with the re-issued leaf and completes a handshake
	addr := p3304FreeAddr(t)
	_, _ = p3304StartServer(t, addr, res.CertFile, res.KeyFile, TLSPostureRequire, "", false)
	if !p3304WaitTCP(t, addr, true) {
		t.Fatal("server did not start with the re-issued leaf")
	}
	conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatalf("TLS dial after re-issue: %v", err)
	}
	_ = conn.Close()
}

// TestP33_04F_ForeignCALeafReissued is branch (c): a leaf signed by another
// (superseded) CA is re-issued at startup and the new leaf verifies against
// the CURRENT CA only.
func TestP33_04F_ForeignCALeafReissued(t *testing.T) {
	dir := p3304Dir(t)
	caDir := filepath.Join(dir, "ca")
	otherDir := filepath.Join(dir, "other-ca")
	tlsDir := filepath.Join(caDir, "tls")

	// current CA + valid leaf first
	if _, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true, TLSHosts: []string{"127.0.0.1"}}); err != nil {
		t.Fatalf("initial resolve: %v", err)
	}
	if _, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: otherDir, CADirExplicit: true, TLSHosts: []string{"127.0.0.1"}}); err != nil {
		t.Fatalf("other CA resolve: %v", err)
	}
	// stage: a leaf signed by the OTHER CA, written into the current tls dir
	foreignSerial := p3304WriteLeafWithLifetime(t, otherDir, tlsDir, 90*24*time.Hour)
	staged := p3304ReadLeaf(t, tlsDir)
	if staged.SerialNumber.Cmp(foreignSerial) != 0 {
		t.Fatalf("staged foreign leaf serial = %v want %v", staged.SerialNumber, foreignSerial)
	}
	currentPool := p3304CAPool(t, caDir)
	if _, err := staged.Verify(x509VerifyOptions(currentPool)); err == nil {
		t.Fatal("staged leaf unexpectedly verifies against the current CA")
	}

	// restart with the current CA: re-issued, verifies against current CA only
	res, err := ResolveTLS(TLSWiring{Posture: TLSPostureRequire, CADir: caDir, CADirExplicit: true, TLSHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("foreign-CA leaf must be re-issued, not refused: %v", err)
	}
	if !res.UseTLS {
		t.Fatalf("resolved = %+v", res)
	}
	leaf := p3304ReadLeaf(t, tlsDir)
	if leaf.SerialNumber.Cmp(foreignSerial) == 0 {
		t.Fatal("foreign-CA leaf was not re-issued (serial unchanged)")
	}
	if _, err := leaf.Verify(x509VerifyOptions(currentPool)); err != nil {
		t.Fatalf("re-issued leaf does not verify against the current CA: %v", err)
	}
	if _, err := leaf.Verify(x509VerifyOptions(p3304CAPool(t, otherDir))); err == nil {
		t.Fatal("re-issued leaf verifies against the foreign CA — wrong CA signed it")
	}
	addr := p3304FreeAddr(t)
	_, _ = p3304StartServer(t, addr, res.CertFile, res.KeyFile, TLSPostureRequire, "", false)
	if !p3304WaitTCP(t, addr, true) {
		t.Fatal("server did not start with the re-issued leaf")
	}
	conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: currentPool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatalf("TLS dial with the current CA after re-issue: %v", err)
	}
	_ = conn.Close()
}
