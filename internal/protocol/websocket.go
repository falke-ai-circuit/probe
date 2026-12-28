package protocol

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  65536,
	WriteBufferSize: 65536,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

// P19-01: an explicit global opt-out from TLS certificate verification,
// read once per Dial from PROBE_TLS_SKIP_VERIFY. The silent insecure default
// is gone: a wss:// dial without a CA now fails loudly unless the operator
// sets this. The opt-out is logged on every dial that uses it.
//
// Callers that own an explicit operator flag may set this programmatically
// via SetSkipVerify at startup, before any dial.
var skipVerify = strings.EqualFold(strings.TrimSpace(os.Getenv("PROBE_TLS_SKIP_VERIFY")), "true")

// SetSkipVerify sets the process-wide skip-verify opt-out. Call at startup
// only, before any dial, from an explicit operator flag.
func SetSkipVerify(v bool) {
	skipVerify = v
}

// SkipVerify reports the current opt-out state (for tests and config dumps).
func SkipVerify() bool { return skipVerify }

// TLSConfigForPEM builds the client TLS config from CA certificate PEM bytes
// carried in the agent config (`ca_pem`, P33-05 design §4). Same body as
// TLSConfigFor, AppendCertsFromPEM instead of a file read, MinVersion TLS1.3
// and NO skip-verify arm: a ca_pem that does not parse is a hard error, never
// an unverified dial.
func TLSConfigForPEM(caPEM []byte) (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
	}
	certPool := x509.NewCertPool()
	if !certPool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("failed to parse ca_pem")
	}
	cfg.RootCAs = certPool
	return cfg, nil
}

// tlsConfigFor builds the client TLS config for a wss:// dial. caPEM is the
// embedded CA certificate PEM (`ca_pem`); certPath is the CA cert file path.
// Resolution is ONE order (P33-05 design §4): ca_pem → TLSConfigForPEM; else
// certPath → TLSConfigFor (which fails loudly when empty unless the explicit
// PROBE_TLS_SKIP_VERIFY=true opt-out is set).
func tlsConfigFor(certPath string, caPEM []byte) (*tls.Config, error) {
	if len(caPEM) > 0 {
		return TLSConfigForPEM(caPEM)
	}
	return TLSConfigFor(certPath)
}

// TLSConfigFor is the exported form of tlsConfigFor, for the relay's upstream
// dial (candidates.go) and any other internal dialer that must enforce the
// same P19-01 rule: wss:// without a CA fails loudly unless the explicit
// PROBE_TLS_SKIP_VERIFY=true opt-out is set.
func TLSConfigFor(certPath string) (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
	}
	if certPath != "" {
		certPool := x509.NewCertPool()
		certPEM, err := os.ReadFile(certPath)
		if err != nil {
			return nil, fmt.Errorf("read cert: %w", err)
		}
		if !certPool.AppendCertsFromPEM(certPEM) {
			return nil, fmt.Errorf("failed to parse cert")
		}
		cfg.RootCAs = certPool
		return cfg, nil
	}
	if skipVerify {
		log.Printf("[tls] WARNING: wss:// dial without CA — verification SKIPPED (PROBE_TLS_SKIP_VERIFY=true)")
		cfg.InsecureSkipVerify = true
		return cfg, nil
	}
	return nil, fmt.Errorf("wss:// dial refused: no CA certificate configured and verification cannot proceed — provide the server's CA cert (cert / --cert-file), or opt out explicitly with PROBE_TLS_SKIP_VERIFY=true")
}

// Dial connects to a remote WebSocket server. certPath is the CA cert
// used to verify the server's TLS certificate (for wss:// URLs). When
// clientCertFile and clientKeyFile are both non-empty they are loaded as a
// client certificate for TLS mutual authentication.
//
// P19-01: a wss:// URL with an empty certPath FAILS LOUDLY unless the
// explicit PROBE_TLS_SKIP_VERIFY=true opt-out is set (see tlsConfigFor).
func Dial(rawURL string, certPath string, caPEM []byte, clientCertFile string, clientKeyFile string, token string) (*websocket.Conn, error) {
	return DialWithTimeout(rawURL, certPath, caPEM, clientCertFile, clientKeyFile, token, 10*time.Second)
}

