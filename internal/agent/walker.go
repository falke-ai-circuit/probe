package agent

// P32-05 — the client's candidate walker.
//
// The shape is copied from the relay's upstream walk (internal/relay/candidates.go
// resolveCandidates + candidateState, internal/relay/relay.go connectUpstream):
// an ordered candidate list, a per-candidate state record (state | attempts |
// lastErr), and ONE rule for when a failure may move to the next candidate —
// relay.go:393-396, where a *ForwardRefusal ends the walk and every other error
// moves on. There is no second walker: runOutbound calls these helpers.
//
// Three rules, each with a cell in p3205_walker_test.go:
//
//  1. The walk advances only on a TRANSPORT failure (ClassifyDialFailure ==
//     failureTransport). A candidate that accepts TCP and never completes the
//     upgrade is a transport failure bounded by candidateDialTimeout().
//  2. A POLICY refusal (HTTP non-101 / 401, a TLS trust failure, a latched
//     refusal frame) ends the walk at the current candidate: advanceOnFailure
//     is false, so the next candidate is never dialled.
//  3. Per-candidate health: a candidate whose dial failed is marked "down" for
//     candidateCooldown(); a reconnect skips a down candidate while any other
//     candidate is available, so a dead first server is not re-dialled on
//     every reconnect.

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// failureClass is what a failed dial means for the walk.
type failureClass int

const (
	// failureTransport — the candidate could not be reached / did not answer.
	// The walk MAY advance to the next candidate.
	failureTransport failureClass = iota
	// failurePolicy — the candidate answered with a refusal or a trust verdict
	// (HTTP non-101, 401, a TLS verification failure). The walk MUST NOT
	// advance: hopping away from a refusal would hide it behind the next
	// candidate, and hopping away from a cert you cannot verify is the same
	// class of error as a pin downgrade.
	failurePolicy
)

// ClassifyDialFailure is THE predicate for a failed dial. It reuses
// isUnauthorizedDialErr (agent.go) so the 401 path is not re-decided.
func ClassifyDialFailure(err error) failureClass {
	if err == nil {
		return failureTransport
	}
	if isUnauthorizedDialErr(err) {
		return failurePolicy
	}
	var sref *SealedRefusal
	if errors.As(err, &sref) {
		// Design §2.2: a sealed-handshake refusal (missing/mismatched pin, a
		// peer that answers a posture with a code) is a POLICY answer, never a
		// transport fault — the walk must not move past it.
		return failurePolicy
	}
	var certErr *tls.CertificateVerificationError
	if errors.As(err, &certErr) {
		return failurePolicy
	}
	var unk x509.UnknownAuthorityError
	if errors.As(err, &unk) {
		return failurePolicy
	}
	var hn x509.HostnameError
	if errors.As(err, &hn) {
		return failurePolicy
	}
	return failureTransport
}

// errSessionDropped is the trigger carried into the drop-site hop: a live
// session closed abnormally is a transport event, never a refusal.
var errSessionDropped = errors.New("session dropped (transport)")

// candidateDialTimeoutDefault bounds ONE candidate's whole upgrade attempt when
// the agent has no explicit bound. It mirrors the relay's defaultDialTimeout
// (internal/relay/candidates.go): short, because a candidate that accepts TCP
// and never answers must not stall the candidates behind it.
const candidateDialTimeoutDefault = 5 * time.Second

// candidateCooldownDefault is how long a candidate whose dial failed is marked
// down. While it is down and another candidate is available, a reconnect skips
// it, so a dead first server is not re-dialled on every reconnect. When the
// cooldown expires the candidate is eligible again (a recovered primary is
// retried, and the retry is a logged hop).
const candidateCooldownDefault = 30 * time.Second

// candidateHealth is what the agent remembers about one candidate across
// reconnects: the relay's candidateState (state | attempts | lastErr) plus the
// cooldown that suppresses a known-dead candidate. Guarded by Agent.candMu.
type candidateHealth struct {
	state     string // "untried" | "up" | "down"
	attempts  int
	lastErr   string
	downUntil time.Time
}

