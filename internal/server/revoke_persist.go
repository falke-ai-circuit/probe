package server

// P30-04 — a revocation survives a restart, and a broken document never
// widens access.
//
// Measured defect (v1.20.4, the same class as P28-35's forward policy):
// POST /api/v1/agents/{id}/revoke answered 200, GET /api/v1/agents/revoked
// listed the id, server_ws.go:274 refused that client — and then the process
// restarted and the set was born empty, because RevokedAgents was a bare map
// with no path, no load and no save. A deny-list that a restart can erase is
// not a deny-list; a revoked agent simply re-registered.
//
// One mechanism, deliberately (the forward_persist.go shape, not a new one):
//   - the set lives in <store dir>/revoked_agents.json beside registry.json,
//     written through writeFileAtomic (temp + fsync + rename + dir fsync) at
//     mode 0o600. This is a deny-list, not public state;
//   - it is loaded at construction. A MISSING file is not an error — a fresh
//     deployment has revoked nobody — and is the only case that starts empty
//     silently;
//   - a file that exists but cannot be read or parsed is NOT treated as "no
//     revocations". The set marks itself compromised, IsRevoked then answers
//     true for EVERY id (so no registration is admitted), Revoke refuses to
//     overwrite the unreadable document, and Start/StartTLS refuse to serve.
//     Fail closed at both layers: the property is that a parse failure can
//     never widen access, not that a particular function returns an error.
//   - the write happens BEFORE the in-memory row is added, so a revocation the
//     API reports as accepted is one a restart will read back. A failed write
//     is a named 500 and leaves the set untouched — never "revoked now, gone
//     at the next restart", which is the defect this unit removes.
//
// Persistence is DISABLED rather than faked when no store dir is configured
// (a Server literal in a test, a dev run): path resolves to "" and every log
// line from this file says "in memory only" instead of claiming a write.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// revokedAgentsDocVersion is the schema version of revoked_agents.json.
// Bumped only when a reader of the previous version could misread the file.
//
// P31-43 — 1 -> 2. A v1 document is a bare list of ids: it cannot say who
// decided, in what order, or what asserted the decision. A v2 document carries
// that per entry (revokeClaim). The bump is what protects a peer whose code
// predates the field: its `doc.Version > revokedAgentsDocVersion` guard refuses
// the file whole rather than loading the ids and believing the set complete.
const revokedAgentsDocVersion = 2

// revokeOriginUnknown is what a v1 entry is read back as. It is not a guess at
// the origin — it is the honest rendering of a document that never recorded
// one, and it is deliberately not the empty string: "" means "a claim was made
// and it named nobody" (an origin-less frame, P31-42 acceptance 2), which is a
// different statement from "this file predates provenance".
const revokeOriginUnknown = "<unknown>"

// revokedAgentsDoc is the on-disk document: a versioned deny-list with
// per-entry provenance.
//
// Membership and attribution are two arrays on purpose (P31-43):
//
//   - `revoked` is the sorted id list — unchanged shape, unchanged meaning from
//     v1. It is what a v1 reader-shaped tool (the acceptance run, an operator's
//     jq) already knows how to read, and it is written from the same in-memory
//     map, inside the same lock, as `claims`, so the two cannot disagree in a
//     file this process wrote.
//   - `claims` carries, per entry, the id, the deciding ORIGIN, a `seq` and the
//     `asserted_by` principal the apply path resolved from the arrival
//     credential. It is the record; `revoked` is its projection.
//
// On LOAD the union of the two is the deny set, never the intersection: a claim
// naming an id the projection does not list still denies that id. Denying more
// is the safe direction; dropping a revocation because a projection was stale
// would be the one failure this file exists to prevent.
type revokedAgentsDoc struct {
	Version    int               `json:"version"`
	UpdatedAt  string            `json:"updated_at,omitempty"`
	Revoked    []string          `json:"revoked"`
	Claims     []revokeClaim     `json:"claims,omitempty"`
	Tombstones []revokeTombstone `json:"tombstones,omitempty"`
}

