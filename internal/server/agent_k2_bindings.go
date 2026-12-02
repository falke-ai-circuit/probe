package server

// P31-13 — the enrollment RECORD half of §4.1: which K2 the agent had when it
// enrolled, held server-side BEFORE the agent's first sealed dial.
//
// The gap this closes is one-directional and P31-10A states it in its own
// artefact: "K2 provenance is the agent's own first run, not a server-issued
// enrollment record." An agent could HOLD a persistent K2 (agent_k2.go), but the
// server learned that key only by being told at handshake time, so the pin gate
// could not fire until an operator called SetAgentSecPin — which means the
// first contact was un-pinned or unpinnable, and P31-06's refusal to trust on
// first use degraded into "trust the first move, then pin".
//
// WHERE THE PRIVATE KEY IS GENERATED, AND WHY — the unit's one real decision.
// The seed is minted ON THE AGENT (LoadOrCreateAgentIdentity, unchanged) and
// only the PUBLIC half is uploaded here. The alternative — the server mints a
// seed and returns it in EnrollResponse — was rejected on the property the
// sealed handshake exists to prove: step 3 of §4.1 is "the agent signs T with
// K2.priv and the server verifies against the RECORDED pub". If the server can
// mint that private key, the server can produce sig_a for any agent, and the
// verification proves only that SOMEONE the server armed signed — the client
// half collapses into the server's own word. An uploaded public key keeps the
// asymmetry honest: exactly one party can ever sign with the key the pin names,
// and that party never sent the key anywhere.
//
// The trade stated in full: an agent that uploads chooses its own entropy and
// an operator cannot recover the key from the server (lose the agent's state
// directory and the identity is gone — re-enroll is the recovery, and this file
// refuses to perform it silently). A server that minted would let an operator
// audit, escrow and re-issue, and would make a lost state dir a routine
// re-provision — at the price of the server holding impersonation material for
// every agent in the fleet.
//
// PERSISTENCE — DURABLE, and the same rule as the two documents beside it
// (revoked_agents.json, agent_identities.json): <store dir>/agent_k2_bindings.json
// (PROBE_AGENT_K2_DB overrides), 0600, written through writeFileAtomic, loaded
// at construction. It has to be durable for the same reason the pin table has to
// survive a bounce: an in-memory binding would let the NEXT boot's re-enroll
// silently rotate the key, which is the failure P31-07 and P31-10A both refuse,
// and would leave a pinned fleet with a server that forgot why it was pinned.
//
// FAIL-CLOSED ON A BROKEN DOCUMENT — a file that exists and cannot be read,
// parsed or version-matched marks the store compromised: Record refuses to
// write over it (the unknown document may hold bindings a later enrolment would
// otherwise rotate) and Start/StartTLS refuse to serve (a server that cannot
// read its bindings cannot tell an enrolled agent from a fresh one, so its pin
// adoption would be an inference rather than a record).

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrAgentK2Mismatch reports an enrolment that presented a K2 different from the
// one this name already enrolled with. It is a REFUSAL, never a rotation: the
// recorded binding is left untouched and the caller answers a named code
// (protocol.CodeEnrollK2Mismatch) rather than overwriting an identity the fleet
// may already be pinned to.
var ErrAgentK2Mismatch = errors.New("server: agent K2 does not match its enrollment record")

// agentK2BindingsDocVersion is the schema version of agent_k2_bindings.json.
// Bumped only when a reader of the previous version could misread the file.
const agentK2BindingsDocVersion = 1

// agentK2Binding is one agent's enrolled K2. PubB64 is the material a pin is
// installed from; FP is the same key as SHA-256 hex, stored so a human comparing
// two servers' files compares what Identity.Fingerprint prints, and so the
// refusal can name both keys without re-deriving anything.
type agentK2Binding struct {
	PubB64     string `json:"pub_b64"`
	FP         string `json:"fp"`
	AgentID    string `json:"agent_id,omitempty"`
	RecordedAt string `json:"recorded_at,omitempty"`
}

// agentK2BindingsDoc is the on-disk document: canonical agent name -> binding.
// A map keyed by name (not an array) because the read this file serves is
// "the K2 for THIS arriving name", one lookup, and encoding/json sorts map keys
// so the diff is still stable.
type agentK2BindingsDoc struct {
	Version   int                       `json:"version"`
	UpdatedAt string                    `json:"updated_at,omitempty"`
	Bindings  map[string]agentK2Binding `json:"bindings"`
}

