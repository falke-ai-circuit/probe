package server

// P31-09 — the mint registry: which ids belong to which agent.
//
// Measured defect (the unit's own acceptance run, and P31-04 B2b):
//   grep -rn "agent_identities" --include=*.go . | grep -v vendor | wc -l  -> 0
//
// Nothing recorded that a composed id `relay/<link>/<name>` and the bare name
// `<name>` are the SAME agent. The deny decision therefore consulted exactly
// the two strings its caller happened to hold (revoke_enforcement.go
// denyDecision: bare, then composed), which leaves two live holes:
//
//   - a revocation written against one spelling could not find the other. An
//     operator who revoked the COMPOSED instance an agent was running under
//     did not deny that agent when it returned on the DIRECT transport as its
//     bare name — the bare lookup is a literal map hit and the composed entry
//     was never consulted on that path;
//   - a revocation survived only as a string. If the agent's id for the next
//     admission was minted fresh (a new channel fallback id, a new link), the
//     deny list held a spelling no arrival would ever present again.
//
// This file is the registry that makes identity a RECORD rather than an
// inference. It stores, per canonical bare name, every id the SERVER built for
// that agent (the composed `relay/<link>/<name>` spelling and the minted
// fallback `relay-<link>-ch<n>` / `a0-<hostname>`), plus the reverse index
// id -> canonical, so a revocation written against any one spelling can name
// the others.
//
// SCOPE OF THE UNION — stated because it is a deliberate narrowing, not a
// convenience. A revocation of a BARE name is identity-scoped: it denies the
// agent on every transport and every link (that is the P31-32/P31-33/P31-35
// contract, unchanged). A revocation of a COMPOSED id is INSTANCE-scoped: it
// denies that instance on that link, and it follows the agent to the DIRECT
// transport (the same principal arriving bare), but it does not deny the same
// name arriving on a different relay link. That last half is pinned by
// TestP3132_ComposedIdIsServerBuilt (b) and must keep passing: two links may
// carry two different machines that advertise the same name, and a composed id
// is link-specific. Widening the union across links would break that cell and
// would deny an innocent peer sharing a name.
//
// PERSISTENCE: DURABLE, not in-memory. The registry is written to
// <store dir>/agent_identities.json (PROBE_AGENT_IDENTITIES_DB overrides),
// mode 0600, through the repository's existing writeFileAtomic — the same rule
// and the same primitive P30-04 used for revoked_agents.json. It is loaded at
// construction (NewServer), so a composed-id revocation still covers the bare
// spelling after a bounce. An in-memory-only registry would mean revocations
// silently stop matching across a restart, and the unit that would have to
// repair that is whoever ships persistence — which is this unit.
//
// FAIL-CLOSED ON A BROKEN DOCUMENT: a file that exists and cannot be read,
// parsed or version-matched marks the registry compromised. denyDecision then
// answers DENIED for every arrival and Start/StartTLS refuse to serve. The
// property is the same one P30-04 holds for the deny-list: a document we cannot
// read must never widen access. (An unreadable identity map cannot prove that
// the arriving id is not the composed spelling of a revoked agent, so the only
// safe answer is refusal.)
//
// WRITE FAILURE IS NOT AN ADMISSION FLIP: a failed persist logs loudly and
// keeps the in-memory record, so this process still denies correctly; what it
// loses is survival across a restart, which the log line names. Refusing an
// honest registration because a bookkeeping write failed would be an
// enforcement change this unit is explicitly not allowed to make (P31-04's
// B1/B3/B4/B5 stay unapplied).

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// agentIdentitiesDocVersion is the schema version of agent_identities.json.
// Bumped only when a reader of the previous version could misread the file.
const agentIdentitiesDocVersion = 1

// maxIDsPerIdentity bounds the spellings recorded for one agent. A relayed
// nameless client mints a fresh relay-<link>-ch<n> per channel, so unbounded
// growth is reachable by churn on a server with no deny list. The cap keeps the
// newest spellings; the oldest are dropped (oldest-first), which is recorded
// here because dropping a spelling weakens the union for that spelling only.
const maxIDsPerIdentity = 32

// agentIdentitiesDoc is the on-disk document: canonical bare name -> the ids
// the server built for it. A sorted array per agent gives a stable diff when
// one id is added, the same reasoning revoked_agents.json records.
type agentIdentitiesDoc struct {
	Version   int                 `json:"version"`
	UpdatedAt string              `json:"updated_at,omitempty"`
	Agents    map[string][]string `json:"agents"`
}

// AgentIdentities is the mint registry. Zero value is not usable; construct
// with NewAgentIdentities.
type AgentIdentities struct {
	mu   sync.RWMutex
	path string
	// byBare: canonical bare name -> ids the server built for that agent
	// (composed relay spellings and minted fallbacks). The bare name itself is
	// the map key and is always considered part of the identity's space; it is
	// not repeated inside the slice.
	byBare map[string][]string
	// byID: every recorded id -> its canonical bare name. This is the reverse
	// index a revocation written against a composed/minted id is resolved
	// through.
	byID    map[string]string
	loadErr error
	writes  int
}

