package server

// P21-07 — relay identity: fingerprints, never secrets.
//
// Three properties, each one testable, and each one was missing at 708f812:
//
//  1. A relay's credential has a per-node identity whose fingerprint
//     (sha256[:8], the token_fp convention P21-02 fixed) is the ONLY form
//     that is persisted or returned. The credential itself lives in memory
//     (and in the relay process) and nowhere else. That includes the JSON
//     file this file writes, every API response body, and every log line.
//
//  2. Rotation is an operator action on ONE node: a new credential is minted,
//     pushed down that relay's own socket, and only that relay's session is
//     torn down. It reconnects, re-registers its channels, and the agents
//     behind it re-form on the same sockets. Other relays' sessions are never
//     touched — they keep their session object and their channels.
//
//  3. The allowlist stops being an interface with no implementation. The
//     policy for an unset list is stated once, here, and is not a silent pass:
//       - flag OMITTED        → allow-all (a standalone server has no peers to
//                              police; refusing everything would break every
//                              deployment that never asked for an allowlist);
//       - flag GIVEN, empty   → deny-all (the operator asked for an allowlist
//                              and named nobody: the honest reading is
//                              "admit nobody", never "admit everyone");
//       - flag GIVEN, entries → admit exactly those ids/fingerprints.
//
// Everything in this file is loopback-testable. No host claim is made.

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Credential scopes. "shared" is the honest label for the pre-P21-07 world:
// every relay presents the one server token, so every peer's token_fp is
// byte-identical (P21-02 D2). "per-node" means the fingerprint names exactly
// one relay and the credential was minted for it.
const (
	CredentialScopeShared  = "shared"
	CredentialScopePerNode = "per-node"
)

// RefusalCredential is the code for a relay whose presented credential does
// not match the identity bound to its id. Distinct from FORWARD_ALLOWLIST_DENIED:
// "you are not on the list" and "your credential is wrong" are different
// operator actions.
const RefusalCredential = "RELAY_CREDENTIAL_DENIED"

// Allowlist policies, as reported by the API and the startup log.
const (
	RelayAllowlistAllowAll = "allow-all"
	RelayAllowlistListed   = "list"
	RelayAllowlistDenyAll  = "deny-all"
)

// errRelayNotConnected is returned when a rotation names a relay with no live
// session. Rotation is a per-connection act: there is nothing to push a new
// credential down without a socket.
var errRelayNotConnected = errors.New("relay is not connected")

// tokenFingerprint is the token_fp convention: sha256 over the credential,
// hex, first 8 characters. Eight hex chars (32 bits) is a CORRELATION handle,
// not a brute-force barrier — it exists to compare and display identities, and
// that is all it is used for.
func tokenFingerprint(secret string) string {
	if secret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])[:8]
}

// RelayIdentity is the persisted/returned record of one relay. It carries no
// credential field by construction: there is nothing to leak.
type RelayIdentity struct {
	ID                  string `json:"id"`
	TokenFP             string `json:"token_fp"`
	PreviousTokenFP     string `json:"previous_token_fp,omitempty"`
	TokenFPScope        string `json:"token_fp_scope"`
	TokenFPVerified     bool   `json:"token_fp_verified"`
	RelayFingerprint    string `json:"relay_fingerprint,omitempty"`
	CredentialRotations int    `json:"credential_rotations"`
	IssuedAt            string `json:"issued_at"`
	RotatedAt           string `json:"rotated_at,omitempty"`

	// Live fields, filled by the API handler, never persisted.
	Connected bool   `json:"connected"`
	Links     int    `json:"links"`
	Since     string `json:"connected_at,omitempty"`
}

// relayIdentityDoc is the on-disk shape. Only RelayIdentity records, i.e.
// fingerprints. A credential field must never be added here.
type relayIdentityDoc struct {
	Relays []RelayIdentity `json:"relays"`
}

// RelayRotationResult is what the rotate endpoint answers with: the new
// fingerprint, and what changed. The credential is deliberately absent.
type RelayRotationResult struct {
	RelayID         string `json:"id"`
	TokenFP         string `json:"token_fp"`
	PreviousTokenFP string `json:"previous_token_fp,omitempty"`
	Rotations       int    `json:"credential_rotations"`
	LinksDropped    int    `json:"links_dropped"`
	Delivered       bool   `json:"credential_delivered"`
}

