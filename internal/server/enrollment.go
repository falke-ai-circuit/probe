package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

// ---------------------------------------------------------------------------
// Enrollment tokens
// ---------------------------------------------------------------------------

// EnrollmentToken represents a pre-shared token that allows an agent to enroll.
type EnrollmentToken struct {
	Token     string    `json:"token"`
	AgentName string    `json:"agent_name"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Used      bool      `json:"used"`
}

// EnrollmentManager manages enrollment tokens and persists them to
// enrollment.json. It uses a crypto/rand-based token generator.
type EnrollmentManager struct {
	mu       sync.Mutex
	tokens   map[string]*EnrollmentToken // token -> EnrollmentToken
	savePath string
}

// NewEnrollmentManager creates a new EnrollmentManager. If savePath is
// non-empty, existing tokens are loaded from disk.
func NewEnrollmentManager(savePath string) *EnrollmentManager {
	em := &EnrollmentManager{
		tokens:   make(map[string]*EnrollmentToken),
		savePath: savePath,
	}
	em.load()
	return em
}

// CreateToken generates a new enrollment token for the given agent name
// with the specified TTL. Returns the created token.
func (em *EnrollmentManager) CreateToken(agentName string, ttl time.Duration) (*EnrollmentToken, error) {
	token := generateEnrollmentToken()
	now := time.Now().UTC()
	et := &EnrollmentToken{
		Token:     token,
		AgentName: agentName,
		CreatedAt: now,
		ExpiresAt: now.Add(ttl),
		Used:      false,
	}
	em.mu.Lock()
	em.tokens[token] = et
	em.save()
	em.mu.Unlock()
	return et, nil
}

// ValidateToken checks whether the given token is valid (exists, not
// expired, not used). Returns the EnrollmentToken on success.
func (em *EnrollmentManager) ValidateToken(token string) (*EnrollmentToken, error) {
	em.mu.Lock()
	defer em.mu.Unlock()
	et, ok := em.tokens[token]
	if !ok {
		return nil, fmt.Errorf("enrollment token not found")
	}
	if et.Used {
		return nil, fmt.Errorf("enrollment token already used")
	}
	if time.Now().UTC().After(et.ExpiresAt) {
		return nil, fmt.Errorf("enrollment token expired")
	}
	return et, nil
}

// MarkUsed marks a token as used (one-time use).
func (em *EnrollmentManager) MarkUsed(token string) {
	em.mu.Lock()
	defer em.mu.Unlock()
	if et, ok := em.tokens[token]; ok {
		et.Used = true
		em.save()
	}
}

// ListTokens returns all enrollment tokens.
func (em *EnrollmentManager) ListTokens() []EnrollmentToken {
	em.mu.Lock()
	defer em.mu.Unlock()
	result := make([]EnrollmentToken, 0, len(em.tokens))
	for _, et := range em.tokens {
		result = append(result, *et)
	}
	return result
}

// RevokeToken removes a token, preventing its use.
func (em *EnrollmentManager) RevokeToken(token string) error {
	em.mu.Lock()
	defer em.mu.Unlock()
	if _, ok := em.tokens[token]; !ok {
		return fmt.Errorf("enrollment token not found")
	}
	delete(em.tokens, token)
	em.save()
	return nil
}

// --- persistence ---

func (em *EnrollmentManager) save() {
	if em.savePath == "" {
		return
	}
	ensureDir(em.savePath)
	data, err := json.MarshalIndent(em.tokens, "", "  ")
	if err != nil {
		log.Printf("[enrollment] save marshal error: %v", err)
		return
	}
	if err := writeFileAtomic(em.savePath, data, 0644); err != nil {
		log.Printf("[enrollment] save write error: %v", err)
	}
}

func (em *EnrollmentManager) load() {
	if em.savePath == "" {
		return
	}
	data, err := os.ReadFile(em.savePath)
	if err != nil {
		return // file doesn't exist yet
	}
	var tokens map[string]*EnrollmentToken
	if err := json.Unmarshal(data, &tokens); err != nil {
		log.Printf("[enrollment] load unmarshal error: %v", err)
		return
	}
	em.tokens = tokens
}

func generateEnrollmentToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err == nil {
		return fmt.Sprintf("enr-%x", b[:])
	}
	return fmt.Sprintf("enr-%d", time.Now().UnixNano())
}

// ---------------------------------------------------------------------------
// CA + per-agent certificate generation
// ---------------------------------------------------------------------------

// CAManager manages a self-signed CA used to sign per-agent certificates
// for mTLS. The CA key pair is generated on first run and persisted to disk.
type CAManager struct {
	caCert    *x509.Certificate
	caKey     *ecdsa.PrivateKey
	caCertPEM []byte
	caDir     string

	mu sync.Mutex
}

// NewCAManager creates a CAManager. The CA is loaded from caDir if it
// exists, otherwise a new CA is generated and saved.
func NewCAManager(caDir string) *CAManager {
	cm := &CAManager{caDir: caDir}
	if err := cm.loadOrGenerate(); err != nil {
		log.Printf("[ca] failed to load/generate CA: %v", err)
	}
	return cm
}

// CACertPEM returns the PEM-encoded CA certificate.
func (cm *CAManager) CACertPEM() []byte {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.caCertPEM
}

// SignAgentCert generates a per-agent certificate signed by the CA.
// Returns the agent cert PEM, agent private key PEM, and server CA PEM.
func (cm *CAManager) SignAgentCert(agentID string) (certPEM, keyPEM, caPEM []byte, err error) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	if cm.caCert == nil || cm.caKey == nil {
		return nil, nil, nil, fmt.Errorf("CA not initialized")
	}

	// Generate agent key pair.
	agentKey, err := ecdsa.GenerateKey(curveForCA(), rand.Reader)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generate agent key: %w", err)
	}

	// Create agent certificate template.
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   agentID,
			Organization: []string{"PROBE"},
		},
		NotBefore:             now.Add(-1 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour), // 1 year
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid:  true,
		IsCA:                  false,
	}

	agentCertDER, err := x509.CreateCertificate(rand.Reader, tmpl, cm.caCert, &agentKey.PublicKey, cm.caKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("sign agent cert: %w", err)
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: agentCertDER})
	keyDER, err := x509.MarshalECPrivateKey(agentKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("marshal agent key: %w", err)
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	caPEM = cm.caCertPEM

	return certPEM, keyPEM, caPEM, nil
}

// loadOrGenerate attempts to load the CA from disk; if not found, it
// generates a new self-signed CA and persists it.
func (cm *CAManager) loadOrGenerate() error {
	if cm.caDir == "" {
		return cm.generateCA("")
	}

	certPath := cm.caDir + "/ca.crt"
	keyPath := cm.caDir + "/ca.key"

	// Try loading existing CA.
	certPEM, err := os.ReadFile(certPath)
	if err == nil {
		keyPEM, errK := os.ReadFile(keyPath)
		if errK == nil {
			return cm.loadFromPEM(certPEM, keyPEM)
		}
	}

	// Generate new CA.
	if cm.caDir != "" {
		os.MkdirAll(cm.caDir, 0755)
	}
	return cm.generateCA(cm.caDir)
}

func (cm *CAManager) loadFromPEM(certPEM, keyPEM []byte) error {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return fmt.Errorf("failed to decode CA cert PEM")
	}
	caCert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("parse CA cert: %w", err)
	}

	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return fmt.Errorf("failed to decode CA key PEM")
	}
	caKey, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return fmt.Errorf("parse CA key: %w", err)
	}

	cm.caCert = caCert
	cm.caKey = caKey
	cm.caCertPEM = certPEM
	return nil
}

func (cm *CAManager) generateCA(persistDir string) error {
	// Generate CA key pair.
	caKey, err := ecdsa.GenerateKey(curveForCA(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate CA key: %w", err)
	}

	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "PROBE-CA",
			Organization: []string{"PROBE"},
		},
		NotBefore:             now.Add(-1 * time.Minute),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour), // 10 years
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature | x509.KeyUsageCRLSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid:  true,
		IsCA:                  true,
	}

	caCertDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("create CA cert: %w", err)
	}

	caCert, err := x509.ParseCertificate(caCertDER)
	if err != nil {
		return fmt.Errorf("parse CA cert: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caCertDER})
	keyDER, err := x509.MarshalECPrivateKey(caKey)
	if err != nil {
		return fmt.Errorf("marshal CA key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	cm.caCert = caCert
	cm.caKey = caKey
	cm.caCertPEM = certPEM

	// Persist to disk. Atomic writes: a truncated CA cert or key would be an
	// unparseable file that reports as "present" on the next boot.
	if persistDir != "" {
		_ = os.MkdirAll(persistDir, 0755)
		if err := writeFileAtomic(persistDir+"/ca.crt", certPEM, 0644); err != nil {
			return fmt.Errorf("persist CA cert: %w", err)
		}
		if err := writeFileAtomic(persistDir+"/ca.key", keyPEM, 0600); err != nil {
			return fmt.Errorf("persist CA key: %w", err)
		}
	}

	return nil
}

// curveForCA returns the elliptic curve used for key generation.
// Uses P-256 (secp256r1) — widely supported and performant.
func curveForCA() elliptic.Curve {
	return elliptic.P256()
}

// ---------------------------------------------------------------------------
// Agent revocation
// ---------------------------------------------------------------------------

// RevokedAgents tracks agent IDs that have been revoked. Revoked agents
// are rejected on WebSocket connect.
//
// P30-04: the set is DURABLE. path is the document it was loaded from and the
// one every Revoke writes to (empty = memory-only mode, no store configured).
// loadErr holds a load failure: while it is set the set is not trusted to be
// complete, so IsRevoked answers true for every id and Revoke refuses to write
// — a corrupt document must never widen access (revoke_persist.go).
type RevokedAgents struct {
	mu         sync.RWMutex
	revoked    map[string]bool
	provenance map[string]revokeClaim
	// origin names who a decision made through Revoke() — the OPERATOR path —
	// belongs to. It is a function because the server's own id is resolved
	// after this set is constructed (SetServerIdentity at boot); a string
	// copied at construction would pin "" forever.
	origin func() string
	// docVersion is the version of the document this set was loaded from, for
	// the log line and for tests that assert the migration read a v1 file.
	docVersion int
	path       string
	loadErr    error
}

// NewRevokedAgents creates an empty revocation set with persistence disabled;
// loadRevokedAgents adopts the store path at construction.
func NewRevokedAgents() *RevokedAgents {
	return &RevokedAgents{
		revoked:    make(map[string]bool),
		provenance: make(map[string]revokeClaim),
	}
}

// SetOriginSource declares where an operator-path revocation learns the origin
// it persists (P31-43). The peer path does not use it: applyPeerRevocation
// carries the frame's claim and the arrival credential explicitly.
//
// Nil is accepted and means the origin is not known yet — the entry then
// persists revokeOriginUnknown rather than an empty string, which would claim
// a decision named nobody.
func (ra *RevokedAgents) SetOriginSource(fn func() string) {
	ra.mu.Lock()
	ra.origin = fn
	ra.mu.Unlock()
}

// Revoke adds an agent ID to the revocation set and persists the document
// before adopting it in memory. A write failure returns an error and leaves
// the set unchanged: a revocation the caller reports as accepted must be one a
// restart reads back.
//
// P31-43: this is the OPERATOR path. The persisted claim's origin is this
// server's own declared id and its asserted_by is empty — no peer credential
// asserted it, this process decided it.
//
// P31-46: this is also a DECIDING path, so it is where a seq is allocated:
// seqAllocate derives the number from this document's per-origin maxima inside
// revokeLocked and persists it with the claim. Revoke allocates; RevokeAs
// carries. The returned claim is what the caller puts on the wire, which is why
// the number is already on disk by the time it can be marshalled.
func (ra *RevokedAgents) Revoke(agentID string) error {
	if agentID == "" {
		return nil
	}
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return ra.revokeLocked(agentID, ra.operatorOriginLocked(), "", seqAllocate, 0)
}

// RevokeAs is Revoke for a decision that ARRIVED from a peer: origin is the
// frame's claim and assertedBy is the arrival credential's fingerprint. Both are
// persisted (P31-43); neither is verified, and the document does not imply
// otherwise.
//
// P31-46 splits the two paths on exactly one axis: RevokeAs does NOT allocate a
// seq. The number this process records for a peer-supplied id is the number the
// frame carried (seq), passed through unchanged. Allocating here would give this
// server a counter that no one else shares, and would make the recorded seq
// depend on arrival order rather than on the decider's order — the opposite of
// what a tie-break for removal is for.
//
// A frame that carries no seq (a pre-P31-46 peer, or any sync chunk, which lists
// ids and not entries) lands as 0 = "not allocated". Nothing validates the value:
// a peer may claim any seq it likes, including one it never allocated and one
// that collides with its own earlier frames. That is stated in the artefact and
// it is the same honesty P31-42 applied to asserted_by.
func (ra *RevokedAgents) RevokeAs(agentID, origin, assertedBy string, seq int) error {
	if agentID == "" {
		return nil
	}
	ra.mu.Lock()
	defer ra.mu.Unlock()
	return ra.revokeLocked(agentID, origin, assertedBy, seqCarried, seq)
}

// Provenance returns the recorded claim for an id. ok=false means the id is not
// in the set; a zero-valued claim with ok=true is not possible, because every
// loaded id is given the migration default and every written one a real claim.
//
// This is the in-memory view. It is NOT the acceptance surface for persistence:
// the round-trip cell re-reads the file, because an in-memory map that agrees
// with itself proves nothing about what a restart would find.
func (ra *RevokedAgents) Provenance(agentID string) (revokeClaim, bool) {
	ra.mu.RLock()
	defer ra.mu.RUnlock()
	c, ok := ra.provenance[agentID]
	return c, ok
}

// operatorOriginLocked resolves the origin for an operator-path claim. Caller
// holds ra.mu. An unresolvable source yields revokeOriginUnknown: a decision
// whose author is not known is recorded as unknown, never as "" (which reads as
// "a claim that named nobody").
func (ra *RevokedAgents) operatorOriginLocked() string {
	if ra.origin == nil {
		return revokeOriginUnknown
	}
	if id := strings.TrimSpace(ra.origin()); id != "" {
		return id
	}
	return revokeOriginUnknown
}

// IsRevoked returns true if the agent ID has been revoked.
//
// While loadErr is set (the on-disk document exists and could not be read) it
// returns true for EVERY id: the deny-list cannot be trusted to be complete, so
// the safe answer is "refuse this registration", not "admit it".
func (ra *RevokedAgents) IsRevoked(agentID string) bool {
	ra.mu.RLock()
	defer ra.mu.RUnlock()
	if ra.loadErr != nil {
		return true
	}
	return ra.revoked[agentID]
}

// List returns all revoked agent IDs, sorted for a stable response and a stable
// document diff.
func (ra *RevokedAgents) List() []string {
	ra.mu.RLock()
	defer ra.mu.RUnlock()
	result := make([]string, 0, len(ra.revoked))
	for id := range ra.revoked {
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}

// IsAgentRevoked checks whether an agent has been revoked.
func (s *Server) IsAgentRevoked(agentID string) bool {
	if s.revokedAgents == nil {
		return false
	}
	return s.revokedAgents.IsRevoked(agentID)
}

// ---------------------------------------------------------------------------
// Capability-to-command mapping
// ---------------------------------------------------------------------------

// capabilityForCommand maps a protocol message type (command type) to the
// capability name an agent must advertise to handle it. Returns empty
// string for control messages (ping, pong, health) that don't require
// a specific capability.
func capabilityForCommand(msgType string) string {
	switch msgType {
	// Exec / shell
	case protocol.TypeExec, protocol.TypeExecPTY,
		protocol.TypeTaskList, protocol.TypeTaskStop:
		return "exec"

	// Filesystem
	case protocol.TypeFSList, protocol.TypeFSStat, protocol.TypeFSRead,
		protocol.TypeFileSave, protocol.TypeFileRemove,
		protocol.TypeFSMove, protocol.TypeFSMkdir, protocol.TypeFSHash:
		return "filesystem"

	// Screen capture
	case protocol.TypeCapture, protocol.TypeDisplayInfo,
		protocol.TypeDisplayRegion, protocol.TypeStreamBegin, protocol.TypeStreamEnd:
		return "capture"

	// Input
	case protocol.TypePointerClick, protocol.TypeTextInput,
		protocol.TypeKeyPress, protocol.TypeKeyCombo,
		protocol.TypePointerMove, protocol.TypePointerScroll, protocol.TypePointerDrag:
		return "input"

	// Window surface (P13-01 rows 13/14): enumeration/control is a screen-surface
	// primitive, gated on capture until a dedicated `ui` capability exists.
	case protocol.TypeUITree, protocol.TypeUIWindow:
		return "capture"

	// Process control
	case protocol.TypeProcList, protocol.TypeProcKill, protocol.TypeProcStart:
		return "process"

	// Network tunnel
	case protocol.TypeTunnelOpen, protocol.TypeTunnelClose, protocol.TypeTunnelData,
		protocol.TypeTunnelProbe:
		return "tunnel"

	// MITM
	case protocol.TypeMitmStart, protocol.TypeMitmStop, protocol.TypeMitmData:
		return "mitm"

	// Debugger
	case protocol.TypeDebugAttach, protocol.TypeDebugDetach,
		protocol.TypeDebugReadMem, protocol.TypeDebugModules, protocol.TypeDebugMemQuery:
		return "debug"

	// Desktop
	case protocol.TypeOpenLink, protocol.TypeNotify:
		return "desktop"

	// Clipboard
	case protocol.TypeClipboardRead, protocol.TypeClipboardWrite:
		return "clipboard"

	// Agent self-update
	case protocol.TypeAgentUpdate:
		return "update"

	// Sniffer
	case protocol.TypeSniffStart, protocol.TypeSniffStop:
		return "sniff"

	// Phase 7: New capabilities
	// SOCKS5 proxy
	case protocol.TypeSocks5Start, protocol.TypeSocks5Stop:
		return "socks5"

	// Port forwarding
	case protocol.TypePortForward:
		return "port_forward"

	// Port scanning
	case protocol.TypePortScan:
		return "port_scan"

	// Net connections
	case protocol.TypeNetConnections:
		return "net_info"

	// Autostart
	case protocol.TypeAutostartEnable, protocol.TypeAutostartDisable, protocol.TypeAutostartStatus:
		return "autostart"

	// File search
	case protocol.TypeFileSearch:
		return "file_search"

	// System info
	case protocol.TypeSysInfo:
		return "sysinfo"

	// Control messages — no capability required
	case protocol.TypePing, protocol.TypePong,
		protocol.TypeHealth,
		protocol.TypeTokenRotate, protocol.TypeAuthRefresh,
		protocol.TypeTokenRefresh, protocol.TypeAuthRequest:
		return ""

	default:
		return ""
	}
}

// HasCapability returns true if the agent's capability list includes
// the given capability. An agent with no capabilities advertised (empty
// or nil list) is treated as having all capabilities — this preserves
// backward compatibility with agents that don't advertise capabilities.
func HasCapability(agentCaps []string, required string) bool {
	if required == "" {
		return true
	}
	if len(agentCaps) == 0 {
		return true // backward compat: no caps advertised = all caps
	}
	for _, cap := range agentCaps {
		if cap == required {
			return true
		}
	}
	return false
}

// CheckAgentCapability checks whether the agent has the required
// capability for a given command type. Returns nil if allowed, or an
// error describing the missing capability.
func CheckAgentCapability(agentID string, agentCaps []string, msgType string) error {
	required := capabilityForCommand(msgType)
	if required == "" {
		return nil
	}
	if !HasCapability(agentCaps, required) {
		return fmt.Errorf("agent %s lacks required capability %q for command %q", agentID, required, msgType)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// ensureDir creates the parent directory of filePath if it doesn't exist.
func ensureDir(filePath string) {
	dir := ""
	for i := len(filePath) - 1; i >= 0; i-- {
		if filePath[i] == '/' {
			dir = filePath[:i]
			break
		}
	}
	if dir != "" && dir != "/" {
		os.MkdirAll(dir, 0755)
	}
}

// generateUUID generates a UUID v4 using crypto/rand.
func generateUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("agent-%d", time.Now().UnixNano())
	}
	// Set version (4) and variant (RFC 4122) bits.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ---------------------------------------------------------------------------
// HTTP handlers — enrollment
// ---------------------------------------------------------------------------

// EnrollRequest is the request body for POST /api/v1/enroll.
type EnrollRequest struct {
	Token       string   `json:"token"`
	Capabilities []string `json:"capabilities,omitempty"`
	// AgentK2Pub is P31-13's additive half: the agent's K2 PUBLIC key, base64
	// (or hex), presented for the server to RECORD at enrolment. Optional in
	// both directions — a v1.20.5 agent omits it and enrols exactly as before,
	// and the server treats its absence as "this agent does not participate",
	// recording nothing and allocating nothing.
	//
	// Only the PUBLIC half crosses the wire. The private seed is minted and
	// kept on the agent (LoadOrCreateAgentIdentity); see agent_k2_bindings.go
	// for why a server-minted private key was rejected.
	AgentK2Pub string `json:"agent_k2_pub,omitempty"`
}

// EnrollResponse is the response body for POST /api/v1/enroll.
//
// The certificate/private_key/server_ca/capabilities fields are UNCHANGED —
// P31-13's K2 half is additive, so a v1.20.5 client decoding this body sees
// exactly the shape it always saw.
type EnrollResponse struct {
	AgentID     string   `json:"agent_id"`
	Certificate string   `json:"certificate"`
	PrivateKey  string   `json:"private_key"`
	ServerCA    string   `json:"server_ca"`
	Capabilities []string `json:"capabilities,omitempty"`
	// AgentK2Registered states that this enrolment left a K2 binding on the
	// server, and AgentK2FP is which key it holds. Omitted when the request
	// carried no K2 (an old agent), so the field's ABSENCE is the statement
	// "nothing was recorded" rather than a false.
	AgentK2Registered bool   `json:"agent_k2_registered,omitempty"`
	AgentK2FP         string `json:"agent_k2_fp,omitempty"`
}

// handleV1Enroll handles POST /api/v1/enroll — validates an enrollment
// token, generates a unique agent ID, creates a per-agent certificate
// signed by the server CA, and returns the cert/key/CA for mTLS.
//
// P31-13 adds ONE step, and its POSITION is the unit: when the request carries
// an agent K2 public key it is RECORDED BEFORE the token is burned and before
// any certificate is handed out. Three consequences, each deliberate:
//
//   - the server holds the binding before the agent's first sealed dial, so the
//     pin gate can fire on first contact instead of trusting the first key it
//     is shown. That is the gap P31-10A's artefact names;
//   - a REFUSED enrolment costs the operator nothing. A K2 mismatch answers 409
//     with ENROLL_K2_MISMATCH and leaves the token unused, because burning the
//     token first would leave the operator holding a key they cannot re-present
//     and no way to retry — the refusal would be indistinguishable from an
//     outage;
//   - a K2 that cannot be PERSISTED is a refusal (500, named), never an
//     in-memory-only identity. Acceptance 4 in the brief, and the same read-back
//     rule P31-10A applies on the agent's own key (agent_k2_bindings.go:Record).
//
// The certificate/private_key/server_ca half is untouched, and the K2 field is
// optional in both directions: a v1.20.5 agent sends none, this handler records
// nothing, skips no step and answers the shape it always answered.
func (s *Server) handleV1Enroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return
	}

	var req EnrollRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON: "+err.Error())
		return
	}
	if req.Token == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "enrollment token is required")
		return
	}

	// Validate the enrollment token.
	et, err := s.enrollment.ValidateToken(req.Token)
	if err != nil {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "invalid enrollment token: "+err.Error())
		return
	}

	// P31-13: record the K2 half FIRST — before the certificate is minted and
	// before the token is consumed — so every refusal below is retryable.
	var k2FP string
	k2Presented := strings.TrimSpace(req.AgentK2Pub) != ""
	if k2Presented {
		name := strings.TrimSpace(et.AgentName)
		if name == "" || name == "unspecified" {
			// The binding is keyed by the name the agent will DECLARE in its
			// sec_hello. A token that names nobody cannot produce a pin any
			// handshake would ever look up, so recording it would be a record
			// with no reader. Refuse by name rather than invent a namespace.
			writeError(w, http.StatusBadRequest, "ENROLL_K2_NAME_REQUIRED",
				"a K2 public key was presented for an enrollment token that names no agent; the binding is keyed by the agent name the sealed handshake will declare, so the token must name the agent")
			return
		}
		pub, derr := decodeK2Pub(req.AgentK2Pub)
		if derr != nil {
			writeError(w, http.StatusBadRequest, "ENROLL_K2_INVALID",
				"agent_k2_pub is not a usable Ed25519 public key: "+derr.Error())
			return
		}
		if s.k2bindings == nil {
			// A Server built without a store dir. Fail closed: an in-memory
			// binding would vanish at the next restart and the agent's next
			// enrolment would re-record over a pin an operator had published.
			// P31-14A step 5: counted. A host with an unwritable store presents
			// as a successful-looking deployment until the first sealed dial
			// fails; this is the number that says so at enrolment time.
			s.noteEnrollment(enrollRefusedK2Unpersisted)
			writeError(w, http.StatusInternalServerError, "ENROLL_K2_NOT_PERSISTED",
				"server has no store directory configured for K2 enrollment records; refusing to hold a K2 binding that would not survive a restart")
			return
		}
		if _, rerr := s.k2bindings.Record(name, pub, ""); rerr != nil {
			if errors.Is(rerr, ErrAgentK2Mismatch) {
				// NOT a rotation, and NOT a burned token: the recorded key is
				// still in force and the operator can re-enrol with the right
				// one using the same token.
				//
				// P31-14A step 5: counted BEFORE the 409 is written, so the
				// number and the client-visible refusal are the same event. The
				// cell pins this to the same code path that leaves the token
				// spendable — a future unit must not be able to count the
				// refusal while burning the token.
				s.noteEnrollment(enrollRefusedK2Mismatch)
				writeError(w, http.StatusConflict, protocol.CodeEnrollK2Mismatch, rerr.Error())
				return
			}
			s.noteEnrollment(enrollRefusedK2Unpersisted)
			writeError(w, http.StatusInternalServerError, "ENROLL_K2_NOT_PERSISTED", rerr.Error())
			return
		}
		k2FP = k2Fingerprint(pub)
	}

	// Generate unique agent ID (UUID).
	agentID := generateUUID()

	// Create per-agent certificate signed by the server CA.
	certPEM, keyPEM, caPEM, err := s.caManager.SignAgentCert(agentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to generate agent certificate: "+err.Error())
		return
	}

	// Mark token as used (one-time use). LAST: every refusal above happens
	// before this line, so a rejected enrolment leaves the token spendable.
	s.enrollment.MarkUsed(req.Token)

	log.Printf("[enrollment] agent %s enrolled (name=%q, token=%s)", agentID, et.AgentName, req.Token[:12]+"...")

	resp := EnrollResponse{
		AgentID:      agentID,
		Certificate:  string(certPEM),
		PrivateKey:   string(keyPEM),
		ServerCA:     string(caPEM),
		Capabilities: req.Capabilities,
	}
	if k2Presented {
		resp.AgentK2Registered = true
		resp.AgentK2FP = k2FP
		log.Printf("[k2-enroll] agent %q enrolled with K2 fp=%s recorded server-side (pin binding exists before first sealed dial)", et.AgentName, k2FP[:16])
	}
	// P31-14A step 5: counted before the response is written, so a 201 the
	// client received is a number the server kept. ok_no_k2 is the DENOMINATOR
	// — without it ok_k2 cannot answer what fraction of the fleet can seal at
	// all, which is the number that decides whether flipping to enforce is a
	// rollout or an outage.
	if k2Presented {
		s.noteEnrollment(enrollOKK2)
	} else {
		s.noteEnrollment(enrollOKNoK2)
	}
	writeJSON(w, http.StatusCreated, resp)
}

// handleV1CreateEnrollmentToken handles POST /api/v1/enrollment-tokens —
// creates a new enrollment token (admin only).
func (s *Server) handleV1CreateEnrollmentToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return
	}

	if _, ok := s.v1CheckAuth(w, r, "enroll-manage"); !ok {
		return
	}

	var params struct {
		AgentName string `json:"agent_name"`
		TTLHours  int    `json:"ttl_hours"` // 0 = default 24h
	}
	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid JSON: "+err.Error())
		return
	}
	if params.AgentName == "" {
		params.AgentName = "unspecified"
	}
	ttl := time.Duration(params.TTLHours) * time.Hour
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}

	et, err := s.enrollment.CreateToken(params.AgentName, ttl)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create token: "+err.Error())
		return
	}

	log.Printf("[enrollment] token created for agent %q (expires in %v)", params.AgentName, ttl)
	writeJSON(w, http.StatusCreated, et)
}

// handleV1ListEnrollmentTokens handles GET /api/v1/enrollment-tokens —
// lists all enrollment tokens (admin only).
func (s *Server) handleV1ListEnrollmentTokens(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "enroll-manage"); !ok {
		return
	}
	tokens := s.enrollment.ListTokens()
	writeJSON(w, http.StatusOK, tokens)
}

// handleV1RevokeAgent handles POST /api/v1/agents/{id}/revoke —
// revokes an agent, preventing it from reconnecting.
//
// P30-04: the revocation is PERSISTED before it is answered. The operator is
// told 200 only when the deny-list document on disk names the agent, because a
// 200 for a revocation the next restart forgets is exactly the defect this unit
// removes. A failed write, or an unreadable existing document, is a named 500
// and leaves the in-memory set untouched.
func (s *Server) handleV1RevokeAgent(w http.ResponseWriter, r *http.Request) {
	agentID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "revoke"); !ok {
		return
	}
	if agentID == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "agent id is required")
		return
	}

	if err := s.revokedAgents.Revoke(agentID); err != nil {
		log.Printf("[server] agent %s NOT revoked: %v", agentID, err)
		writeError(w, http.StatusInternalServerError, "REVOKE_NOT_PERSISTED",
			"revocation of "+agentID+" did not persist: "+err.Error())
		return
	}
	log.Printf("[server] agent %s revoked by operator", agentID)
	// P31-F3: a revocation that only refuses the NEXT connection leaves the
	// revoked agent running with every capability it was admitted with. The
	// deny-list write above is the durable half; this is the live half, and it
	// is transport-blind — a direct socket and a channel behind a relay are
	// both terminated here by the same canonical bare name.
	if dropped := s.closeSessionsFor(agentID); dropped > 0 {
		log.Printf("[server] agent %s revoked: %d live session(s) terminated", agentID, dropped)
	}
	// P31-11: the durable+live halves above are LOCAL. A peer that admits
	// this agent through a relay it carries still answers to its own deny
	// list, so the revocation has to cross the link that joins us. Sent after
	// the local write succeeded — a peer is never told about a revocation this
	// server did not keep — and a send failure is repaired by the full
	// deny-list sync on the next link establishment.
	s.propagateRevoke(agentID)
	writeJSON(w, http.StatusOK, map[string]interface{}{"revoked": agentID})
}

// handleV1ListRevokedAgents handles GET /api/v1/agents/revoked —
// lists all revoked agent IDs.
func (s *Server) handleV1ListRevokedAgents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "revoke"); !ok {
		return
	}
	revoked := s.revokedAgents.List()
	writeJSON(w, http.StatusOK, map[string]interface{}{"revoked_agents": revoked})
}