// initCandidateState sizes the per-candidate record to the target list. Safe
// to call repeatedly; called from New and from the walker's first use.
func (a *Agent) initCandidateState() {
	a.candMu.Lock()
	defer a.candMu.Unlock()
	a.initCandidateStateLocked()
}

func (a *Agent) initCandidateStateLocked() {
	n := len(a.cfg.Targets)
	if len(a.candState) == n {
		return
	}
	old := a.candState
	a.candState = make([]candidateHealth, n)
	for i := range a.candState {
		a.candState[i].state = "untried"
		if i < len(old) && old[i].attempts > 0 {
			a.candState[i] = old[i]
		}
	}
	if a.candIdx < 0 || a.candIdx >= n {
		a.candIdx = 0
	}
}

// singleTargetDialTimeout is the pre-P32-05 per-attempt upgrade bound for a
// one-candidate config (protocol.Dial's HandshakeTimeout). P32-05R F2: the walk
// must not shorten it; only a candidate LIST walks with the shorter bound.
const singleTargetDialTimeout = 10 * time.Second

// dialBound is the upgrade bound for the attempt about to be made: the
// unchanged 10s for a single target, the walk's per-candidate bound otherwise.
func (a *Agent) dialBound() time.Duration {
	if len(a.cfg.Targets) <= 1 {
		return singleTargetDialTimeout
	}
	return a.candidateTimeout()
}

// candidateTimeout is the per-candidate upgrade bound in force.
func (a *Agent) candidateTimeout() time.Duration {
	if a.candidateDialTimeout > 0 {
		return a.candidateDialTimeout
	}
	return candidateDialTimeoutDefault
}

// candidateCooldown is the down-window in force.
func (a *Agent) candidateCooldown() time.Duration {
	if a.candCooldown > 0 {
		return a.candCooldown
	}
	return candidateCooldownDefault
}

// recordCandidateFailure records the error that made the walk move on. `down`
// marks the candidate unavailable for the cooldown window — a TRANSPORT failure
// does that; a policy refusal records the attempt and the error but leaves the
// candidate available, because a refusal must not move the walk to the next
// candidate (startCandidate would otherwise skip a refused candidate on the
// next pass).
func (a *Agent) recordCandidateFailure(i int, err error, down bool) {
	a.candMu.Lock()
	defer a.candMu.Unlock()
	a.initCandidateStateLocked()
	if i < 0 || i >= len(a.candState) {
		return
	}
	c := &a.candState[i]
	c.attempts++
	c.lastErr = err.Error()
	if down {
		c.state = "down"
		c.downUntil = time.Now().Add(a.cooldownLocked())
	}
}

// recordCandidateUp marks candidate i as the live one, clearing its down state.
func (a *Agent) recordCandidateUp(i int) {
	a.candMu.Lock()
	defer a.candMu.Unlock()
	a.initCandidateStateLocked()
	if i < 0 || i >= len(a.candState) {
		return
	}
	c := &a.candState[i]
	c.state = "up"
	c.attempts++
	c.lastErr = ""
	c.downUntil = time.Time{}
}

// cooldownLocked reads the cooldown without re-locking (callers hold candMu).
func (a *Agent) cooldownLocked() time.Duration {
	if a.candCooldown > 0 {
		return a.candCooldown
	}
	return candidateCooldownDefault
}

// candidateAvailableLocked reports whether candidate i may be dialled now: an
// untried or up candidate, or a down candidate whose cooldown has expired.
func (a *Agent) candidateAvailableLocked(i int, now time.Time) bool {
	if i < 0 || i >= len(a.candState) {
		return false
	}
	c := a.candState[i]
	if c.state != "down" {
		return true
	}
	return !now.Before(c.downUntil)
}