// AgentK2Bindings is the enrollment-side K2 registry. Zero value is not usable;
// construct with NewAgentK2Bindings.
type AgentK2Bindings struct {
	mu      sync.RWMutex
	path    string
	byName  map[string]agentK2Binding
	loadErr error
}

// NewAgentK2Bindings creates an empty store with persistence disabled (path
// ""), which is the mode a Server literal in a test gets. loadFrom adopts a
// store path at construction.
func NewAgentK2Bindings() *AgentK2Bindings {
	return &AgentK2Bindings{byName: make(map[string]agentK2Binding)}
}

// ResolveAgentK2BindingsPath is the ONE path rule for the binding document:
// PROBE_AGENT_K2_DB wins, otherwise the document sits beside the registry
// actually in use. Exported for the operator surface (cmd/probe k2-bindings
// verify), which must resolve the same file WITHOUT constructing a Server —
// constructing one to ask where a file lives is how a "diagnose" command
// acquires a boot's side effects.
//
// An empty registry path means no store dir is configured: persistence is
// DISABLED (path "") rather than pointed at a shared temp file, because a shared
// temp binding table would be adopted by the next unrelated server that boots.
func ResolveAgentK2BindingsPath(registryPath string) string {
	if p := strings.TrimSpace(os.Getenv("PROBE_AGENT_K2_DB")); p != "" {
		return p
	}
	if registryPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(registryPath), "agent_k2_bindings.json")
}

// agentK2BindingsPath resolves the document beside the registry actually in use
// — the same rule revokedAgentsPath and agentIdentitiesPath apply — so "beside
// registry.json" is true in production and in a t.TempDir() test without a
// second path knob. The rule itself lives in ResolveAgentK2BindingsPath.
func (s *Server) agentK2BindingsPath() string {
	reg := ""
	if s.registry != nil {
		reg = s.registry.savePath
	}
	return ResolveAgentK2BindingsPath(reg)
}

// AgentK2BindingsPath reports where bindings persist, for logs and for the
// acceptance run that has to name the file it corrupted. Empty means
// persistence is not configured.
func (s *Server) AgentK2BindingsPath() string { return s.agentK2BindingsPath() }

// loadAgentK2Bindings reads the document at construction and hands the path to
// the store so every later Record writes to the file it was read from.
//
// A MISSING file returns nil: first boot, nobody enrolled with a K2 yet. Every
// other read/parse/version failure returns an error AND marks the store
// compromised — the caller (NewServer) retains it, Start/StartTLS refuse to
// listen, and Record refuses to write over the unknown document.
func (s *Server) loadAgentK2Bindings() error {
	path := s.agentK2BindingsPath()
	if s.k2bindings == nil {
		s.k2bindings = NewAgentK2Bindings()
	}
	if path == "" {
		// Memory-only mode: said once, at boot, so no later line in this
		// process reads as claiming a durable binding.
		log.Printf("[k2-enroll] K2 enrollment records in memory only: no store dir configured (a restart will forget every enrolled K2 and the next enrolment will re-record it)")
		return nil
	}
	return s.k2bindings.loadFrom(path)
}