// SetRelayIdentityPath installs persistent relay-identity storage. The file
// holds fingerprints only. Must be called before Start.
func (s *Server) SetRelayIdentityPath(path string) error {
	if path == "" {
		return nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("relay identity dir: %w", err)
		}
	}
	doc := relayIdentityDoc{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("parse relay identities: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read relay identities: %w", err)
	}
	s.relayIdentityMu.Lock()
	defer s.relayIdentityMu.Unlock()
	s.relayIdentityPath = path
	for _, rec := range doc.Relays {
		cp := rec
		s.relayIdentities[cp.ID] = &cp
		// The credential itself is never on disk, so it cannot be restored.
		// A per-node identity therefore comes back unverified and re-binds on
		// the relay's next registration (bindRelayIdentity says so and relabels
		// the scope). This is the documented cost of never persisting secrets.
	}
	return nil
}

// persistRelayIdentitiesLocked writes fingerprints atomically (tmp + rename,
// 0600). Caller holds relayIdentityMu. No credential ever reaches this marshal:
// the type has no field for one.
func (s *Server) persistRelayIdentitiesLocked() {
	if s.relayIdentityPath == "" {
		return
	}
	recs := make([]RelayIdentity, 0, len(s.relayIdentities))
	for _, rec := range s.relayIdentities {
		cp := *rec
		// Live fields are not history.
		cp.Connected = false
		cp.Links = 0
		cp.Since = ""
		recs = append(recs, cp)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })
	data, err := json.MarshalIndent(relayIdentityDoc{Relays: recs}, "", "  ")
	if err != nil {
		log.Printf("[relay-identity] marshal: %v", err)
		return
	}
	tmp := s.relayIdentityPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		log.Printf("[relay-identity] write %s: %v", tmp, err)
		return
	}
	if err := os.Rename(tmp, s.relayIdentityPath); err != nil {
		log.Printf("[relay-identity] rename %s: %v", tmp, err)
	}
}