// revokeClaim is one persisted denial, with the provenance the flat list could
// not carry.
//
// The three attribution fields do distinct jobs and are not interchangeable:
//
//   - Origin is the server that DECIDED. It is a self-declared string on the
//     peer path (the frame's claim) and this server's own id on the operator
//     path; nothing here verifies it. revokeOriginUnknown is the migration
//     default for an entry loaded from a v1 document.
//   - Seq is a PER-ORIGIN ordering key, and the tie-break a removal will read.
//     P31-46 allocates it on the path that DECIDES (a local write: the number is
//     derived from this document, written inside the same atomic write, and only
//     then put on the wire) and carries it over the wire so a receiver records
//     the number its peer allocated. A frame that carries none (a pre-P31-46
//     peer, or a sync chunk, which lists ids and not entries) lands as 0, which
//     means "not allocated", never "first decision".
//   - AssertedBy is the arrival credential's fingerprint — evidence of which
//     link presented the frame, never authority. Empty means no credential was
//     presented (an uplink arrival, or an origin-less frame on a shared token).
//
// At is when THIS process wrote the claim. For a v1-loaded entry it is empty:
// the document stamped the file, not the entry, and inventing a per-entry time
// from it would put a fabricated fact next to real ones.
type revokeClaim struct {
	AgentID    string `json:"agent_id"`
	Origin     string `json:"origin"`
	Seq        int    `json:"seq"`
	AssertedBy string `json:"asserted_by"`
	At         string `json:"at,omitempty"`
}

// revokeTombstone is the reserved removal record (P31-47), declared so the v2
// shape is settled and a later unit adds behaviour rather than a schema bump.
//
// Nothing in this unit writes one. On load a non-empty tombstones array is
// logged and ignored: ignoring a tombstone leaves the superseded add in force —
// that agent stays denied, which is the fail-closed direction. Honouring one
// without the removal machinery of P31-47 would be the fail-open direction.
type revokeTombstone struct {
	AgentID string `json:"agent_id"`
	Origin  string `json:"origin"`
	Seq     int    `json:"seq"`
	At      string `json:"at,omitempty"`
}

// revokedAgentsPath resolves the document beside the registry actually in use —
// the same rule forwardPoliciesPath applies — so "beside registry.json" is true
// in production and in a t.TempDir() test without a second path knob.
//
// An empty registry path means no store dir was configured: persistence is
// DISABLED (path "") rather than pointed at a shared temp file, because a
// shared temp deny-list would be read by the next unrelated server that boots.
// PROBE_REVOKED_AGENTS_DB overrides.
func (s *Server) revokedAgentsPath() string {
	if p := strings.TrimSpace(os.Getenv("PROBE_REVOKED_AGENTS_DB")); p != "" {
		return p
	}
	reg := ""
	if s.registry != nil {
		reg = s.registry.savePath
	}
	if reg == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(reg), "revoked_agents.json")
}

// loadRevokedAgents reads the document at construction and hands the path to
// the set so every later Revoke writes to the file it was read from.
//
// A missing file returns nil: first boot, nobody revoked, empty set, and the
// log says so without calling it an error. Every other read/parse/version
// failure returns an error AND marks the set compromised — the caller
// (NewServer) retains it, Start/StartTLS refuse to listen, and even a Server
// built directly refuses every registration through IsRevoked.
func (s *Server) loadRevokedAgents() error {
	path := s.revokedAgentsPath()
	if s.revokedAgents == nil {
		s.revokedAgents = NewRevokedAgents()
	}
	if path == "" {
		// Memory-only mode: say it once, at boot, so no later line in this
		// process can be read as claiming a durable revocation.
		log.Printf("[revoke] revocation state in memory only: no store dir configured (revocations will NOT survive a restart)")
		return nil
	}
	return s.revokedAgents.loadFrom(path)
}