// loadFrom adopts path, then reads it. Caller is NewServer via
// loadAgentK2Bindings; exported to no one.
//
// ALL-OR-NOTHING (P31-38): the document is decoded into a LOCAL map and adopted
// only once every entry has validated. The earlier shape inserted each entry into
// kb.byName as the validation loop visited it, so a document whose Nth entry held
// an undecodable pub_b64 left entries 1..N-1 loaded AND set loadErr. Whether a
// prefix survived then depended on Go's map iteration order, which is not a
// security posture: the pin-adoption path reads the TABLE, not loadErr, so a
// partially-readable store could still pin an agent while Record was refusing to
// write to it. Fixing this at the call site (a loadErr check in Lookup) was
// rejected for the same reason the bug existed — a caller that forgets the check
// reintroduces it. A failed load now leaves ZERO entries.
func (kb *AgentK2Bindings) loadFrom(path string) error {
	kb.mu.Lock()
	defer kb.mu.Unlock()

	kb.path = path
	if kb.byName == nil {
		kb.byName = make(map[string]agentK2Binding)
	}

	// P31-39: the read/parse/validate work lives in auditAgentK2Bindings
	// (agent_k2_verify.go) so the operator's `probe k2-bindings verify` and this
	// loader enforce ONE rule set. The audit adopts nothing; it hands back an
	// Adoptable map ONLY when every entry validated, which is exactly the
	// all-or-nothing posture P31-38 bought — now also the posture of the
	// diagnostic that reads it.
	a := auditAgentK2Bindings(path)
	if !a.Exists && a.DocErr == nil {
		log.Printf("[k2-enroll] no K2 binding document at %s yet: starting empty", path)
		return nil
	}
	if a.DocErr != nil {
		return kb.compromiseLocked(a.DocErr)
	}
	if bad := a.firstBad(); bad != nil {
		// A binding we cannot decode is not a binding we can pin with, and
		// dropping it silently would make the next enrolment rotate a key some
		// operator may already have published.
		return kb.compromiseLocked(fmt.Errorf("agent k2 bindings %s: agent %q holds an unusable pub_b64: %v",
			path, bad.Name, bad.Err))
	}
	// Only now, with every entry validated, does the store adopt anything.
	kb.byName = a.Adoptable
	log.Printf("[k2-enroll] loaded %d enrolled K2 binding(s) from %s", len(kb.byName), path)
	return nil
}

// compromiseLocked records a load failure, drops whatever the table held, and
// returns the error.
//
// Clearing is part of the refusal, not tidiness: the reporting surface
// (Compromised/loadErr) and the lookup surface (Lookup/FingerprintOf/Len) must
// agree, or a caller that reads the table instead of the error pins from a
// document this process has already declared unusable.
func (kb *AgentK2Bindings) compromiseLocked(err error) error {
	kb.byName = make(map[string]agentK2Binding)
	kb.loadErr = err
	log.Printf("[k2-enroll] REFUSING TO RECORD: %v (K2 binding document unreadable; refusing to serve an incomplete binding table)", err)
	return err
}

// Compromised reports whether the document exists and could not be used. An
// operator surface can distinguish "nobody enrolled yet" from "I cannot tell".
func (kb *AgentK2Bindings) Compromised() bool {
	if kb == nil {
		return false
	}
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return kb.loadErr != nil
}

// k2StoreUnconfigured is the refusal for a Server with no store directory when
// an enrolment presents a K2. Recording it in memory only would be exactly the
// failure acceptance 4 names: the binding would exist for this process, vanish
// at the next restart, and the agent's NEXT enrolment would re-record a key that
// some operator had already pinned from this record. A binding that cannot be
// persisted is not a binding.
var k2StoreUnconfigured = errors.New("server: K2 binding store has no store directory configured")

// k2StoreUnreadable reports that the binding document exists and could not be
// read, so nothing may be written over it. Kept distinct from
// ErrAgentK2Mismatch: an unknown document cannot tell us the presented key is
// wrong, only that we cannot check it, and an operator who acts on "mismatch"
// would go looking for a rotated key that may not exist.
var k2StoreUnreadable = errors.New("server: K2 binding document is unreadable")