// bindRelayIdentity binds a presented credential to a relay id and returns the
// record (fingerprint only). It is the admission check for relay registration:
//   - first sight of an id: adopt. A relay presenting the shared server token
//     is recorded with scope "shared" and verified=false, because the
//     fingerprint identifies the fleet, not the node (P21-02 D2).
//   - known id with a live in-memory credential: the presented value must match
//     the current or the previous (rotation grace) credential, else the
//     registration is refused with RefusalCredential.
//   - known per-node id whose credential is not in memory (server restarted):
//     re-bind the presented value once, verified=false, scope stays per-node.
//     The alternative — locking the relay out until an operator rotates a node
//     with no session — is worse and would be a deployment outage.
func (s *Server) bindRelayIdentity(relayID, presented, relayFP string) (RelayIdentity, error) {
	s.relayIdentityMu.Lock()
	defer s.relayIdentityMu.Unlock()

	now := time.Now().UTC().Format(time.RFC3339)
	if s.relayIdentities == nil {
		s.relayIdentities = make(map[string]*RelayIdentity)
	}
	if s.relaySecrets == nil {
		s.relaySecrets = make(map[string][]string)
	}

	rec := s.relayIdentities[relayID]
	if rec == nil {
		// Adopt. An empty presented credential means a pre-P21-07 relay that
		// never sent one; bind it to the shared token rather than to nothing,
		// so the record still names the credential actually in force.
		//
		// P31-120F (F1): ONE CLASSIFIER, BOTH TRANSPORTS. This branch used to
		// recognise ONLY s.token and write per-node for every other value,
		// while the direct transport's classifier called a rollover extra
		// (s.tokens, written by SetExtraTokens — the documented rollover path)
		// fleet-shared. Measured at acb01e7: a direct agent on an extra counted
		// 1 and a relayed agent on the SAME extra counted 0, in the very window
		// the P31-15 gate is read in. The class now comes from
		// classifyPresentedCredential, so one presented value cannot be two
		// classes. The presented value itself is kept as the record's secret
		// (as the restart branch already does): the fingerprint of a shared
		// value names the fleet, and normalising it away would refuse the node
		// on its next reconnect.
		secret := presented
		shared := secret == "" || s.classifyPresentedCredential(secret) == CredScopeFleetShared
		if secret == "" {
			secret = s.token
		}
		scope := CredentialScopePerNode
		verified := presented != ""
		if shared {
			scope = CredentialScopeShared
			verified = false
		}
		// A credential already bound to a different relay may not be adopted
		// by a new id: that would let one node claim another's identity on
		// first sight. Refuse rather than bind the same secret twice. A
		// FLEET-SHARED value is exempt by definition — the whole fleet holds
		// it, so two relays presenting the same extra is the rollover working,
		// not one node claiming another's identity.
		for otherID, list := range s.relaySecrets {
			if otherID == relayID {
				continue
			}
			for _, known := range list {
				if subtle.ConstantTimeCompare([]byte(known), []byte(secret)) == 1 && !shared {
					return RelayIdentity{}, &ForwardRefusalError{
						Code:    RefusalCredential,
						AgentID: relayID,
						Reason:  fmt.Sprintf("credential presented for relay %s is already bound to %s", relayID, otherID),
					}
				}
			}
		}
		rec = &RelayIdentity{
			ID:               relayID,
			TokenFP:          tokenFingerprint(secret),
			TokenFPScope:     scope,
			TokenFPVerified:  verified,
			RelayFingerprint: relayFP,
			IssuedAt:         now,
		}
		s.relayIdentities[relayID] = rec
		s.relaySecrets[relayID] = []string{secret}
		s.persistRelayIdentitiesLocked()
		log.Printf("[relay-identity] adopted relay %s (token_fp=%s scope=%s)", relayID, rec.TokenFP, rec.TokenFPScope)
		return *rec, nil
	}

	known := s.relaySecrets[relayID]
	if len(known) == 0 {
		// RESTART: fingerprints survived, credentials did not.
		//
		// P31-54: a PER-NODE record is VERIFIED against the fingerprint it was
		// issued, never re-bound to whatever the node now presents. The
		// fingerprint is a one-way handle, so a restart can reach the same
		// verdict the live path reaches: the node's own credential is admitted
		// (verified=true, scope per-node, fingerprint unchanged) and any other
		// credential — the shared fleet token included — is refused with
		// RELAY_CREDENTIAL_DENIED. Before this, a per-node record silently
		// adopted the presented fleet token and kept reading scope=per-node, so
		// every peer's asserted_by collapsed onto the fleet fingerprint on every
		// bounce (P31-53 measured exactly that).
		//
		// Nothing is written on the refusal: the record keeps the fingerprint
		// the operator minted, so the refusal is repeatable and the operator
		// can tell which credential the node is supposed to hold.
		candidate := presented
		if candidate == "" {
			candidate = s.token
		}
		if rec.TokenFPScope == CredentialScopePerNode {
			fp := tokenFingerprint(candidate)
			matchesCurrent := rec.TokenFP != "" && fp == rec.TokenFP
			// P31-110F: the rotation grace is for a node that has not yet taken
			// the new credential — never for the SHARED fleet token, which is
			// exactly what rotation retires on this node. A record written before
			// the rotate-time fix can still carry the fleet fingerprint as its
			// previous_token_fp (an adopt-under-the-fleet-token that was rotated);
			// without this line such a record would re-admit the fleet token here
			// after a restart, so the guarantee would hold only for records
			// minted after the fix and not for the fleet already on disk.
			matchesPrevious := rec.PreviousTokenFP != "" && fp == rec.PreviousTokenFP && fp != tokenFingerprint(s.token)
			if !matchesCurrent && !matchesPrevious {
				return RelayIdentity{}, &ForwardRefusalError{
					Code:    RefusalCredential,
					AgentID: relayID,
					Reason:  fmt.Sprintf("relay %s has a per-node identity and the presented credential is not the one bound to it (token_fp mismatch after restart)", relayID),
				}
			}
			// The presented value IS this node's own credential, so restoring it
			// in memory is what carries the per-node principal across the
			// process boundary. A rotation grace match (previous fp) admits the
			// node without rolling the record's fingerprint backwards.
			//
			// P31-110F (expiry): the grace is for a node that has not reconnected
			// yet. Once the node presents the CURRENT credential it has plainly
			// taken the rotation, so the grace is spent and is cleared here — the
			// record then names exactly one credential. This closes the "a node
			// that never returns leaves an open door indefinitely" half without a
			// schema change or a clock: no new field, no wall-time window, and the
			// fact that triggers it is the node's own proof of possession.
			if matchesCurrent && rec.PreviousTokenFP != "" {
				log.Printf("[relay-identity] rotation grace spent for relay %s (previous=%s cleared after the current credential reconnected)", relayID, rec.PreviousTokenFP)
				rec.PreviousTokenFP = ""
			}
			s.relaySecrets[relayID] = []string{candidate}
			rec.TokenFPVerified = true
			if relayFP != "" {
				rec.RelayFingerprint = relayFP
			}
			s.persistRelayIdentitiesLocked()
			log.Printf("[relay-identity] re-verified relay %s after restart (token_fp=%s scope=%s verified=true)", relayID, rec.TokenFP, rec.TokenFPScope)
			return *rec, nil
		}
		// Shared scope: unchanged. The record names the fleet, the presented
		// fleet token is the credential actually in force, and verified stays
		// false because the value identifies the fleet rather than the node.
		s.relaySecrets[relayID] = []string{candidate}
		rec.TokenFP = tokenFingerprint(candidate)
		rec.TokenFPVerified = false
		if relayFP != "" {
			rec.RelayFingerprint = relayFP
		}
		s.persistRelayIdentitiesLocked()
		log.Printf("[relay-identity] re-bound relay %s after restart (token_fp=%s verified=false)", relayID, rec.TokenFP)
		return *rec, nil
	}

	if presented == "" {
		// A relay with a bound per-node identity must present it. Allow the
		// empty case only for a shared-scope record (legacy relay).
		if rec.TokenFPScope == CredentialScopeShared {
			return *rec, nil
		}
		return RelayIdentity{}, &ForwardRefusalError{
			Code:    RefusalCredential,
			AgentID: relayID,
			Reason:  fmt.Sprintf("relay %s presented no credential but has a bound per-node identity", relayID),
		}
	}
	// P31-118: WHICH verdict the presented value earns, computed before the
	// list walk so the admission below states its evidence instead of relying
	// on where a value happens to sit in `known`.
	//
	// `known` is NOT ordered by construction: the restart branch writes exactly
	// one entry — whichever credential the node reconnected with — so "known[0]
	// is the current credential" is false in the state this unit is about.
	presentedFP := tokenFingerprint(presented)
	presentedIsCurrent := rec.TokenFP != "" && subtle.ConstantTimeCompare([]byte(presentedFP), []byte(rec.TokenFP)) == 1

	matched := false
	for _, sec := range known {
		if subtle.ConstantTimeCompare([]byte(sec), []byte(presented)) == 1 {
			matched = true
			break
		}
	}
	// P31-118: admission by FINGERPRINT against the record, not only by the
	// in-memory list. This is the restart branch's own verdict reached on the
	// live path: the record's current fingerprint says which credential is in
	// force, and a value that hashes to it IS that credential — the same
	// one-way test the restart branch makes against the same field, because no
	// plaintext of it survives a process boundary either way.
	//
	// THE DEFECT THIS CLOSES (P31-110F gate finding A2; pre-existing at
	// 47b6a38): the node rotates, misses the push, and the server restarts. It
	// reconnects on its PREVIOUS credential, the restart branch admits it (the
	// grace) and narrows the list to exactly that value — after which the live
	// loop admitted the pre-rotation credential and REFUSED the current one,
	// i.e. the node was locked out of the credential the operator had just
	// minted until one more bounce emptied the list. A lost push plus a bounce
	// was an outage that read as a credential failure.
	//
	// THE SHAPE REJECTED, and why: re-pushing the current credential on a grace
	// reconnect. The plaintext of rec.TokenFP does not exist in this process —
	// only its fingerprint is persisted, by design — so the only way to "send
	// the current credential again" is to MINT a new one, which invalidates a
	// credential the operator may be holding and turns a reconnect into an
	// unannounced re-key. Comparing the fingerprint admits exactly the
	// credential the record already names and mints nothing.
	//
	// THE BANK IS UNCHANGED AND STAYS ONE FINGERPRINT WIDE. Admission still
	// requires the presented value to hash to THIS id's own record — the loop
	// grants no relay id either way, and a cross-id credential is refused in
	// both. The fleet token is EXCLUDED explicitly, because rotation retires it
	// as a principal on that node (P31-110F): a record that was adopted under
	// the fleet token and then rotated has a per-node current fingerprint, and
	// its grace value is empty, so this branch can never re-open the fleet door
	// that TestP3110F_RotationRetiresFleetToken closed.
	admitByRecord := !matched &&
		presentedIsCurrent &&
		rec.TokenFPScope == CredentialScopePerNode &&
		subtle.ConstantTimeCompare([]byte(rec.TokenFP), []byte(tokenFingerprint(s.token))) != 1

	if !matched && !admitByRecord {
		return RelayIdentity{}, &ForwardRefusalError{
			Code:    RefusalCredential,
			AgentID: relayID,
			Reason:  fmt.Sprintf("credential presented for relay %s does not match its bound identity (token_fp mismatch)", relayID),
		}
	}

	rec.TokenFPVerified = true
	// P31-110F (expiry), the same rule as the restart branch above: a
	// reconnect with the CURRENT credential proves the node took the
	// rotation, so the grace is spent. Before this, every successful
	// rotation left an accepted previous credential in the list until a
	// later rotation overwrote it — an open door on a node that never
	// came back. Applied only when the presented value IS the current
	// one; a grace reconnect leaves the grace intact for its own reuse.
	if presentedIsCurrent && rec.PreviousTokenFP != "" {
		log.Printf("[relay-identity] rotation grace spent for relay %s (previous=%s cleared after the current credential reconnected)", relayID, rec.PreviousTokenFP)
		rec.PreviousTokenFP = ""
		s.relaySecrets[relayID] = []string{presented}
	} else if admitByRecord {
		// The list held the PREVIOUS credential — that is why the walk above
		// missed — so it is replaced by the one the record names and the node
		// just proved it holds. Nothing is added to the record and no
		// fingerprint moves: the grace, if any, is still on it.
		log.Printf("[relay-identity] relay %s admitted on the record's current credential after a grace reconnect (list held a different credential)", relayID)
		s.relaySecrets[relayID] = []string{presented}
	}
	if relayFP != "" {
		rec.RelayFingerprint = relayFP
	}
	s.persistRelayIdentitiesLocked()
	return *rec, nil
}

