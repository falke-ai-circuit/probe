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
const revokedAgentsDocVersion = 1

// revokedAgentsDoc is the on-disk document: a versioned deny-list.
//
// `revoked` is a sorted ARRAY, not a map like forward_policies.json, because
// the file is a list of ids and nothing else — there is no per-id value to
// make a key worth carrying, and a sorted array gives a stable diff when one
// id is added.
type revokedAgentsDoc struct {
	Version   int      `json:"version"`
	UpdatedAt string   `json:"updated_at,omitempty"`
	Revoked   []string `json:"revoked"`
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
		return ra.compromiseLocked(fmt.Errorf("revoked agents %s: document version %d, this build reads %d", path, doc.Version, revokedAgentsDocVersion))
	}
	for _, id := range doc.Revoked {
		if id == "" {
			continue
		}
		ra.revoked[id] = true
	}
	log.Printf("[revoke] loaded %d persisted revocations from %s", len(ra.revoked), path)
	return nil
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
func (ra *RevokedAgents) revokeLocked(agentID string) error {
	if ra.revoked == nil {
		ra.revoked = make(map[string]bool)
	}
	if ra.loadErr != nil {
		// Writing here would replace a document whose contents are unknown
		// with one built from an empty set — silently erasing every
		// revocation the unreadable file still held. Refuse; the operator
		// fixes the file, and nothing is lost in the meantime because all
		// registrations are already refused.
		return fmt.Errorf("revocation %s NOT applied: deny-list document is unreadable (%v); repair %s and restart", agentID, ra.loadErr, ra.path)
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
		doc := revokedAgentsDoc{
			Version:   revokedAgentsDocVersion,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			Revoked:   candidate,
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return fmt.Errorf("revocation %s NOT applied: marshal: %w", agentID, err)
		}
		if err := writeFileAtomic(ra.path, raw, 0o600); err != nil {
			return fmt.Errorf("revocation %s NOT applied: %w", agentID, err)
		}
		ra.revoked[agentID] = true
		log.Printf("[revoke] agent %s revoked and persisted: path=%s count=%d", agentID, ra.path, len(ra.revoked))
		return nil
	}

	ra.revoked[agentID] = true
	log.Printf("[revoke] agent %s revoked (in memory only: no store dir configured)", agentID)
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