// nextCandidate is the walk step: from candidate `from`, the next candidate in
// list order that is not down, wrapping from the last to index 0 (the relay's
// "re-entered from the top", one arithmetic rule). When every candidate is
// down the walk still rotates by one: the cooldown suppresses a known-dead
// candidate only while another is available, and a full pass must still
// happen. Every index change goes through hopTo, so the rotation is logged.
func (a *Agent) nextCandidate(from int) int {
	a.candMu.Lock()
	defer a.candMu.Unlock()
	a.initCandidateStateLocked()
	n := len(a.cfg.Targets)
	if n <= 1 {
		return 0
	}
	now := time.Now()
	// pass 1: any candidate other than `from` that is available
	for k := 1; k < n; k++ {
		j := (from + k) % n
		if a.candidateAvailableLocked(j, now) {
			return j
		}
	}
	// nothing else is available: stay on `from` while it is still usable
	// (a single live candidate is not hopped away from just because it dropped).
	if a.candidateAvailableLocked(from, now) {
		return from
	}
	// every candidate is down: rotate by one so the walk keeps moving; the
	// caller hops through hopTo and the change is logged.
	return (from + 1) % n
}

// startCandidate is READ-ONLY: it reports the index the loop dials next but
// never changes candIdx. The active candidate is where the last hop put it;
// hopTo is the only mover (F1, P32-05R). A single-target config is always 0.
func (a *Agent) startCandidate() int {
	a.candMu.Lock()
	defer a.candMu.Unlock()
	a.initCandidateStateLocked()
	if len(a.cfg.Targets) <= 1 {
		return 0
	}
	return a.candIdx
}

// hopTo is the ONLY place the active candidate index changes (after the first
// dial). It logs the [failover] line and counts the hop, so an index change is
// never silent; from == to is a no-op. P32-07: the hop is the degraded case —
// the session is marked revocation_state=unconfirmed (never cleared in-process)
// and the run-state record is republished so the degraded state is observable.
func (a *Agent) hopTo(from, to int, err error, attempts int) {
	if from == to || to < 0 || to >= len(a.cfg.Targets) {
		return
	}
	a.mu.Lock()
	a.revocationState = revocationUnconfirmed
	a.mu.Unlock()
	a.emitHop(from, to, err, attempts)
	a.setActiveCandidate(to)
	a.publishFailoverState()
}

// setActiveCandidate records i as the active candidate and keeps cfg.URL equal
// to it (Config documents URL as the ACTIVE target). No-op for one candidate.
func (a *Agent) setActiveCandidate(i int) {
	if i < 0 || i >= len(a.cfg.Targets) {
		return
	}
	a.candMu.Lock()
	a.candIdx = i
	url := a.cfg.Targets[i].URL
	a.candMu.Unlock()
	a.mu.Lock()
	a.cfg.URL = url
	// P32-09F F2: the index actually changed — the walk-ending refusal latch
	// belongs to the candidate that refused, not to the new one.
	a.refusalEndsWalk = false
	a.mu.Unlock()
}

// activeCandidateIndex is the index of the candidate the agent is dialling /
// connected to. Before the first walk step it is 0 — the first candidate.
func (a *Agent) activeCandidateIndex() int {
	a.candMu.Lock()
	defer a.candMu.Unlock()
	if a.candIdx < 0 || a.candIdx >= len(a.cfg.Targets) {
		return 0
	}
	return a.candIdx
}

// advanceOnFailure reports whether the walk may move to the next candidate.
// false when a refusal was latched, when ClassifyDialFailure(err) is
// failurePolicy, when there is only one candidate, or when failover_revocation
// is "strict": with no revocation-propagation proof a hop is refused and the
// walk stays on the current candidate and retries it (P32-07 §4.3). CALLED AT
// BOTH HOP SITES of runOutbound — the dial-failure site and the drop site.
// There is no third place that changes the candidate index.
func (a *Agent) advanceOnFailure(refused bool, err error) bool {
	if refused || a.refusalEndsWalkActive() {
		return false
	}
	if len(a.cfg.Targets) <= 1 {
		return false
	}
	if a.cfg.FailoverRevocation == FailoverRevocationStrict {
		return false
	}
	return ClassifyDialFailure(err) == failureTransport
}

// refusalEndsWalkActive reports whether a policy refusal latched on the
// current candidate still ends the walk there (P32-09F F2, design §2.3). The
// momentary policyRefused latch is cleared by takePolicyRefused on the next
// loop iteration; this one persists until the candidate index changes or a
// session the peer admitted lifts it, so a later transport failure on the SAME
// candidate cannot advance the walk.
func (a *Agent) refusalEndsWalkActive() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refusalEndsWalk
}