// rotateRelayCredential mints a new credential for one relay and records the
// new fingerprint. The credential is returned to the caller so it can be
// pushed down that relay's own socket — it is never returned to an HTTP
// client, never logged, and never persisted. The previous credential stays
// accepted until the next rotation (grace) so a failed push does not lock the
// node out.
func (s *Server) rotateRelayCredential(relayID string) (RelayIdentity, string, error) {
	s.relayIdentityMu.Lock()
	defer s.relayIdentityMu.Unlock()

	rec := s.relayIdentities[relayID]
	if rec == nil {
		// No record yet: the relay is connected but never registered? Refuse
		// rather than invent an identity the operator did not name.
		return RelayIdentity{}, "", fmt.Errorf("no identity for relay %s", relayID)
	}
	secret := generateToken()
	// P31-110F: the SHARED fleet token is never a per-node credential.
	//
	// A relay's first sight is an ADOPT, and a relay presenting the fleet token
	// (or nothing) is adopted with secret = s.token, scope shared. Rotating such
	// a node used to record `prev = tokenFingerprint(s.token)` — the FLEET
	// fingerprint — as the rotation grace, and leave the fleet token itself in
	// the accepted list. Both branches then admitted any holder of the fleet
	// credential as this node, forever: PreviousTokenFP was never cleared, and
	// the live loop compares the list. Rotation's whole point is that the old
	// credential stops being a principal on THIS node, so a pre-rotation secret
	// equal to the fleet token is retired here — no grace value, no list entry.
	// The grace keeps its meaning for the case it is for: a node whose previous
	// credential was its OWN per-node one.
	previous := s.relaySecrets[relayID]
	prev := ""
	if len(previous) > 0 && subtle.ConstantTimeCompare([]byte(previous[0]), []byte(s.token)) != 1 {
		prev = tokenFingerprint(previous[0])
	}
	kept := make([]string, 0, len(previous)+1)
	kept = append(kept, secret)
	for _, old := range previous {
		if old == "" || subtle.ConstantTimeCompare([]byte(old), []byte(s.token)) == 1 {
			continue
		}
		kept = append(kept, old)
	}
	s.relaySecrets[relayID] = kept
	rec.PreviousTokenFP = prev
	rec.TokenFP = tokenFingerprint(secret)
	rec.TokenFPScope = CredentialScopePerNode
	rec.TokenFPVerified = true
	rec.CredentialRotations++
	rec.RotatedAt = time.Now().UTC().Format(time.RFC3339)
	s.persistRelayIdentitiesLocked()
	log.Printf("[relay-identity] rotated relay %s (token_fp=%s previous=%s rotations=%d)", relayID, rec.TokenFP, rec.PreviousTokenFP, rec.CredentialRotations)
	return *rec, secret, nil
}