// NewAgentIdentities creates an empty registry with persistence disabled
// (path ""), which is the mode a Server literal in a test gets. loadFrom
// adopts a store path at construction.
func NewAgentIdentities() *AgentIdentities {
	return &AgentIdentities{
		byBare: make(map[string][]string),
		byID:   make(map[string]string),
	}
}

// agentIdentitiesPath resolves the document beside the registry actually in use
// — the same rule revokedAgentsPath applies — so "beside registry.json" is true
// in production and in a t.TempDir() test without a second path knob.
//
// An empty registry path means no store dir was configured: persistence is
// DISABLED (path "") rather than pointed at a shared temp file, because a
// shared temp identity map would be read by the next unrelated server that
// boots. PROBE_AGENT_IDENTITIES_DB overrides.
func (s *Server) agentIdentitiesPath() string {
	if p := strings.TrimSpace(os.Getenv("PROBE_AGENT_IDENTITIES_DB")); p != "" {
		return p
	}
	reg := ""
	if s.registry != nil {
		reg = s.registry.savePath
	}
	if reg == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(reg), "agent_identities.json")
}

// identityPath reports where the registry persists, for logs and for the
// acceptance run that has to name the file it corrupted. Empty means
// persistence is not configured.
func (ai *AgentIdentities) identityPath() string {
	ai.mu.RLock()
	defer ai.mu.RUnlock()
	return ai.path
}

// loadAgentIdentities reads the document at construction and hands the path to
// the registry so every later Record writes to the file it was read from.
//
// A MISSING file returns nil: first boot, no mints recorded yet. Every other
// read/parse/version failure returns an error AND marks the registry
// compromised — the caller (NewServer) retains it, Start/StartTLS refuse to
// listen, and denyDecision refuses every arrival even on a Server built
// directly.
func (s *Server) loadAgentIdentities() error {
	path := s.agentIdentitiesPath()
	if s.identities == nil {
		s.identities = NewAgentIdentities()
	}
	if path == "" {
		// Memory-only mode: say it once, at boot, so no later line in this
		// process can be read as claiming a durable identity map.
		log.Printf("[identity] mint registry in memory only: no store dir configured (revocations written against a composed id will NOT cover the bare spelling after a restart)")
		return nil
	}
	return s.identities.loadFrom(path)
}

// loadFrom adopts path, then reads it. Caller is NewServer via
// loadAgentIdentities; exported to no one.
//
// The load happens under the full write lock: a concurrent Record must not
// interleave between "the document was parsed" and "the maps were populated",
// which would let memory and disk disagree from boot.
func (ai *AgentIdentities) loadFrom(path string) error {
	ai.mu.Lock()
	defer ai.mu.Unlock()

	ai.path = path
	if ai.byBare == nil {
		ai.byBare = make(map[string][]string)
	}
	if ai.byID == nil {
		ai.byID = make(map[string]string)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			log.Printf("[identity] no mint registry at %s yet: starting with an empty one", path)
			return nil
		}
		return ai.compromiseLocked(fmt.Errorf("agent identities %s: unreadable: %w", path, err))
	}

	var doc agentIdentitiesDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ai.compromiseLocked(fmt.Errorf("agent identities %s: malformed document: %w", path, err))
	}
	if doc.Version > agentIdentitiesDocVersion {
		// A newer writer's document may carry identities this build cannot
		// read. Refusing beats loading a subset and believing it complete.
		return ai.compromiseLocked(fmt.Errorf("agent identities %s: document version %d, this build reads %d", path, doc.Version, agentIdentitiesDocVersion))
	}
	count := 0
	for bare, ids := range doc.Agents {
		bare = strings.TrimSpace(bare)
		if bare == "" {
			continue
		}
		ai.byBare[bare] = nil
		ai.byID[bare] = bare
		for _, id := range ids {
			if id == "" || id == bare {
				continue
			}
			// Rebuild through the same path a live Record takes, so the cap
			// and the reverse index have exactly one implementation.
			ai.addLocked(bare, id)
			count++
		}
	}
	log.Printf("[identity] loaded %d minted id(s) across %d agent(s) from %s", count, len(ai.byBare), path)
	return nil
}

// compromiseLocked records a load failure and returns it. The registry stays
// unusable in the only direction that matters: denyDecision answers DENIED for
// every arrival while loadErr is set, so no registration is admitted over an
// identity map that cannot prove what it holds.
func (ai *AgentIdentities) compromiseLocked(err error) error {
	ai.loadErr = err
	log.Printf("[identity] REVOKING ALL REGISTRATIONS: %v (mint registry unreadable; refusing to serve an incomplete identity map)", err)
	return err
}

// Compromised reports whether the document exists and could not be used. An
// operator surface can distinguish "no mints yet" from "I cannot tell".
func (ai *AgentIdentities) Compromised() bool {
	if ai == nil {
		return false
	}
	ai.mu.RLock()
	defer ai.mu.RUnlock()
	return ai.loadErr != nil
}

