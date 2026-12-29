package server

// P33-05 — builder CA distribution cells (design §4): generateConfigB64 emits
// `ca_pem` for a wss:// server URL, never emits key material or a cert path,
// and fails the build when no CA is loaded.

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func p3305DecodeConfig(t *testing.T, b64 string) map[string]interface{} {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode config json: %v (%s)", err, raw)
	}
	return m
}

func TestP33_04_BuildEmbedsCA(t *testing.T) {
	caDir := t.TempDir()
	cm := NewCAManager(caDir)
	caPEM := cm.CACertPEM()
	if len(caPEM) == 0 {
		t.Fatalf("CA manager produced no PEM (dir=%s)", caDir)
	}

	bm := NewBuilderManager("", t.TempDir())
	bm.SetCAPEMProvider(func() ([]byte, error) { return cm.CACertPEM(), nil })
	build := &BuildConfig{
		Name:        "p3305-agent",
		OS:          "linux",
		Arch:        "amd64",
		ServerURL:   "wss://139.99.209.235:443/ws",
		Token:       "tok",
		Permissions: "full",
	}

	b64, err := bm.generateConfigB64(build)
	if err != nil {
		t.Fatalf("generateConfigB64(wss) failed with a CA loaded: %v", err)
	}
	m := p3305DecodeConfig(t, b64)

	ca, _ := m["ca_pem"].(string)
	if ca == "" {
		t.Fatalf("wss build emitted no ca_pem: %v", m)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ca)) {
		t.Fatalf("emitted ca_pem does not parse as a certificate")
	}
	if strings.Contains(ca, "PRIVATE KEY") {
		t.Fatalf("emitted ca_pem contains PRIVATE KEY material")
	}
	raw, _ := base64.StdEncoding.DecodeString(b64)
	if strings.Contains(string(raw), "PRIVATE KEY") {
		t.Fatalf("emitted config contains PRIVATE KEY material")
	}
	if _, hasCert := m["cert"]; hasCert {
		t.Fatalf("wss build emitted a cert path: %v", m["cert"])
	}
	if m["server"] != build.ServerURL {
		t.Fatalf("server = %v, want %s", m["server"], build.ServerURL)
	}

	t.Run("no CA loaded fails the build", func(t *testing.T) {
		bm2 := NewBuilderManager("", t.TempDir())
		_, err := bm2.generateConfigB64(build)
		if err == nil {
			t.Fatalf("wss build succeeded with no CA loaded — the unverifiable-agent refusal is missing")
		}
		want := "build: server URL is wss:// but no CA is loaded — pass --ca-dir before building agents"
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal text = %q, want it to contain %q", err.Error(), want)
		}
	})

	t.Run("ws URL needs no CA", func(t *testing.T) {
		bm2 := NewBuilderManager("", t.TempDir())
		wsBuild := *build
		wsBuild.ServerURL = "ws://127.0.0.1:7700/ws"
		b64, err := bm2.generateConfigB64(&wsBuild)
		if err != nil {
			t.Fatalf("ws build with no CA failed: %v", err)
		}
		if _, has := p3305DecodeConfig(t, b64)["ca_pem"]; has {
			t.Fatalf("ws build unexpectedly carried ca_pem")
		}
	})

	// P33-05F — A4b: a server in --tls-posture require with --tls-host and
	// --tls-addr: the builder sets `server` to the server's own wss endpoint,
	// overriding a plaintext request ServerURL, and carries ca_pem.
	t.Run("require TLS endpoint overrides a plaintext request", func(t *testing.T) {
		srv := NewServer("0.0.0.0:7701", "tok", "")
		srv.SetCADir(caDir)
		srv.SetBuilderPath("", t.TempDir())
		srv.SetTLSPosture("require", "0.0.0.0:7743", false)
		srv.SetTLSHosts([]string{"139.99.209.235"})

		plain := *build
		plain.ServerURL = "ws://139.99.209.235:7701/ws"
		b64, err := srv.builder.generateConfigB64(&plain)
		if err != nil {
			t.Fatalf("require build with a ws:// request failed: %v", err)
		}
		m := p3305DecodeConfig(t, b64)
		want := "wss://139.99.209.235:7743/ws"
		if m["server"] != want {
			t.Fatalf("server = %v, want %s (builder must use the server's wss endpoint)", m["server"], want)
		}
		ca, _ := m["ca_pem"].(string)
		if ca == "" {
			t.Fatalf("require build emitted no ca_pem: %v", m)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			t.Fatalf("emitted ca_pem does not parse as a certificate")
		}
		raw, _ := base64.StdEncoding.DecodeString(b64)
		if strings.Contains(string(raw), "PRIVATE KEY") {
			t.Fatalf("emitted config contains PRIVATE KEY material")
		}
		if _, hasCert := m["cert"]; hasCert {
			t.Fatalf("require build emitted a cert path: %v", m["cert"])
		}
	})

	t.Run("off posture keeps ServerURL pass-through", func(t *testing.T) {
		srv := NewServer("0.0.0.0:7701", "tok", "")
		srv.SetCADir(caDir)
		srv.SetBuilderPath("", t.TempDir())
		plain := *build
		plain.ServerURL = "ws://127.0.0.1:7701/ws"
		b64, err := srv.builder.generateConfigB64(&plain)
		if err != nil {
			t.Fatalf("off-posture ws build failed: %v", err)
		}
		if got := p3305DecodeConfig(t, b64)["server"]; got != plain.ServerURL {
			t.Fatalf("off-posture server = %v, want pass-through %s", got, plain.ServerURL)
		}
	})
}