// isValidRelayCredential reports whether a presented value is any relay's
// bound credential. It exists so a rotated per-node credential can complete
// the /ws upgrade: the shared token check alone would reject it.
func (s *Server) isValidRelayCredential(secret string) bool {
	if secret == "" {
		return false
	}
	s.relayIdentityMu.Lock()
	defer s.relayIdentityMu.Unlock()
	for _, list := range s.relaySecrets {
		for _, known := range list {
			if subtle.ConstantTimeCompare([]byte(known), []byte(secret)) == 1 {
				return true
			}
		}
	}
	return false
}

// isPersistedPerNodeCredential reports whether a presented value is the
// credential a PERSISTED per-node record was issued, judged by fingerprint.
// It is the restart half of isValidRelayCredential: after a restart the
// credential list is empty and only fingerprints survive, so a node
// reconnecting with the per-node credential the operator minted it would be
// refused at the /ws gate — before bindRelayIdentity could verify it against
// the very fingerprint that survives (P31-54).
//
// Admission is exactly one fingerprint wide: the presented value must hash to
// a per-node record's current or previous token_fp. It grants no relay id —
// bindRelayIdentity still refuses a registration whose presented credential
// does not hash to THAT id's record — and it writes nothing: the map is read
// under relayIdentityMu and no secret is ever stored.
func (s *Server) isPersistedPerNodeCredential(secret string) bool {
	if secret == "" {
		return false
	}
	fp := tokenFingerprint(secret)
	s.relayIdentityMu.Lock()
	defer s.relayIdentityMu.Unlock()
	for _, rec := range s.relayIdentities {
		if rec.TokenFPScope != CredentialScopePerNode {
			continue
		}
		if rec.TokenFP != "" && subtle.ConstantTimeCompare([]byte(rec.TokenFP), []byte(fp)) == 1 {
			return true
		}
		if rec.PreviousTokenFP != "" && subtle.ConstantTimeCompare([]byte(rec.PreviousTokenFP), []byte(fp)) == 1 {
			return true
		}
	}
	return false
}