// Record binds name to pub, and REFUSES rather than rotates when a different
// key is already recorded for that name.
//
// The refusal is the point (P31-07/P31-10A): a key that changes under a pin is a
// new identity on the wire, and doing that silently at an enrolment would break
// every pin an operator published without telling them. recorded reports whether
// the binding was NEW; a re-enrolment of the same key is a successful no-op with
// recorded=false, so a reconnect-shaped retry costs no disk write.
//
// FAIL CLOSED ON EVERY WRITE PROBLEM, including "there is nowhere to write":
// a store with no path refuses (k2StoreUnconfigured) instead of keeping the
// binding in memory. A write failure returns the error and leaves the in-memory
// record untouched, so the caller can answer a named 5xx rather than telling the
// operator the enrolment took.
func (kb *AgentK2Bindings) Record(name string, pub ed25519.PublicKey, agentID string) (bool, error) {
	if kb == nil {
		return false, k2StoreUnconfigured
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return false, fmt.Errorf("server: cannot record a K2 for an empty agent name")
	}
	if len(pub) != ed25519.PublicKeySize {
		return false, fmt.Errorf("server: agent %s K2 is %d bytes, want %d", name, len(pub), ed25519.PublicKeySize)
	}
	fp := k2Fingerprint(pub)

	kb.mu.Lock()
	defer kb.mu.Unlock()
	if kb.path == "" {
		return false, k2StoreUnconfigured
	}
	if kb.byName == nil {
		kb.byName = make(map[string]agentK2Binding)
	}
	if kb.loadErr != nil {
		// Writing here would replace a document whose contents are unknown
		// with one built from an empty table — silently erasing every binding
		// the unreadable file still held. This is NOT a mismatch: the presented
		// key may be exactly right and unknown. Named separately so the handler
		// answers "not persisted" rather than accusing the agent of rotating.
		return false, fmt.Errorf("%w: %v; repair %s and restart", k2StoreUnreadable, kb.loadErr, kb.path)
	}

	if existing, ok := kb.byName[name]; ok {
		prev, derr := decodeK2Pub(existing.PubB64)
		if derr == nil && subtle.ConstantTimeCompare(prev, pub) == 1 {
			// Same key: idempotent, no write, no rotation.
			return false, nil
		}
		return false, fmt.Errorf("%w: agent %s presented fp %s, recorded fp %s — re-enrolment does not rotate a K2; clear the binding deliberately if this is a new identity",
			ErrAgentK2Mismatch, name, fp, existing.FP)
	}

	next := agentK2Binding{
		PubB64:     base64.StdEncoding.EncodeToString(pub),
		FP:         fp,
		AgentID:    strings.TrimSpace(agentID),
		RecordedAt: time.Now().UTC().Format(time.RFC3339),
	}
	candidate := make(map[string]agentK2Binding, len(kb.byName)+1)
	for n, b := range kb.byName {
		candidate[n] = b
	}
	candidate[name] = next
	doc := agentK2BindingsDoc{
		Version:   agentK2BindingsDocVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Bindings:  candidate,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, fmt.Errorf("K2 binding for %s NOT recorded: marshal: %w", name, err)
	}
	if err := writeFileAtomic(kb.path, raw, 0o600); err != nil {
		return false, fmt.Errorf("K2 binding for %s NOT recorded: %w", name, err)
	}
	kb.byName = candidate
	log.Printf("[k2-enroll] recorded K2 for agent %s fp=%s path=%s", name, fp[:16], kb.path)
	return true, nil
}

// Lookup returns the enrolled K2 for name. A miss is a miss: the caller must not
// infer a key from anything else, and an unreadable document answers no rather
// than a guess.
func (kb *AgentK2Bindings) Lookup(name string) (ed25519.PublicKey, bool) {
	if kb == nil {
		return nil, false
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, false
	}
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	b, ok := kb.byName[name]
	if !ok {
		return nil, false
	}
	pub, err := decodeK2Pub(b.PubB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, false
	}
	return pub, true
}

// FingerprintOf returns the stored fingerprint for name, for logs and refusals.
func (kb *AgentK2Bindings) FingerprintOf(name string) (string, bool) {
	if kb == nil {
		return "", false
	}
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	b, ok := kb.byName[strings.TrimSpace(name)]
	if !ok {
		return "", false
	}
	return b.FP, true
}

// Len reports how many agents hold an enrolled K2, for logs and for the
// acceptance run's precondition.
func (kb *AgentK2Bindings) Len() int {
	if kb == nil {
		return 0
	}
	kb.mu.RLock()
	defer kb.mu.RUnlock()
	return len(kb.byName)
}

// decodeK2Pub accepts the two spellings an operator or an agent may use: base64
// (what the JSON body carries) and hex (what a key file or a config dump shows).
// Both decode to the same 32-byte Ed25519 public key; a fingerprint is NOT
// accepted here, because a fingerprint is SHA-256 OVER the key and a pin built
// from one could never verify a signature.
func decodeK2Pub(raw string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, fmt.Errorf("empty key")
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	return nil, fmt.Errorf("%q is not a %d-byte key in base64 or hex", s, ed25519.PublicKeySize)
}

// k2Fingerprint is Identity.Fingerprint for a bare public key: SHA-256 hex.
func k2Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])
}