// loadFrom adopts path, then reads it. Caller is NewServer via
// loadRevokedAgents; exported to no one.
//
// The load happens under the full write lock: a concurrent Revoke must not
// interleave between "the document was parsed" and "the map was populated",
// which would let the in-memory set and the on-disk set disagree from boot.
func (ra *RevokedAgents) loadFrom(path string) error {
	ra.mu.Lock()
	defer ra.mu.Unlock()

	ra.path = path
	if ra.revoked == nil {
		ra.revoked = make(map[string]bool)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// First boot. Not an error, and not a compromise: there is
			// nothing to have lost.
			log.Printf("[revoke] no revocation document at %s yet: starting with an empty deny-list", path)
			return nil
		}
		return ra.compromiseLocked(fmt.Errorf("revoked agents %s: unreadable: %w", path, err))
	}

	var doc revokedAgentsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ra.compromiseLocked(fmt.Errorf("revoked agents %s: malformed document: %w", path, err))
	}
	if doc.Version > revokedAgentsDocVersion {
		// A newer writer's document may carry revocations this build cannot
		// name. Refusing beats loading a subset and believing it complete.
		//
		// P31-43 keeps this branch EXACTLY as it was: it is the one-way door
		// that makes the v2 schema safe to write. A v2 build reading a v3 file
		// takes it, and so does a v1 build reading the v2 file this unit now
		// writes.
		return ra.compromiseLocked(fmt.Errorf("revoked agents %s: document version %d, this build reads %d", path, doc.Version, revokedAgentsDocVersion))
	}

	// P31-43 — MIGRATION, NOT REFUSAL. A version-1 document has no claims, no
	// origin and no seq; every deployment upgraded from v1 has one. Refusing it
	// would not be fail-closed, it would be a broken upgrade, so each such id
	// loads with the honest default: origin <unknown>, seq 0, no asserting
	// principal, no per-entry time. `doc.Version <= 1` and "a v2 file whose
	// claims happened not to cover an id" are read the same way, because the
	// absent claim says the same thing in both: this file never recorded one.
	//
	// Claims are read FIRST so an entry that carries provenance is never
	// overwritten by the projection that lists its id.
	ra.docVersion = doc.Version
	for _, c := range doc.Claims {
		id := strings.TrimSpace(c.AgentID)
		if id == "" {
			continue
		}
		c.AgentID = id
		ra.revoked[id] = true
		ra.provenance[id] = c
	}
	for _, id := range doc.Revoked {
		if id == "" {
			continue
		}
		ra.revoked[id] = true
	}
	// The union, and every id without a claim gets the migration default. The
	// deny set is the UNION of `revoked` and `claims`, never the intersection:
	// a claim whose id the projection dropped still denies.
	for id := range ra.revoked {
		if _, ok := ra.provenance[id]; !ok {
			ra.provenance[id] = revokeClaim{AgentID: id, Origin: revokeOriginUnknown}
		}
	}
	if len(doc.Tombstones) > 0 {
		// P31-47 owns removal. Until it lands a tombstone is IGNORED, which
		// leaves the add it supersedes in force — the agent stays denied. That
		// is the safe direction; honouring one without the removal machinery
		// would be the one direction this file must never take.
		log.Printf("[revoke] document %s carries %d tombstone(s); removal (P31-47) is not built here — the superseded entries stay in force", path, len(doc.Tombstones))
	}
	log.Printf("[revoke] loaded %d persisted revocations from %s (document version %d)", len(ra.revoked), path, doc.Version)
	return nil
}

// seqDecision says where the seq of a claim comes from. The two paths are not
// interchangeable and the difference is the whole of P31-46:
//
//	seqAllocate — this process DECIDED. The number is derived here, from the
//	              document's own per-origin maxima, and is written in the same
//	              atomic write that records the claim. It is on disk before
//	              anything is marshalled onto a wire.
//	seqCarried  — the decision ARRIVED from a peer. This process records the
//	              number the frame claimed, and allocates nothing: a receiver
//	              that invented its own number would hold a counter unrelated to
//	              the decider's, which is worse than the honest 0 a pre-P31-46
//	              frame carries.
type seqDecision int