// DialWithTimeout is Dial with an explicit bound on the WHOLE upgrade attempt:
// the TCP connect, the TLS handshake and the HTTP upgrade must all complete
// inside timeout (gorilla's HandshakeTimeout covers the lot). A candidate that
// accepts TCP and never answers must not stall a candidate walk, so the walk
// calls this with its per-candidate bound. timeout <= 0 falls back to Dial's
// 10s.
func DialWithTimeout(rawURL string, certPath string, caPEM []byte, clientCertFile string, clientKeyFile string, token string, timeout time.Duration) (*websocket.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}

	dialer := &websocket.Dialer{
		HandshakeTimeout: timeout,
		ReadBufferSize:   65536,
		WriteBufferSize:  65536,
	}

	// Only apply TLS config for wss:// URLs; ws:// uses plain HTTP
	if u.Scheme == "wss" {
		tlsCfg, err := tlsConfigFor(certPath, caPEM)
		if err != nil {
			return nil, fmt.Errorf("dial %s: %w", rawURL, err)
		}
		dialer.TLSClientConfig = tlsCfg
		// Client certificate for TLS mutual authentication (mTLS).
		if clientCertFile != "" && clientKeyFile != "" {
			cert, err := tls.LoadX509KeyPair(clientCertFile, clientKeyFile)
			if err != nil {
				return nil, fmt.Errorf("load client cert: %w", err)
			}
			dialer.TLSClientConfig.Certificates = []tls.Certificate{cert}
		}
	}

	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	conn, _, err := dialer.Dial(u.String(), header)
	if err != nil {
		return nil, fmt.Errorf("dial: %w", err)
	}
	return conn, nil
}

// Listen starts a WebSocket server. certFile/keyFile are the server's TLS
// certificate and key (required for TLS). clientCAFile, when non-empty,
// enables TLS mutual authentication: client certificates are loaded into a
// pool and tls.RequireAndVerifyClientCert is set so the server rejects any
// client that does not present a valid certificate signed by the CA.
func Listen(addr string, certFile string, keyFile string, clientCAFile string) (*http.Server, *http.ServeMux, error) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS13,
	}

	// mTLS: require and verify client certificates when a client CA is provided.
	if clientCAFile != "" {
		caCert, err := os.ReadFile(clientCAFile)
		if err != nil {
			return nil, nil, fmt.Errorf("read client CA: %w", err)
		}
		caCertPool := x509.NewCertPool()
		if !caCertPool.AppendCertsFromPEM(caCert) {
			return nil, nil, fmt.Errorf("failed to parse client CA")
		}
		tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
		tlsConfig.ClientCAs = caCertPool
	}

	if certFile != "" {
		fingerprint, err := certFingerprint(certFile)
		if err != nil {
			return nil, nil, fmt.Errorf("cert fingerprint: %w", err)
		}
		fmt.Fprintf(os.Stderr, "TLS Certificate SHA256: %s\n", fingerprint)
	}

	mux := http.NewServeMux()
	server := &http.Server{
		Addr:      addr,
		TLSConfig: tlsConfig,
		Handler:   mux,
	}

	return server, mux, nil
}

func certFingerprint(certFile string) (string, error) {
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return "", fmt.Errorf("failed to parse certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(cert.Raw)), nil
}

func WriteMessage(conn *websocket.Conn, v interface{}) error {
	return conn.WriteJSON(v)
}

func ReadMessage(conn *websocket.Conn, v interface{}) error {
	return conn.ReadJSON(v)
}

func ReadRawMessage(conn *websocket.Conn) (json.RawMessage, error) {
	_, msg, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	return json.RawMessage(msg), nil
}

func GetUpgrader() *websocket.Upgrader {
	return &upgrader
}