// listRelayIdentities returns the identity records with live session fields
// filled, sorted by id. Fingerprints only.
func (s *Server) listRelayIdentities() []RelayIdentity {
	s.relayIdentityMu.Lock()
	out := make([]RelayIdentity, 0, len(s.relayIdentities))
	for _, rec := range s.relayIdentities {
		out = append(out, *rec)
	}
	s.relayIdentityMu.Unlock()

	s.relayMu.RLock()
	for i := range out {
		if sess, ok := s.relays[out[i].ID]; ok {
			// P15-12: relay-first order — read the channel count under the
			// session's own channelsMu before letting relayMu go. The
			// pre-fix read of sess.channels here was unsynchronised: a
			// concurrent cleanupRelaySession could observe a torn or
			// mid-sweep map (miscounted Links, at worst a crash under
			// -race), so this site now obeys the same order as every
			// other relayMu+channelsMu site.
			sess.channelsMu.RLock()
			out[i].Connected = true
			out[i].Links = len(sess.channels)
			out[i].Since = sess.startedAt
			sess.channelsMu.RUnlock()
		}
	}
	s.relayMu.RUnlock()

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// RotateRelay pushes a fresh credential to one relay and drops exactly that
// relay's links. The peer relays are not consulted, closed, or re-keyed.
func (s *Server) RotateRelay(relayID string) (RelayRotationResult, error) {
	s.relayMu.RLock()
	sess := s.relays[relayID]
	s.relayMu.RUnlock()
	if sess == nil {
		return RelayRotationResult{}, errRelayNotConnected
	}

	rec, secret, err := s.rotateRelayCredential(relayID)
	if err != nil {
		return RelayRotationResult{}, err
	}

	res := RelayRotationResult{
		RelayID:         relayID,
		TokenFP:         rec.TokenFP,
		PreviousTokenFP: rec.PreviousTokenFP,
		Rotations:       rec.CredentialRotations,
		LinksDropped:    len(sess.channels),
	}

	// Deliver over the relay's own authenticated socket. Only the frame
	// carries the credential; it is not logged and not echoed.
	payload, _ := json.Marshal(struct {
		Type    string `json:"type"`
		RelayID string `json:"relay_id"`
		Token   string `json:"token"`
		TokenFP string `json:"token_fp"`
	}{Type: "credential_rotate", RelayID: relayID, Token: secret, TokenFP: rec.TokenFP})
	frame := makeRelayFrame(sess.magic, 0, payload)
	sess.writeMu.Lock()
	werr := sess.conn.WriteMessage(websocket.BinaryMessage, frame)
	sess.writeMu.Unlock()
	res.Delivered = werr == nil
	if werr != nil {
		// The node keeps the previous credential (grace) and will reconnect
		// with it, so a failed push is recoverable by rotating again.
		log.Printf("[relay-identity] relay %s: credential push failed: %v", relayID, werr)
	} else {
		log.Printf("[relay-identity] relay %s: credential delivered (token_fp=%s)", relayID, rec.TokenFP)
	}

	// Drop only this node's links. cleanupRelaySession runs from the read
	// loop when the socket closes; closing here is what makes it happen now.
	_ = sess.conn.Close()
	return res, nil
}

// ---------------------------------------------------------------------------
// Installed allowlist
// ---------------------------------------------------------------------------

// ConfigRelayAllowlist is the installed implementation of RelayAllowlist. It
// is built from config at boot, never mutated per request, and it answers for
// ids and/or fingerprints:
//
//	"relay-a"            admit relay-a, any fingerprint
//	"relay-a:3f9a1c02"   admit relay-a only with that token_fp
//	"*:3f9a1c02"         admit any relay presenting that token_fp
type ConfigRelayAllowlist struct {
	mu     sync.RWMutex
	byID   map[string]string // id → required fingerprint ("" = any)
	byFP   map[string]bool   // fingerprints admitted for any id
	policy string
}

// Policy reports which of the three policies is in force.
func (a *ConfigRelayAllowlist) Policy() string {
	if a == nil {
		return RelayAllowlistAllowAll
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.policy
}

// Entries returns the configured entries for display (fingerprints, not
// credentials).
func (a *ConfigRelayAllowlist) Entries() []string {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]string, 0, len(a.byID)+len(a.byFP))
	for id, fp := range a.byID {
		if fp == "" {
			out = append(out, id)
		} else {
			out = append(out, id+":"+fp)
		}
	}
	for fp := range a.byFP {
		out = append(out, "*:"+fp)
	}
	sort.Strings(out)
	return out
}