// Record notes that id is a spelling the SERVER built for the agent whose
// canonical bare name is bare, and persists the document when the mapping is
// new.
//
// This is bookkeeping on the admission path: it is called after the arrival has
// been admitted, it never refuses an admission, and a missing id here can only
// weaken a FUTURE revocation's reach (never widen access — denyDecision still
// consults the two spellings the caller passed, and a bare-name revocation
// denies by name regardless).
//
// id == bare records the identity as known without inventing a spelling; that
// is the direct-transport case (the id IS the name).
func (ai *AgentIdentities) Record(bare, id string) error {
	if ai == nil {
		return nil
	}
	bare = strings.TrimSpace(bare)
	id = strings.TrimSpace(id)
	if bare == "" || id == "" {
		return nil
	}
	ai.mu.Lock()
	defer ai.mu.Unlock()
	if ai.loadErr != nil {
		// Writing here would replace a document whose contents are unknown.
		// Refuse; the operator repairs the file, and nothing is lost in the
		// meantime because every arrival is already denied.
		return fmt.Errorf("identity %s for %s NOT recorded: mint registry unreadable (%v); repair %s and restart", id, bare, ai.loadErr, ai.path)
	}
	added := ai.addLocked(bare, id)
	if !added {
		return nil
	}
	if ai.path == "" {
		log.Printf("[identity] recorded minted id %s for agent %s (in memory only: no store dir configured)", id, bare)
		return nil
	}
	if err := ai.saveLocked(); err != nil {
		// Memory holds the record, so THIS process still gets the union right;
		// what is lost is survival across a restart. Named, not silent.
		log.Printf("[identity] minted id %s for agent %s recorded IN MEMORY ONLY: persist failed: %v (a revocation against this id will not cover the bare spelling after a restart)", id, bare, err)
		return err
	}
	ai.writes++
	log.Printf("[identity] minted id %s for agent %s recorded: path=%s", id, bare, ai.path)
	return nil
}

// addLocked inserts the id under the bare name, applies the per-identity cap,
// and updates the reverse index. Reports whether anything changed, so a
// reconnect under an already-known spelling costs no disk write.
func (ai *AgentIdentities) addLocked(bare, id string) bool {
	if ai.byBare == nil {
		ai.byBare = make(map[string][]string)
	}
	if ai.byID == nil {
		ai.byID = make(map[string]string)
	}
	if _, known := ai.byBare[bare]; !known {
		ai.byBare[bare] = nil
		ai.byID[bare] = bare
	}
	if id != bare {
		ids := ai.byBare[bare]
		for _, existing := range ids {
			if existing == id {
				return false
			}
		}
		ids = append(ids, id)
		if len(ids) > maxIDsPerIdentity {
			// Oldest-first: the ids are appended in admission order, and a
			// churning nameless client is what reaches this bound.
			dropped := ids[0]
			ids = ids[1:]
			if ai.byID[dropped] == bare {
				delete(ai.byID, dropped)
			}
			log.Printf("[identity] agent %s exceeded %d spellings: dropped oldest %s from the union", bare, maxIDsPerIdentity, dropped)
		}
		ai.byBare[bare] = ids
	}
	ai.byID[id] = bare
	return true
}

// saveLocked writes the document. Caller holds ai.mu.
func (ai *AgentIdentities) saveLocked() error {
	doc := agentIdentitiesDoc{
		Version:   agentIdentitiesDocVersion,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Agents:    make(map[string][]string, len(ai.byBare)),
	}
	for bare, ids := range ai.byBare {
		sorted := append([]string(nil), ids...)
		sort.Strings(sorted)
		doc.Agents[bare] = sorted
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	return writeFileAtomic(ai.path, raw, 0o600)
}

// BareOf resolves ANY recorded id (composed, minted fallback, or the bare name
// itself) to the canonical bare name that owns it.
//
// This is the reverse half of the union: it is what lets a revocation written
// against `relay/<link>/<name>` deny the same agent arriving bare, and what
// lets a revocation written against a minted fallback id survive the agent's
// next admission under a different mint.
func (ai *AgentIdentities) BareOf(id string) (string, bool) {
	if ai == nil || id == "" {
		return "", false
	}
	ai.mu.RLock()
	defer ai.mu.RUnlock()
	bare, ok := ai.byID[id]
	if !ok || bare == "" {
		return "", false
	}
	return bare, true
}

// IDsOf returns every recorded spelling for a canonical bare name, excluding
// the bare name itself (which the caller already holds). The slice is a copy;
// callers may retain it without the lock.
func (ai *AgentIdentities) IDsOf(bare string) []string {
	if ai == nil || bare == "" {
		return nil
	}
	ai.mu.RLock()
	defer ai.mu.RUnlock()
	ids := ai.byBare[bare]
	if len(ids) == 0 {
		return nil
	}
	return append([]string(nil), ids...)
}

// Len reports how many identities and spellings are recorded, for logs and for
// the acceptance run's precondition.
func (ai *AgentIdentities) Len() (agents, ids int) {
	ai.mu.RLock()
	defer ai.mu.RUnlock()
	for _, spellings := range ai.byBare {
		ids += len(spellings)
	}
	return len(ai.byBare), ids
}
