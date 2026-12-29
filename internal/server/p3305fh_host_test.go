package server

// P33-05FH — builderWSSURL host resolution cells (gate P33-05GG R1+R2):
// the builder takes its host from the SAME classifyTLSHosts resolution the
// leaf was issued with, never emits an unspecified host, and refuses the
// build when posture=require resolves no host.

import (
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestP33_05FH_BuilderHostResolution(t *testing.T) {
	fallback := TLSFallbackHost("")
	if fallback == "" {
		t.Fatal("TLSFallbackHost(\"\") returned empty; cannot run the fallback cell")
	}

	// (a) require + --addr 0.0.0.0:7701 + no --tls-host + no advertised:
	// the server boots, the leaf SAN is the TLSFallbackHost name, and a build
	// gets server == wss://<that host>:7743/ws plus a parsable ca_pem.
	t.Run("R1 require wildcard addr falls back to TLSFallbackHost", func(t *testing.T) {
		dir := p3304Dir(t)
		caDir := filepath.Join(dir, "ca")
		if err := os.MkdirAll(caDir, 0o755); err != nil {
			t.Fatal(err)
		}
		res, err := ResolveTLS(TLSWiring{
			Posture:       TLSPostureRequire,
			CADir:         caDir,
			CADirExplicit: true,
			TLSAddr:       "0.0.0.0:7743",
			Addr:          "0.0.0.0:7701",
			FallbackHost:  fallback,
		})
		if err != nil {
			t.Fatalf("require + addr 0.0.0.0 + no tls-host must boot: %v", err)
		}
		if !res.UseTLS {
			t.Fatalf("require resolution did not enable TLS: %+v", res)
		}
		leaf := p3304ReadLeaf(t, filepath.Join(caDir, "tls"))
		sanHost := ""
		if len(leaf.DNSNames) > 0 {
			sanHost = leaf.DNSNames[0]
		}
		if sanHost != fallback {
			t.Fatalf("leaf SAN host = %q, want TLSFallbackHost %q (DNS=%v IP=%v)", sanHost, fallback, leaf.DNSNames, leaf.IPAddresses)
		}

		srv := NewServer("0.0.0.0:7701", "tok", "")
		srv.SetCADir(caDir)
		srv.SetBuilderPath("", t.TempDir())
		srv.SetTLSPosture(TLSPostureRequire, "0.0.0.0:7743", false)
		srv.SetTLSHosts(nil)
		srv.SetAdvertisedAddr("")

		b64, err := srv.builder.generateConfigB64(&BuildConfig{
			Name: "p3305fh", OS: "linux", Arch: "amd64",
			ServerURL: "ws://139.99.209.235:7701/ws", Token: "tok", Permissions: "full",
		})
		if err != nil {
			t.Fatalf("build on require server with fallback host failed: %v", err)
		}
		m := p3305DecodeConfig(t, b64)
		want := "wss://" + net.JoinHostPort(fallback, "7743") + "/ws"
		if m["server"] != want {
			t.Fatalf("server = %v, want %s (builder must use the leaf's host resolution)", m["server"], want)
		}
		ca, _ := m["ca_pem"].(string)
		pool := x509.NewCertPool()
		if ca == "" || !pool.AppendCertsFromPEM([]byte(ca)) {
			t.Fatalf("require build emitted no parsable ca_pem: %q", ca)
		}
	})

	// (b) --tls-host 0.0.0.0 is an unspecified IP: boot error, never a build.
	t.Run("R2 tls-host 0.0.0.0 refused at boot", func(t *testing.T) {
		_, err := classifyTLSHosts([]string{"0.0.0.0"}, "0.0.0.0:7701", fallback)
		if err == nil {
			t.Fatal("classifyTLSHosts accepted --tls-host 0.0.0.0")
		}
		if !strings.Contains(err.Error(), "unspecified address") {
			t.Fatalf("classifyTLSHosts(0.0.0.0) error = %v, want unspecified-address refusal", err)
		}
		t.Logf("classifyTLSHosts refused: %v", err)

		dir := p3304Dir(t)
		caDir := filepath.Join(dir, "ca")
		if err := os.MkdirAll(caDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveTLS(TLSWiring{
			Posture:       TLSPostureRequire,
			CADir:         caDir,
			CADirExplicit: true,
			TLSAddr:       "0.0.0.0:7743",
			Addr:          "0.0.0.0:7701",
			TLSHosts:      []string{"0.0.0.0"},
			FallbackHost:  fallback,
		}); err == nil || !strings.Contains(err.Error(), "unspecified address") {
			t.Fatalf("ResolveTLS(--tls-host 0.0.0.0) = %v, want unspecified-address boot error", err)
		}
	})

	// (c) --advertised-addr 0.0.0.0:7701 is rejected on the fallback leg and
	// the builder never emits wss://0.0.0.0/::.
	t.Run("R2 advertised 0.0.0.0 refused and never emitted", func(t *testing.T) {
		adv := TLSFallbackHost("0.0.0.0:7701")
		_, err := classifyTLSHosts(nil, "0.0.0.0:7701", adv)
		if err == nil || !strings.Contains(err.Error(), "unspecified address") {
			t.Fatalf("classifyTLSHosts(advertised 0.0.0.0) = %v, want unspecified-address refusal", err)
		}
		t.Logf("classifyTLSHosts(advertised 0.0.0.0) refused: %v", err)

		dir := p3304Dir(t)
		caDir := filepath.Join(dir, "ca")
		if err := os.MkdirAll(caDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveTLS(TLSWiring{
			Posture:       TLSPostureRequire,
			CADir:         caDir,
			CADirExplicit: true,
			TLSAddr:       "0.0.0.0:7743",
			Addr:          "0.0.0.0:7701",
			FallbackHost:  adv,
		}); err == nil || !strings.Contains(err.Error(), "unspecified address") {
			t.Fatalf("ResolveTLS(advertised 0.0.0.0) = %v, want unspecified-address boot error", err)
		}

		srv := NewServer("0.0.0.0:7701", "tok", "")
		srv.SetCADir(caDir)
		srv.SetBuilderPath("", t.TempDir())
		srv.SetTLSPosture(TLSPostureRequire, "0.0.0.0:7743", false)
		srv.SetAdvertisedAddr("0.0.0.0:7701")
		u, err := srv.builderWSSURL()
		if err == nil {
			t.Fatalf("builderWSSURL with advertised 0.0.0.0 returned %q, want error", u)
		}
		if strings.Contains(u, "0.0.0.0") || strings.Contains(u, "::") {
			t.Fatalf("builder emitted a wildcard endpoint: %q", u)
		}
	})

	// (d) no host resolves (fallback forced empty): the named refusal, never
	// a plaintext pass-through.
	t.Run("R1 no host resolves refuses the build", func(t *testing.T) {
		old := tlsHostnameLookup
		tlsHostnameLookup = func() (string, error) { return "", errors.New("forced empty hostname") }
		defer func() { tlsHostnameLookup = old }()

		srv := NewServer("0.0.0.0:7701", "tok", "")
		srv.SetCADir(t.TempDir())
		srv.SetBuilderPath("", t.TempDir())
		srv.SetTLSPosture(TLSPostureRequire, "0.0.0.0:7743", false)
		srv.SetTLSHosts(nil)
		srv.SetAdvertisedAddr("")

		if _, err := srv.builderWSSURL(); err == nil || !strings.Contains(err.Error(), errBuildNoTLSHost.Error()) {
			t.Fatalf("builderWSSURL with no host = %v, want named refusal %q", err, errBuildNoTLSHost.Error())
		}
		b64, err := srv.builder.generateConfigB64(&BuildConfig{
			Name: "p3305fh", OS: "linux", Arch: "amd64",
			ServerURL: "ws://139.99.209.235:7701/ws", Token: "tok", Permissions: "full",
		})
		if err == nil {
			t.Fatalf("generateConfigB64 passed the request URL through on a require server with no host: %s", b64)
		}
		if !strings.Contains(err.Error(), errBuildNoTLSHost.Error()) {
			t.Fatalf("build refusal = %v, want named refusal %q", err, errBuildNoTLSHost.Error())
		}
		if b64 != "" {
			t.Fatalf("refused build still returned a config: %q", b64)
		}
		t.Logf("build refused: %v", err)
	})
}
