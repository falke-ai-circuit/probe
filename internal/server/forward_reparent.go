package server

import (
	"log"
	"sort"
	"time"
)

// P31-161 — re-parenting a locally-landed direct client when the uplink wires.
//
// DecideForward is applied ONCE, at arrival. Rule 1 (no uplink configured)
// lands a direct client locally and the decision is never taken again, so a
// client that arrives one moment before the uplink comes up — measured on the
// v1.20.12 rollout and again at P31-175, balrog-win on radxa — stays local
// until its own transport drops. That window is unbounded.
//
// Two facts close it:
//
//   - A direct client recorded as landed under rule 1 (reparentPending) is
//     re-evaluated when the uplink is configured later: SetUplinkForwardTarget
//     and ReDeclareUpstream call reconcilePendingLandings once the new target
//     is stored. That is the "uplink came up" event.
//   - The same reconcile runs on a timer (uplinkReconcileInterval) while any
//     such client is still waiting, so a target that appears by a path that
//     does not call the setter is still reconciled, and a failed dial retried.
//
// Re-parenting reuses openForwardPolicy: it registers the agent upstream from
// its registry row and arms the mirror hook, leaving the client's socket and
// local row untouched. Its guards (already linked / upstream mirror live) are
// what keep the reconcile from registering the same agent a second time.

// uplinkReconcileInterval is how often an uplink-less landing is re-evaluated
// while it is still pending. The uplink-up call is the prompt path; this timer
// is the reconcile that does not depend on any event arriving.
const uplinkReconcileInterval = 2 * time.Second

// SetPendingReconcilePeriod pins the reconcile period for a test cell. Zero
// restores the constant. Test seam only, same shape as SetUplinkReconnectTiming.
func (s *Server) SetPendingReconcilePeriod(d time.Duration) {
	s.reparentMu.Lock()
	s.reparentPeriod = d
	s.reparentMu.Unlock()
}

// pendingReconcilePeriod is the period the loop actually sleeps.
func (s *Server) pendingReconcilePeriod() time.Duration {
	s.reparentMu.Lock()
	defer s.reparentMu.Unlock()
	if s.reparentPeriod > 0 {
		return s.reparentPeriod
	}
	return uplinkReconcileInterval
}

// notePendingLocalLanding records a direct client that DecideForward landed
// locally because no uplink was configured, and arms the reconcile loop.
func (s *Server) notePendingLocalLanding(agentID string) {
	if agentID == "" {
		return
	}
	s.reparentMu.Lock()
	if s.reparentPending == nil {
		s.reparentPending = make(map[string]bool)
	}
	s.reparentPending[agentID] = true
	s.reparentMu.Unlock()
	s.armPendingReconcile()
}

// forgetPendingLocalLanding drops the waiting record: the client was forwarded
// (the arrival path or a reconcile moved it), it disconnected, or the policy
// with an uplink present says local — a terminal answer for this path. Wakes
// the loop so it can idle out instead of sleeping out its period.
func (s *Server) forgetPendingLocalLanding(agentID string) {
	s.reparentMu.Lock()
	delete(s.reparentPending, agentID)
	arm := s.reparentArm
	s.reparentMu.Unlock()
	if arm != nil {
		select {
		case arm <- struct{}{}:
		default:
		}
	}
}

