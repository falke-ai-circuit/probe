package server

// P33-04 — serve-side TLS wiring (design §2 posture + §3 cert issuance).
//
// The design's rule is that TLS is a POSTURE, not a pair of optional flags:
// `--tls-posture off|require` on both entrypoints, validated here so the two
// mains cannot drift (the ValidateTokenTTL precedent). Under `require` the
// certificate is resolved in ONE order — (1) a --cert-file/--key-file pair,
// (2) else an explicit --ca-dir whose CA mints the server leaf under --tls-dir,
// (3) else refuse to start before any listener binds. Error text is the
// contract: one string per refusal cause, naming the flag.

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TLS posture values (design §2). Anything else is a boot error naming the
// flag — never a silent fallback to off.
const (
	TLSPostureOff     = "off"
	TLSPostureRequire = "require"
)

// TLSWiring is the boot-time TLS input set both entrypoints hand to
// ResolveTLS. Everything the validator and the resolver need lives here so the
// two mains pass the same shape (parity, not two copies of the rule).
type TLSWiring struct {
	Posture       string
	CertFile      string
	KeyFile       string
	CADir         string
	TLSDir        string
	CADirExplicit bool // --ca-dir flag set, or PROBE_CA_DIR non-empty
	TLSAddr       string
	Transition    bool
	TLSHosts      []string
	Addr          string // the --addr value (SAN fallback host source)
	FallbackHost  string // advertised host when --addr is 0.0.0.0 / empty
}

// TLSResolved is the outcome of ResolveTLS: the effective listener posture and
// the cert/key paths the TLS constructor is fed (never the empty flag pair).
type TLSResolved struct {
	Posture    string
	UseTLS     bool
	CertFile   string
	KeyFile    string
	TLSAddr    string
	Transition bool
	FromCA     bool
}