// Allows implements RelayAllowlist.
func (a *ConfigRelayAllowlist) Allows(relayID, fingerprint string) bool {
	if a == nil {
		return true
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	switch a.policy {
	case RelayAllowlistAllowAll:
		return true
	case RelayAllowlistDenyAll:
		return false
	}
	if want, ok := a.byID[relayID]; ok {
		return want == "" || want == fingerprint
	}
	return a.byFP[fingerprint]
}

// NewConfigRelayAllowlist builds the installed allowlist from a flag value.
// provided distinguishes "the flag was omitted" (allow-all) from "the flag was
// given and names nobody" (deny-all); the two are different operator intents
// and must not collapse into the same silent pass.
func NewConfigRelayAllowlist(spec string, provided bool) (*ConfigRelayAllowlist, error) {
	a := &ConfigRelayAllowlist{
		byID: make(map[string]string),
		byFP: make(map[string]bool),
	}
	if !provided && strings.TrimSpace(spec) == "" {
		a.policy = RelayAllowlistAllowAll
		return a, nil
	}
	for _, raw := range strings.Split(spec, ",") {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		id, fp := e, ""
		if i := strings.Index(e, ":"); i >= 0 {
			id, fp = strings.TrimSpace(e[:i]), strings.TrimSpace(e[i+1:])
		}
		if fp != "" && len(fp) != 8 {
			return nil, fmt.Errorf("relay allowlist entry %q: fingerprint must be 8 hex chars (token_fp)", e)
		}
		if id == "" && fp == "" {
			return nil, fmt.Errorf("relay allowlist entry %q is empty", e)
		}
		if id == "*" {
			if fp == "" {
				// "*" with no fingerprint would admit the world; that is
				// spelled by omitting the flag, not by a wildcard entry.
				return nil, fmt.Errorf("relay allowlist entry %q: wildcard needs a fingerprint", e)
			}
			a.byFP[fp] = true
			continue
		}
		a.byID[id] = fp
	}
	if len(a.byID) == 0 && len(a.byFP) == 0 {
		a.policy = RelayAllowlistDenyAll
		return a, nil
	}
	a.policy = RelayAllowlistListed
	return a, nil
}

// InstallRelayAllowlist builds the allowlist from config and installs it. It
// is the wiring: without this call the P21-04 refusal path has nothing to ask.
// An error is returned (never swallowed) so a malformed entry fails at boot.
func (s *Server) InstallRelayAllowlist(spec string, provided bool) error {
	a, err := NewConfigRelayAllowlist(spec, provided)
	if err != nil {
		return err
	}
	s.SetRelayAllowlist(a)
	log.Printf("[relay-allowlist] policy=%s entries=%v", a.Policy(), a.Entries())
	return nil
}

// relayAllowlistPolicy reports the installed policy for the API and logs.
func (s *Server) relayAllowlistPolicy() (string, []string) {
	s.forwardMu.RLock()
	al := s.relayAllowlist
	s.forwardMu.RUnlock()
	if al == nil {
		return RelayAllowlistAllowAll, nil
	}
	if c, ok := al.(*ConfigRelayAllowlist); ok {
		return c.Policy(), c.Entries()
	}
	return RelayAllowlistListed, nil
}

// ---------------------------------------------------------------------------
// API
// ---------------------------------------------------------------------------

// handleV1Relays lists relay identities and the allowlist in force. Every
// value here is a fingerprint; the response has no credential field to leak.
func (s *Server) handleV1Relays(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.v1CheckAuth(w, r, "list"); !ok {
		return
	}
	policy, entries := s.relayAllowlistPolicy()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"relays":           s.listRelayIdentities(),
		"allowlist_policy": policy,
		"allowlist":        entries,
	})
}

// handleV1RotateRelayCredential rotates one relay's credential. The response
// carries the new fingerprint only — never the credential it minted.
func (s *Server) handleV1RotateRelayCredential(w http.ResponseWriter, r *http.Request) {
	relayID := r.PathValue("id")
	if _, ok := s.v1CheckAuth(w, r, "exec"); !ok {
		return
	}
	if relayID == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "relay id is required")
		return
	}
	res, err := s.RotateRelay(relayID)
	if errors.Is(err, errRelayNotConnected) {
		writeError(w, http.StatusNotFound, "RELAY_NOT_CONNECTED", "relay "+relayID+" has no live session")
		return
	}
	if err != nil {
		writeError(w, http.StatusConflict, "RELAY_ROTATE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
