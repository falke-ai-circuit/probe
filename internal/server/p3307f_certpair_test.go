package server

// P33-07F — F3 cell: under --tls-posture require with an operator
// --cert-file/--key-file pair the builder must embed a trust anchor that
// ACTUALLY verifies the served leaf (the leaf itself when self-signed, the
// issuing CA when the CA manager signed it), and must refuse the build with
// the named error when nothing verifies it — never silently embed the
// unrelated default CA.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func p3307fWritePair(t *testing.T, dir, prefix string, certDER []byte, key *ecdsa.PrivateKey) (certPath, keyPath string) {
	t.Helper()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certPath = filepath.Join(dir, prefix+".crt")
	keyPath = filepath.Join(dir, prefix+".key")
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

func p3307fLeafTemplate(serial int64) *x509.Certificate {
	return &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		BasicConstraintsValid: true,
	}
}

// self-signed operator leaf (the gate's F3 leaf shape).
func p3307fSelfSignedLeaf(t *testing.T, dir string) (certPath, keyPath string, leafDER []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := p3307fLeafTemplate(101)
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create self-signed leaf: %v", err)
	}
	cp, kp := p3307fWritePair(t, dir, "selfleaf", der, key)
	return cp, kp, der
}

// leaf signed by a CA that is NOT the server's CA manager.
func p3307fForeignCASignedLeaf(t *testing.T, dir string) (certPath, keyPath string, leafDER []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(201),
		Subject:               pkix.Name{CommonName: "FOREIGN-CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, p3307fLeafTemplate(202), caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create foreign-CA leaf: %v", err)
	}
	cp, kp := p3307fWritePair(t, dir, "foreignleaf", der, leafKey)
	return cp, kp, der
}

func p3307fWSSBuild(t *testing.T, srv *Server) (string, error) {
	t.Helper()
	return srv.builder.generateConfigB64(&BuildConfig{
		Name: "p3307f", OS: "linux", Arch: "amd64",
		ServerURL: "wss://127.0.0.1:7743/ws", Token: "tok", Permissions: "full",
	})
}

func p3307fRequireServer(t *testing.T, dir, prefix string) (*Server, []byte) {
	t.Helper()
	caDir := filepath.Join(dir, "unrelated-ca")
	if err := os.MkdirAll(caDir, 0o755); err != nil {
		t.Fatal(err)
	}
	certPath, keyPath, leafDER := p3307fSelfSignedLeaf(t, dir)
	srv := NewServerWithTLS("127.0.0.1:7701", "tok", "", certPath, keyPath, "")
	srv.SetCADir(caDir)
	srv.SetBuilderPath("", t.TempDir())
	srv.SetTLSPosture(TLSPostureRequire, "127.0.0.1:7743", false)
	srv.SetTLSHosts([]string{"127.0.0.1"})
	_ = prefix
	return srv, leafDER
}

func TestP33_07F_CertPairBuildTrustAnchor(t *testing.T) {
	t.Run("self-signed-leaf-embeds-leaf-not-unrelated-CA", func(t *testing.T) {
		dir := p3304Dir(t)
		srv, leafDER := p3307fRequireServer(t, dir, "self")
		leaf, err := x509.ParseCertificate(leafDER)
		if err != nil {
			t.Fatal(err)
		}
		b64, err := p3307fWSSBuild(t, srv)
		if err != nil {
			t.Fatalf("self-signed leaf build failed (leaf itself is a valid anchor): %v", err)
		}
		m := p3305DecodeConfig(t, b64)
		ca, _ := m["ca_pem"].(string)
		if ca == "" {
			t.Fatalf("build emitted no ca_pem: %v", m)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			t.Fatalf("emitted ca_pem does not parse")
		}
		if _, err := leaf.Verify(x509.VerifyOptions{
			Roots:     pool,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Fatalf("emitted ca_pem does not verify the served leaf: %v", err)
		}
		unrelated := srv.caManager.CACertPEM()
		if strings.TrimSpace(ca) == strings.TrimSpace(string(unrelated)) {
			t.Fatalf("emitted ca_pem is the unrelated CA manager CA, not the leaf anchor")
		}
		if !strings.Contains(ca, "BEGIN CERTIFICATE") {
			t.Fatalf("emitted ca_pem is not a certificate PEM: %q", ca)
		}
		t.Logf("embedded anchor verifies served leaf (leaf sha raw len=%d, unrelated CA len=%d)", len(leaf.Raw), len(unrelated))
	})

	t.Run("foreign-CA-signed-leaf-without-issuer-refuses", func(t *testing.T) {
		dir := p3304Dir(t)
		caDir := filepath.Join(dir, "unrelated-ca")
		if err := os.MkdirAll(caDir, 0o755); err != nil {
			t.Fatal(err)
		}
		certPath, keyPath, _ := p3307fForeignCASignedLeaf(t, dir)
		srv := NewServerWithTLS("127.0.0.1:7701", "tok", "", certPath, keyPath, "")
		srv.SetCADir(caDir)
		srv.SetBuilderPath("", t.TempDir())
		srv.SetTLSPosture(TLSPostureRequire, "127.0.0.1:7743", false)
		srv.SetTLSHosts([]string{"127.0.0.1"})

		b64, err := p3307fWSSBuild(t, srv)
		if err == nil {
			t.Fatalf("build succeeded with an anchor that does not verify the served leaf: %s", b64)
		}
		want := "build: --tls-posture require with --cert-file/--key-file but no CA signs the served leaf — pass --ca-dir before building agents"
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("build refusal = %v, want %q", err, want)
		}
		if b64 != "" {
			t.Fatalf("refused build returned a config: %q", b64)
		}
		t.Logf("build refused: %v", err)
	})

	t.Run("CA-manager-signed-leaf-embeds-CA", func(t *testing.T) {
		dir := p3304Dir(t)
		caDir := filepath.Join(dir, "own-ca")
		if err := os.MkdirAll(caDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cm := NewCAManager(caDir)
		if cm.caCert == nil || cm.caKey == nil {
			t.Fatal("CA manager has no CA")
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.CreateCertificate(rand.Reader, p3307fLeafTemplate(301), cm.caCert, &key.PublicKey, cm.caKey)
		if err != nil {
			t.Fatalf("sign leaf with CA manager: %v", err)
		}
		cp, kp := p3307fWritePair(t, dir, "caleaf", der, key)
		srv := NewServerWithTLS("127.0.0.1:7701", "tok", "", cp, kp, "")
		srv.SetCADir(caDir)
		srv.SetBuilderPath("", t.TempDir())
		srv.SetTLSPosture(TLSPostureRequire, "127.0.0.1:7743", false)
		srv.SetTLSHosts([]string{"127.0.0.1"})

		b64, err := p3307fWSSBuild(t, srv)
		if err != nil {
			t.Fatalf("CA-signed leaf build failed: %v", err)
		}
		ca, _ := p3305DecodeConfig(t, b64)["ca_pem"].(string)
		if strings.TrimSpace(ca) != strings.TrimSpace(string(cm.CACertPEM())) {
			t.Fatalf("CA-signed leaf build embedded a different anchor than the CA manager CA")
		}
	})
}