const (
	seqAllocate seqDecision = iota
	seqCarried
)

// allocateSeqLocked returns the next seq for one origin: the highest seq already
// recorded for THAT origin, plus one. Caller holds ra.mu.
//
// Per origin, not global: the scan filters on c.Origin, so a claim recorded
// under another server's origin cannot advance this origin's counter. Two
// origins in one document each start at 1.
//
// Durable by construction, not by a second write: the only thing this reads is
// ra.provenance, and an entry reaches that map strictly AFTER its document write
// succeeded (revokeLocked adopts in memory last). So max(provenance) is
// max(document), and a process that restarts re-derives the counter from the
// claims it loads — there is no separate counter file to fall out of sync with
// the record it counts.
//
// A failed write does not consume a number: the map is untouched, so the next
// attempt allocates the same value. That is correct — nothing was sent for the
// failed attempt, so no frame ever carried it.
func (ra *RevokedAgents) allocateSeqLocked(origin string) int {
	max := 0
	for _, c := range ra.provenance {
		if c.Origin == origin && c.Seq > max {
			max = c.Seq
		}
	}
	return max + 1
}

// compromiseLocked records a load failure and returns it. The set stays
// unusable in the only direction that matters: IsRevoked answers true for
// everything while loadErr is set, so the WS refusal at server_ws.go:274
// rejects every arrival — the deny-list is no longer trusted to be complete,
// so no registration is admitted.
func (ra *RevokedAgents) compromiseLocked(err error) error {
	ra.loadErr = err
	log.Printf("[revoke] REVOKING ALL REGISTRATIONS: %v (deny-list state is unreadable; refusing to serve an incomplete one)", err)
	return err
}