// tlsIsTempDir reports whether dir is (or is under) a container-layer
// temporary path: /tmp, /var/tmp or os.TempDir(). Design §2 cause (c) / D-3b.
func tlsIsTempDir(dir string) bool {
	if dir == "" {
		return false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	abs = filepath.Clean(abs)
	prefixes := []string{"/tmp", "/var/tmp"}
	if td := os.TempDir(); td != "" {
		prefixes = append(prefixes, filepath.Clean(td))
	}
	for _, p := range prefixes {
		if p == "" || p == "/" {
			continue
		}
		if abs == p || strings.HasPrefix(abs, p+"/") {
			return true
		}
	}
	return false
}

// ValidateTLSPosture is the ONE rule both entrypoints call (design §2). It
// covers the posture vocabulary, the listener matrix and refusal causes (a)-(c);
// cause (d) — CA init / leaf issuance failure — is raised by ResolveTLS when it
// tries to write, because it needs the filesystem.
func ValidateTLSPosture(posture string, certFile, keyFile string, caDir, tlsDir string, caDirExplicit, transition, tlsAddrSet bool) error {
	switch posture {
	case TLSPostureOff, "":
		if tlsAddrSet || transition {
			return fmt.Errorf("--tls-addr requires --tls-posture require (--tls-posture is off: today's surface is unchanged; a --tls-addr or --tls-transition under off is a boot error, not a silent plaintext server)")
		}
		return nil
	case TLSPostureRequire:
	default:
		return fmt.Errorf("unknown --tls-posture %q: valid values are off and require", posture)
	}

	// require: the listener matrix first — a transition without a separate TLS
	// address has no plaintext address to keep open.
	if transition && !tlsAddrSet {
		return fmt.Errorf("--tls-transition requires --tls-addr — there is no separate plaintext address to keep open")
	}

	// (1) a full flag pair is the certificate source and is used as given.
	if certFile != "" && keyFile != "" {
		return nil
	}
	// (b) half a pair is a boot error under require, not a plaintext server.
	if certFile != "" {
		return fmt.Errorf("--tls-posture require: --cert-file given without --key-file (a half pair is a boot error under require, not a plaintext server)")
	}
	if keyFile != "" {
		return fmt.Errorf("--tls-posture require: --key-file given without --cert-file (a half pair is a boot error under require, not a plaintext server)")
	}
	// (a) no pair and no explicit --ca-dir: refuse.
	if !caDirExplicit {
		return fmt.Errorf("--tls-posture require: no certificate — pass both --cert-file and --key-file, or pass --ca-dir on a persistent volume so the leaf can be issued from the CA; refusing to serve plaintext")
	}
	// (c) the CA is the certificate source: a temporary path is a refusal.
	if tlsIsTempDir(caDir) {
		return fmt.Errorf("--tls-posture require: --ca-dir %s is a temporary path — the CA there is container-layer and is lost on recreate; pass --ca-dir on a persistent volume", caDir)
	}
	if tlsDir != "" && tlsIsTempDir(tlsDir) {
		return fmt.Errorf("--tls-posture require: --tls-dir %s is a temporary path — the leaf there is container-layer and is lost on recreate; pass --tls-dir on a persistent volume", tlsDir)
	}
	return nil
}

// tlsHostFromAddr strips the port from an --addr value; "" when it has no
// usable host.
func tlsHostFromAddr(addr string) string {
	if addr == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// TLSFallbackHost derives the advertised-host SAN fallback: the host of
// --advertised-addr when given, else the OS host name.
func TLSFallbackHost(advertisedAddr string) string {
	if h := tlsHostFromAddr(strings.TrimSpace(advertisedAddr)); h != "" {
		return h
	}
	if h, err := tlsHostnameLookup(); err == nil {
		return h
	}
	return ""
}

// tlsHostnameLookup is os.Hostname; a package var so cells can force the
// fallback host empty (P33-05FH).
var tlsHostnameLookup = os.Hostname

// tlsHostUnspecified reports whether a host value is empty or an unspecified
// IP literal (0.0.0.0, ::, [::]). An unspecified address can never be a
// certificate SAN and can never be dialled (P33-05FH, gate P33-05GG R2).
func tlsHostUnspecified(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return true
	}
	v = strings.TrimSuffix(strings.TrimPrefix(v, "["), "]")
	ip := net.ParseIP(v)
	return ip != nil && ip.IsUnspecified()
}

// tlsValidHostname is the hostname half of the §3 SAN type rule: labels of
// alphanumerics and inner hyphens, dot-separated, no port, no scheme, no
// whitespace. Anything that is neither this nor net.ParseIP is a boot error.
func tlsValidHostname(v string) bool {
	if v == "" || len(v) > 253 {
		return false
	}
	if strings.ContainsAny(v, ":/\\ \t\r\n[]") {
		return false
	}
	labels := strings.Split(v, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 {
			return false
		}
		if strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return false
		}
		for _, c := range l {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

// tlsLeafSANs is the classified SAN set: an IP literal goes ONLY to
// IPAddresses, a hostname ONLY to DNSNames (Go's VerifyHostname checks one
// field per type — design F5).
type tlsLeafSANs struct {
	DNS []string
	IPs []net.IP
}

func (s tlsLeafSANs) String() string {
	parts := make([]string, 0, len(s.IPs)+len(s.DNS))
	for _, ip := range s.IPs {
		parts = append(parts, "IP:"+ip.String())
	}
	for _, d := range s.DNS {
		parts = append(parts, "DNS:"+d)
	}
	return strings.Join(parts, ",")
}

// classifyTLSHosts applies the §3 SAN type rule. With no --tls-host values the
// SANs come from --addr's host when it is not 0.0.0.0/::, else the advertised
// (fallback) host.
func classifyTLSHosts(hosts []string, addr, fallbackHost string) (tlsLeafSANs, error) {
	var s tlsLeafSANs
	values := hosts
	if len(values) == 0 {
		h := tlsHostFromAddr(addr)
		if tlsHostUnspecified(h) {
			h = fallbackHost
		}
		values = []string{h}
	}
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" {
			return s, fmt.Errorf("invalid --tls-host value %q: not an IP and not a hostname", raw)
		}
		if tlsHostUnspecified(v) {
			return s, fmt.Errorf("invalid TLS host value %q: unspecified address (0.0.0.0/::) cannot be a certificate SAN", raw)
		}
		if ip := net.ParseIP(v); ip != nil {
			s.IPs = append(s.IPs, ip)
			continue
		}
		if !tlsValidHostname(v) {
			return s, fmt.Errorf("invalid --tls-host value %q: not an IP and not a hostname", raw)
		}
		s.DNS = append(s.DNS, v)
	}
	return s, nil
}

// loadForRequire is the strict CA load under --tls-posture require: a CA is
// minted ONLY when neither ca.crt nor ca.key exists; existing-but-partial,
// unreadable or malformed material is an error (cause d), never a reason to
// silently mint a new CA over operators' material.
func (cm *CAManager) loadForRequire() error {
	if cm.caDir == "" {
		return fmt.Errorf("empty CA directory")
	}
	certPath := filepath.Join(cm.caDir, "ca.crt")
	keyPath := filepath.Join(cm.caDir, "ca.key")
	_, errC := os.Stat(certPath)
	_, errK := os.Stat(keyPath)
	certExists, keyExists := errC == nil, errK == nil
	if !certExists && !keyExists {
		if err := os.MkdirAll(cm.caDir, 0o755); err != nil {
			return fmt.Errorf("create CA directory: %w", err)
		}
		return cm.generateCA(cm.caDir)
	}
	if !certExists || !keyExists {
		return fmt.Errorf("incomplete CA material in %s: ca.crt present=%v ca.key present=%v", cm.caDir, certExists, keyExists)
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return fmt.Errorf("read ca.crt: %w", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("read ca.key: %w", err)
	}
	return cm.loadFromPEM(certPEM, keyPEM)
}

// logCAFingerprint prints the operator's CA presence marker (design §3): the
// SHA-256 of the PUBLIC certificate only, never the key.
func logCAFingerprint(cm *CAManager) {
	if cm == nil || cm.caCert == nil {
		return
	}
	sum := sha256.Sum256(cm.caCert.Raw)
	log.Printf("[ca] ca.crt sha256=%x serial=%s notAfter=%s", sum, cm.caCert.SerialNumber.String(), cm.caCert.NotAfter.UTC().Format(time.RFC3339))
}

// leafUsable reports whether the existing leaf may be served: readable,
// parseable, more than 30 days of life left (design §3 renewal window), signed
// by the current CA, and its key file present. Anything else is RE-ISSUED —
// never its own refusal.
func leafUsable(certPath, keyPath string, ca *x509.Certificate) bool {
	raw, err := os.ReadFile(certPath)
	if err != nil {
		return false
	}
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "CERTIFICATE" {
		return false
	}
	leaf, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return false
	}
	if time.Now().Add(30 * 24 * time.Hour).After(leaf.NotAfter) {
		return false
	}
	if ca != nil && leaf.CheckSignatureFrom(ca) != nil {
		return false
	}
	if _, err := os.Stat(keyPath); err != nil {
		return false
	}
	return true
}

// issueServerLeaf signs a fresh server leaf from the CA (90 days, ECDSA
// P-256) and writes cert 0644 / key 0600 atomically.
func issueServerLeaf(cm *CAManager, certPath, keyPath string, sans tlsLeafSANs) error {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.caCert == nil || cm.caKey == nil {
		return fmt.Errorf("CA not initialized")
	}
	key, err := ecdsa.GenerateKey(curveForCA(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate leaf key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return fmt.Errorf("leaf serial: %w", err)
	}
	now := time.Now()
	cn := "probe-server"
	if len(sans.DNS) > 0 {
		cn = sans.DNS[0]
	} else if len(sans.IPs) > 0 {
		cn = sans.IPs[0].String()
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   cn,
			Organization: []string{"PROBE"},
		},
		NotBefore:             now.Add(-1 * time.Minute),
		NotAfter:              now.Add(90 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
		DNSNames:              sans.DNS,
		IPAddresses:           sans.IPs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, cm.caCert, &key.PublicKey, cm.caKey)
	if err != nil {
		return fmt.Errorf("sign leaf: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return fmt.Errorf("marshal leaf key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := writeFileAtomic(certPath, certPEM, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", certPath, err)
	}
	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", keyPath, err)
	}
	log.Printf("[tls] issued server leaf serial=%s notAfter=%s sans=%s", serial.String(), tmpl.NotAfter.UTC().Format(time.RFC3339), sans.String())
	return nil
}

// ResolveTLS is the boot-time entrypoint helper: validate the posture and
// resolve the certificate in the design's ONE order, issuing/renewing the leaf
// when the CA is the source. Any error is a refusal — the caller exits 1 before
// binding a listener.
func ResolveTLS(w TLSWiring) (TLSResolved, error) {
	posture := strings.TrimSpace(w.Posture)
	if posture == "" {
		posture = TLSPostureOff
	}
	tlsDir := w.TLSDir
	if tlsDir == "" && w.CADir != "" {
		tlsDir = filepath.Join(w.CADir, "tls")
	}
	if err := ValidateTLSPosture(posture, w.CertFile, w.KeyFile, w.CADir, tlsDir, w.CADirExplicit, w.Transition, w.TLSAddr != ""); err != nil {
		return TLSResolved{}, err
	}
	res := TLSResolved{Posture: posture, TLSAddr: w.TLSAddr, Transition: w.Transition}
	if posture == TLSPostureOff {
		res.CertFile, res.KeyFile = w.CertFile, w.KeyFile
		res.UseTLS = w.CertFile != "" && w.KeyFile != ""
		return res, nil
	}
	// (1) the flag pair is the source.
	if w.CertFile != "" && w.KeyFile != "" {
		res.UseTLS = true
		res.CertFile, res.KeyFile = w.CertFile, w.KeyFile
		return res, nil
	}
	// (2) explicit --ca-dir: the CA loads or is minted, the leaf is issued or
	// renewed under --tls-dir.
	cm := &CAManager{caDir: w.CADir}
	if err := cm.loadForRequire(); err != nil {
		return TLSResolved{}, fmt.Errorf("--tls-posture require: CA init failed in %s: %v — refusing to serve plaintext", w.CADir, err)
	}
	logCAFingerprint(cm)
	sans, err := classifyTLSHosts(w.TLSHosts, w.Addr, w.FallbackHost)
	if err != nil {
		return TLSResolved{}, err
	}
	certPath := filepath.Join(tlsDir, "server.crt")
	keyPath := filepath.Join(tlsDir, "server.key")
	if !leafUsable(certPath, keyPath, cm.caCert) {
		if err := issueServerLeaf(cm, certPath, keyPath, sans); err != nil {
			return TLSResolved{}, fmt.Errorf("--tls-posture require: leaf %s unusable and re-issue failed: %v — refusing to serve plaintext", certPath, err)
		}
	}
	res.UseTLS = true
	res.FromCA = true
	res.CertFile, res.KeyFile = certPath, keyPath
	return res, nil
}

// SetTLSPosture installs the P33-04 listener posture on the server: the
// posture string, the TLS listener address when it differs from --addr, and
// the transition flag (plaintext on --addr alongside TLS). Must be called
// before Start/StartTLS.
func (s *Server) SetTLSPosture(posture, tlsAddr string, transition bool) {
	s.tlsPosture = posture
	s.tlsAddr = tlsAddr
	s.tlsTransition = transition
}

// splitTLSHosts trims a comma-separated --tls-host value into its values.
func SplitTLSHosts(csv string) []string {
	var out []string
	for _, v := range strings.Split(csv, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// P33-04 — the TLS listener refuses plaintext without answering it.
//
// Go's http.Server otherwise writes a plaintext "400 Bad Request" to any HTTP
// request that hits an HTTPS port (net/http's tls.RecordHeaderError branch),
// so the design's listener gate (A2e: `curl http://<tls-addr>/health` → 000)
// would read 400. This listener peeks the first byte of every accepted
// connection: a TLS handshake record (0x16) is handed through unchanged, and
// anything else is closed WITHOUT a response, so a plaintext client sees a
// closed connection (curl 000) — the plaintext doorway is closed, not merely
// erroring.
type tlsSniffListener struct{ net.Listener }

type tlsSniffConn struct {
	net.Conn
	checked bool
	prefix  []byte
}

func (c *tlsSniffConn) Read(b []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(b, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	if !c.checked {
		c.checked = true
		var hdr [1]byte
		n, err := c.Conn.Read(hdr[:])
		if err != nil {
			return 0, err
		}
		if n == 1 && hdr[0] != 0x16 { // not a TLS handshake record
			_ = c.Conn.Close()
			return 0, io.EOF
		}
		c.prefix = hdr[:n]
		n2 := copy(b, c.prefix)
		c.prefix = c.prefix[n2:]
		return n2, nil
	}
	return c.Conn.Read(b)
}

func (l tlsSniffListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &tlsSniffConn{Conn: c}, nil
}