// clearRefusalEndsWalk lifts the walk-ending latch: called when the candidate
// index changes (setActiveCandidate) or a session the peer admitted carried no
// refusal (runOutbound after handleConnection).
func (a *Agent) clearRefusalEndsWalk() {
	a.mu.Lock()
	a.refusalEndsWalk = false
	a.mu.Unlock()
}

// emitHop writes the one failover line for an index change. A hop is never
// silent; a single-candidate config never reaches here (advanceOnFailure is
// false), so an unchanged config emits no new line. P32-07: the line carries
// revocation_state so the degraded state is visible on the log surface too.
func (a *Agent) emitHop(from, to int, err error, attempts int) {
	if from == to {
		return
	}
	a.hopMu.Lock()
	a.failoverHops++
	hop := a.failoverHops
	a.hopMu.Unlock()
	agentFailoverHops.Add(1)
	toURL := ""
	if to >= 0 && to < len(a.cfg.Targets) {
		toURL = a.cfg.Targets[to].URL
	}
	fromURL := ""
	if from >= 0 && from < len(a.cfg.Targets) {
		fromURL = a.cfg.Targets[from].URL
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	log.Printf("[failover] hop=%d agent=%s from_index=%d to_index=%d from=%s to=%s trigger=transport attempts=%d revocation_state=%s err=%q",
		hop, a.cfg.Name, from, to, fromURL, toURL, attempts, a.RevocationState(), msg)
}

// RevocationState reports whether the revocation state is known to have
// reached the active candidate (design §4.2). revocationPropagated until the
// first hop; revocationUnconfirmed from then on — never cleared in-process,
// because there is no server→agent revocation watermark at this sha. Mirrors
// PolicyRefusal().
func (a *Agent) RevocationState() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revocationState == "" {
		return revocationPropagated
	}
	return a.revocationState
}

// publishFailoverState writes the degraded failover record to the run-state
// file (P32-07 §4.2/§5): revocation_state, active_server and failover_hops. A
// no-hop run never calls this, so its record is byte-identical to before the
// fields existed (omitempty).
func (a *Agent) publishFailoverState() {
	a.mu.Lock()
	pub := a.statusPub
	a.mu.Unlock()
	if pub == nil {
		return
	}
	if err := pub.failover(a.RevocationState(), a.ActiveServer(), a.FailoverHops()); err != nil {
		log.Printf("[status] failover state write failed: %v", err)
	}
}

// FailoverHops returns the number of candidate hops this process has taken.
func (a *Agent) FailoverHops() int {
	a.hopMu.Lock()
	defer a.hopMu.Unlock()
	return a.failoverHops
}

// ActiveServer returns the URL of the candidate currently dialled.
func (a *Agent) ActiveServer() string {
	targets := a.cfg.Targets
	if len(targets) == 0 {
		return a.cfg.URL
	}
	i := a.activeCandidateIndex()
	return targets[i].URL
}

// CandidateStates renders the per-candidate health record as one line per
// candidate ("index url state attempts lastErr"), for logs and tests. Ordered
// like the configured list.
func (a *Agent) CandidateStates() []string {
	a.candMu.Lock()
	defer a.candMu.Unlock()
	a.initCandidateStateLocked()
	out := make([]string, 0, len(a.cfg.Targets))
	for i, t := range a.cfg.Targets {
		c := a.candState[i]
		state := c.state
		if state == "" {
			state = "untried"
		}
		out = append(out, fmt.Sprintf("%d %s %s attempts=%d lastErr=%q", i, t.URL, state, c.attempts, c.lastErr))
	}
	return out
}

// candidateSummary is the one line the walk logs when a list is in force.
func (a *Agent) candidateSummary() string {
	urls := make([]string, 0, len(a.cfg.Targets))
	for _, t := range a.cfg.Targets {
		urls = append(urls, t.URL)
	}
	return strings.Join(urls, ", ")
}