// revokeLocked is the whole read-modify-write under ra.mu: build the candidate
// id set, publish it atomically, and only then adopt it in memory. writeFileAtomic
// holds no lock, so the caller serialises — which is why this is the *Locked form.
//
// A write failure returns the error and leaves the in-memory set untouched: the
// operator is told the revocation did not take, rather than being told it did
// and finding the agent back after the next restart.
//
// P31-43: the document now carries a claim per entry, so the persisted file says
// WHO decided (origin) and WHAT asserted it (assertedBy) instead of only that
// the id is denied. `revoked` is still written, from the same map in the same
// lock, because it is the projection every existing reader knows.
//
// P31-46 — WHERE THE SEQ COMES FROM, and why it is here. A claim decided by THIS
// process (seqAllocate) gets a number derived from the document's per-origin
// maxima. The allocation happens INSIDE this function, before json.Marshal of
// the document, and the number is durable the moment writeFileAtomic returns
// because the very bytes that were fsynced contain it. propagateRevoke marshals
// the frame only AFTER this call returns nil, so the ordering the unit exists
// for holds by construction: the claim cannot be on the wire before it is on
// disk. A crash in that window leaves a claim with a seq and no frame ever sent
// — a gap in the numbering, which is harmless for a tie-break and the only
// direction this ordering can fail in.
//
// A claim that ARRIVED from a peer (seqCarried) is not allocated here at all:
// see applyPeerRevocation, which passes the number the frame carried.
func (ra *RevokedAgents) revokeLocked(agentID, origin, assertedBy string, seq seqDecision, carriedSeq int) error {
	if ra.revoked == nil {
		ra.revoked = make(map[string]bool)
	}
	if ra.provenance == nil {
		ra.provenance = make(map[string]revokeClaim)
	}
	if ra.loadErr != nil {
		// Writing here would replace a document whose contents are unknown
		// with one built from an empty set — silently erasing every
		// revocation the unreadable file still held. Refuse; the operator
		// fixes the file, and nothing is lost in the meantime because all
		// registrations are already refused.
		return fmt.Errorf("revocation %s NOT applied: deny-list document is unreadable (%v); repair %s and restart", agentID, ra.loadErr, ra.path)
	}

	// The claim for this id. An id already in the set keeps the provenance it
	// was first recorded with: a second apply of the same id is a no-op on the
	// deny set, and re-stamping it would let a later, weaker claim (an
	// origin-less sync) overwrite a real one.
	//
	// P31-46: the seq is allocated only in the branch that CREATES a claim, and
	// only for seqAllocate. Re-using an existing claim above is what keeps a
	// duplicate frame from burning a number — the same reason the number is
	// allocated inside this lock and not at the call site.
	claim, haveClaim := ra.provenance[agentID]
	if !ra.revoked[agentID] || !haveClaim {
		decided := strings.TrimSpace(origin)
		if decided == "" {
			// Normalised BEFORE allocation so an origin-less decision counts
			// against the one counter it is recorded under, not a second one
			// keyed on "" that no reader would ever join.
			decided = revokeOriginUnknown
		}
		seqNo := carriedSeq
		if seq == seqAllocate {
			seqNo = ra.allocateSeqLocked(decided)
		}
		claim = revokeClaim{
			AgentID:    agentID,
			Origin:     decided,
			Seq:        seqNo,
			AssertedBy: assertedBy,
			At:         time.Now().UTC().Format(time.RFC3339),
		}
	}
	if strings.TrimSpace(claim.Origin) == "" {
		claim.Origin = revokeOriginUnknown
	}

	if ra.path != "" {
		// Candidate = current + this id. Built as a sorted slice so the
		// document diff shows exactly the one line that changed.
		candidate := make([]string, 0, len(ra.revoked)+1)
		for id := range ra.revoked {
			candidate = append(candidate, id)
		}
		if !ra.revoked[agentID] {
			candidate = append(candidate, agentID)
		}
		sort.Strings(candidate)

		// Every id in the projection gets a claim in the file, sorted with it,
		// so `revoked` and `claims` name the same set and a reader never has to
		// reconcile a claim against a list that forgot it.
		claims := make([]revokeClaim, 0, len(candidate))
		for _, id := range candidate {
			if c, ok := ra.provenance[id]; ok {
				if id == agentID {
					c = claim
				}
				claims = append(claims, c)
				continue
			}
			if id == agentID {
				claims = append(claims, claim)
				continue
			}
			// An id with no recorded provenance: it came from a v1 document or
			// a code path that predates claims. Write the honest default rather
			// than dropping it from the record.
			claims = append(claims, revokeClaim{AgentID: id, Origin: revokeOriginUnknown})
		}

		doc := revokedAgentsDoc{
			Version:   revokedAgentsDocVersion,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			Revoked:   candidate,
			Claims:    claims,
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return fmt.Errorf("revocation %s NOT applied: marshal: %w", agentID, err)
		}
		if err := writeFileAtomic(ra.path, raw, 0o600); err != nil {
			return fmt.Errorf("revocation %s NOT applied: %w", agentID, err)
		}
		ra.revoked[agentID] = true
		ra.provenance[agentID] = claim
		log.Printf("[revoke] agent %s revoked and persisted: path=%s count=%d origin=%q asserted_by=%q",
			agentID, ra.path, len(ra.revoked), claim.Origin, claim.AssertedBy)
		return nil
	}

	ra.revoked[agentID] = true
	ra.provenance[agentID] = claim
	log.Printf("[revoke] agent %s revoked (in memory only: no store dir configured) origin=%q asserted_by=%q",
		agentID, claim.Origin, claim.AssertedBy)
	return nil
}

// RevokedAgentsPath reports where revocations are persisted, for logs and for
// the acceptance run that has to name the file it corrupted. Empty means
// persistence is not configured.
func (s *Server) RevokedAgentsPath() string { return s.revokedAgentsPath() }

// RevocationCompromised reports whether the deny-list document exists and could
// not be read. Exported so an operator surface (and the acceptance run) can
// distinguish "nothing is revoked" from "I cannot tell what is revoked".
func (s *Server) RevocationCompromised() bool {
	if s.revokedAgents == nil {
		return false
	}
	s.revokedAgents.mu.RLock()
	defer s.revokedAgents.mu.RUnlock()
	return s.revokedAgents.loadErr != nil
}