// PendingLocalLandings returns the ids still waiting for an uplink, sorted.
func (s *Server) PendingLocalLandings() []string {
	s.reparentMu.Lock()
	defer s.reparentMu.Unlock()
	out := make([]string, 0, len(s.reparentPending))
	for id := range s.reparentPending {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// armPendingReconcile wakes the reconcile loop, starting its goroutine when
// none is running. A loop already running is left alone and the arming is
// recorded on the channel so a landing that arrives while the loop sleeps is
// reconciled at once instead of at the end of the period.
func (s *Server) armPendingReconcile() {
	s.reparentMu.Lock()
	if s.reparentClosed {
		s.reparentMu.Unlock()
		return
	}
	created := false
	if !s.reparentLoopOn {
		s.reparentLoopOn = true
		s.reparentStop = make(chan struct{})
		s.reparentArm = make(chan struct{}, 1)
		s.reparentWG.Add(1)
		created = true
	}
	stop, arm := s.reparentStop, s.reparentArm
	s.reparentMu.Unlock()
	if created {
		go s.pendingReconcileLoop(stop, arm)
	}
	select {
	case arm <- struct{}{}:
	default:
	}
}

// pendingReconcileLoop owns the reconcile goroutine. It runs while at least
// one local landing is waiting and EXITS the moment none is, so a server that
// never had one carries no goroutine. stop (from Close) is the only way out of
// a wait that still has work to do.
func (s *Server) pendingReconcileLoop(stop, arm chan struct{}) {
	defer s.reparentWG.Done()
	for {
		s.reconcilePendingLandings()
		if !s.reconcileStillNeeded(stop) {
			return
		}
		t := time.NewTimer(s.pendingReconcilePeriod())
		select {
		case <-stop:
			t.Stop()
			s.retirePendingReconcileLoop(stop)
			return
		case <-arm:
			t.Stop()
		case <-t.C:
		}
	}
}

// retirePendingReconcileLoop clears the loop's channels on the way out, only
// while holding reparentMu against arm (the reconnect loop's retire, same rule).
func (s *Server) retirePendingReconcileLoop(stop chan struct{}) {
	s.reparentMu.Lock()
	if s.reparentStop == stop {
		s.reparentLoopOn = false
		s.reparentStop = nil
		s.reparentArm = nil
	}
	s.reparentMu.Unlock()
}

// reconcileStillNeeded is the idle-exit check: it clears the loop's flags under
// reparentMu, the same lock notePendingLocalLanding takes, so a landing added
// while the loop exits either is seen here (loop continues) or starts a fresh
// loop after the flags are cleared (armPendingReconcile sees loopOn false).
func (s *Server) reconcileStillNeeded(stop chan struct{}) bool {
	s.reparentMu.Lock()
	n := len(s.reparentPending)
	if n == 0 && s.reparentStop == stop {
		s.reparentLoopOn = false
		s.reparentStop = nil
		s.reparentArm = nil
	}
	s.reparentMu.Unlock()
	return n > 0
}

// stopPendingReconcile ends the loop for good and WAITS for its goroutine.
// Close calls it, so no reconcile goroutine outlives the server.
func (s *Server) stopPendingReconcile() {
	s.reparentMu.Lock()
	s.reparentClosed = true
	stop := s.reparentStop
	s.reparentMu.Unlock()
	if stop != nil {
		select {
		case <-stop:
		default:
			close(stop)
		}
	}
	s.reparentWG.Wait()
}

// reconcilePendingLandings re-applies DecideForward to every direct client that
// landed locally while this server had no uplink, and re-parents the ones the
// decision now forwards. One pass at a time (reparentReconcileMu): two passes both
// reading the same pending id would each try to register it upstream.
//
// Returns how many clients were re-parented in this pass.
func (s *Server) reconcilePendingLandings() int {
	s.reparentReconcileMu.Lock()
	defer s.reparentReconcileMu.Unlock()

	moved := 0
	for _, agentID := range s.PendingLocalLandings() {
		// Already forwarded (by a toggle, a carried-link re-forward, or an
		// earlier pass): nothing to reconcile and nothing to register twice.
		if _, live := s.forwardLinkedAgent(agentID); live {
			s.forgetPendingLocalLanding(agentID)
			continue
		}
		if rec, ok := s.mirroredAgent(agentID); ok && rec.UpstreamLive {
			s.forgetPendingLocalLanding(agentID)
			continue
		}
		// Only a direct socket is this path's client. A relayed arrival lives
		// behind its relay's channel and is re-parented by the carried-links
		// path, never by dialing it out from here.
		s.mu.RLock()
		conn := s.conns[agentID]
		s.mu.RUnlock()
		if _, direct := conn.(*directConn); !direct {
			s.forgetPendingLocalLanding(agentID)
			continue
		}
		policy := s.forwardPolicyFor(agentID)
		f := s.uplinkForward()
		dec, err := DecideForward(agentID, policy, s.serverChainID(), s.forwardLinkID(), f != nil, Chain{})
		if err != nil {
			// Invalid policy row: the arrival was refused by the same rules,
			// nothing here can change it.
			s.forgetPendingLocalLanding(agentID)
			continue
		}
		if !dec.Forward {
			if f != nil {
				// An uplink IS configured and the policy still says local (or
				// the chain loops). That is the operator's decision; a policy
				// change is the live toggle's job, not this reconcile's.
				s.forgetPendingLocalLanding(agentID)
			}
			// f == nil: still a chain root. Keep waiting for the uplink.
			continue
		}
		applied, aerr := s.openForwardPolicy(agentID)
		if aerr != nil {
			// The uplink is configured but did not take the registration
			// (unreachable, refused). Keep the record: the timer retries.
			log.Printf("[forward] agent %s: uplink-up re-parent failed (%s): %v — will retry", agentID, policy, aerr)
			continue
		}
		s.forgetPendingLocalLanding(agentID)
		if applied {
			moved++
			log.Printf("[forward] agent %s re-parented upstream after it landed local with no uplink (policy %s)", agentID, policy)
		}
	}
	return moved
}
