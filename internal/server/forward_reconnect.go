package server

// P31-48 — re-dial a DROPPED uplink on a bounded backoff timer.
//
// The convergence bound in the design (§7, D6) is stated in EVENTS: at most
// diameter hops, each at that link's next establishment. Until this file the
// only thing that established a link was a forward: a client arriving, or an
// operator toggling a policy. A link that died at 03:00 therefore stayed dead
// until somebody sent work through it, so the bound converted to wall-clock
// only by accident. This timer is that conversion, and nothing else.
//
// What it does NOT buy, stated here so no later reader over-claims it:
//   - convergence is still bounded by the SLOWEST link in the path, not by this
//     server's schedule — a two-hop chain converges at the slower hop's backoff;
//   - a peer that is down for longer than the cap is indistinguishable from one
//     that is up: a capped schedule is a flat heartbeat at the cap, not a
//     shorter one, and nothing here measures WHY the dial failed;
//   - a re-dial restores the SOCKET and re-registers the clients the dead link
//     carried. It does not repair the upstream's own view beyond what the
//     re-registration frames say, which is exactly what a client's next arrival
//     would have done.
//
// The numbers, and why, in one line: base 500ms (short enough that a blip is
// invisible to an operator watching a topology edge, long enough that a peer
// restart does not see a dial storm), doubling per consecutive failure, capped
// at 30s (an outage that outlasts the cap converges within half a minute of the
// peer returning, and N peers re-dial at N/30s at worst), with ±20% jitter so a
// rack that loses its upstream does not come back as one synchronised wave.
//
// Three properties are load-bearing and each has a cell:
//   - the schedule GROWS and is CAPPED (acceptance 2);
//   - a successful re-dial RESETS the counter, so the next failure dials at the
//     base again — a schedule that never resets turns every transient outage
//     into a permanently slow peer (acceptance 3);
//   - a RETIRED link is not a dropped link. Retirement is a decision; the
//     operator asked for the link to be gone, and a timer that re-dials it is a
//     worse defect than having no timer at all (acceptance 4).
//
// The drop/decision distinction is made by GENERATION, not by a pointer check
// and not by a flag: the paths that DELIBERATELY drop a link (RetireForwarder,
// ReDeclareUpstream) increment s.forwardGen under forwardMu. A link records the
// generation it was built under; the loss callback compares it, and the schedule
// re-checks it after every waiter fires. A pointer check alone cannot do this job
// — RetireForwarder deliberately leaves the TARGET in place, so "there is still a
// configured target" is true after a retirement, and a schedule that trusted it
// would re-dial a link the operator had just dropped.
//
// SetUplinkForwardTarget is the one deliberate change that does NOT bump the
// generation, and the reason is behavioural rather than an omission: a target
// change is a request for a link to the NEW address, and the schedule never
// caches an address — redialUplink re-reads s.forwardURL under forwardMu on
// every attempt. So a schedule armed by the old link's death dials the new
// target, which is what the operator asked for; cancelling it instead would
// leave the new target un-dialled until some client happened to arrive.

import (
	"errors"
	"log"
	"math/rand"
	"sync/atomic"
	"time"
)

const (
	// uplinkReconnectBase is the first delay of a schedule. See the header.
	uplinkReconnectBase = 500 * time.Millisecond
	// uplinkReconnectCap bounds every delay in a schedule: the schedule is
	// exponential until here and flat afterwards.
	uplinkReconnectCap = 30 * time.Second
	// uplinkReconnectJitter is the fractional spread applied to each delay.
	uplinkReconnectJitter = 0.2
	// uplinkReconnectRecorded is how many scheduled delays are kept for the
	// audit accessor. A ring, not a log: a schedule can run for hours.
	uplinkReconnectRecorded = 64
)

// uplinkReconnectStats are the counters the acceptance cells read. attempts is
// incremented ONLY by the timer path, so a non-zero value while no forward was
// attempted is the proof that a dial came from the schedule rather than from a
// request.
type uplinkReconnectStats struct {
	attempts  atomic.Int64 // dials made by the timer
	successes atomic.Int64 // of those, the ones that established a link
	failures  atomic.Int64 // of those, the ones that did not
	terminal  atomic.Int64 // failures that ended a schedule (a peer said no)
	cancelled atomic.Int64 // schedules abandoned because the declaration moved
	cycles    atomic.Int64 // schedule goroutines alive RIGHT NOW (must reach 0)
}

// uplinkBackoffDelay is the schedule as a pure function, so the cap can be
// asserted against the SHIPPED constants without sleeping 30 seconds: attempt
// is 0-based, rnd returns [0,1) (nil means "no jitter", for a deterministic
// assertion), and the result is never above capDur and never negative. Jitter is
// applied BEFORE the clamp, so the cap stays a hard ceiling.
func uplinkBackoffDelay(attempt int, base, capDur time.Duration, rnd func() float64) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if base <= 0 {
		return 0
	}
	d := base
	for i := 0; i < attempt; i++ {
		if d >= capDur {
			break
		}
		d *= 2
	}
	if d > capDur {
		d = capDur
	}
	if rnd != nil && uplinkReconnectJitter > 0 {
		spread := time.Duration(float64(d) * uplinkReconnectJitter)
		if spread > 0 {
			// rnd()*2-1 is [-1,1): the delay lands in (d-spread, d+spread).
			d += time.Duration((rnd()*2 - 1) * float64(spread))
		}
	}
	if d < 0 {
		d = 0
	}
	if d > capDur {
		d = capDur
	}
	return d
}

// reconnectBase and reconnectCap are the shipped schedule unless a cell pinned
// smaller values through SetUplinkReconnectTiming.
func (s *Server) reconnectBase() time.Duration {
	s.reconnMu.Lock()
	defer s.reconnMu.Unlock()
	if s.reconnBaseDur > 0 {
		return s.reconnBaseDur
	}
	return uplinkReconnectBase
}

func (s *Server) reconnectCap() time.Duration {
	s.reconnMu.Lock()
	defer s.reconnMu.Unlock()
	if s.reconnCapDur > 0 {
		return s.reconnCapDur
	}
	return uplinkReconnectCap
}

// SetUplinkReconnectTiming pins the schedule's base and cap for a cell that
// cannot afford to sleep the shipped 500ms/30s. Production never calls it: the
// zero values mean "the constants above".
func (s *Server) SetUplinkReconnectTiming(base, capDur time.Duration) {
	s.reconnMu.Lock()
	s.reconnBaseDur = base
	s.reconnCapDur = capDur
	s.reconnMu.Unlock()
}

// noteUplinkLoss is the loss callback's server half. gen is the declaration
// generation the dying link was built under; a mismatch means the drop was
// DELIBERATE (retire / re-declare / target change) and nothing is armed.
//
// Must not block: it runs on the dispatcher goroutine that just saw its socket
// die, and on the Close() path.
func (s *Server) noteUplinkLoss(f *UplinkForwarder, gen int64) {
	s.forwardMu.RLock()
	current, addr, cur := s.forwarder, s.forwardURL, s.forwardGen
	s.forwardMu.RUnlock()
	if current != f || gen != cur {
		log.Printf("[forward] link %s went away deliberately (declaration generation moved %d→%d, configured link %v): no re-dial armed",
			f.LinkID(), gen, cur, current == f)
		return
	}
	if addr == "" {
		return
	}
	s.armUplinkReconnect(f.LinkID(), gen)
}

// armUplinkReconnect wakes the schedule, starting its goroutine when none is
// alive. A schedule already running is left alone (a second one would double
// the dial rate and race the first's forwarders); the arming is recorded instead,
// so a drop that happens while a schedule is waiting is not lost.
func (s *Server) armUplinkReconnect(linkID string, gen int64) {
	s.reconnMu.Lock()
	if s.reconnStopped {
		s.reconnMu.Unlock()
		return
	}
	s.reconnPending = true
	s.reconnPendingGen = gen
	created := false
	if s.reconnStop == nil {
		s.reconnStop = make(chan struct{})
		s.reconnArm = make(chan struct{}, 1)
		s.reconnWG.Add(1)
		s.reconnStats.cycles.Add(1)
		created = true
	}
	stop, arm := s.reconnStop, s.reconnArm
	s.reconnMu.Unlock()
	if created {
		go s.uplinkReconnectLoop(stop, arm)
		log.Printf("[forward] link %s dropped on its own: re-dial on a timer (%s base, %s cap, ±%d%% jitter)",
			linkID, uplinkReconnectBase, uplinkReconnectCap, int(uplinkReconnectJitter*100))
	}
	select {
	case arm <- struct{}{}:
	default:
	}
}

// uplinkReconnectLoop owns the schedule's goroutine. It runs one schedule per
// arming and EXITS when nothing is pending, so a server that ever dropped a link
// does not keep an idle goroutine per test — cycles is a count of live goroutines
// and it returns to 0 as soon as the last schedule ends. stop (from Close) is the
// only way out of a wait that has nothing to do.
func (s *Server) uplinkReconnectLoop(stop, arm chan struct{}) {
	defer s.reconnWG.Done()
	defer s.reconnStats.cycles.Add(-1)
	for {
		select {
		case <-stop:
			s.retireReconnectLoop(stop)
			return
		case <-arm:
		}
		s.reconnMu.Lock()
		gen := s.reconnPendingGen
		s.reconnPending = false
		s.reconnMu.Unlock()

		if !s.runReconnectSchedule(stop, gen) {
			s.retireReconnectLoop(stop)
			return // shutdown
		}
		// Idle exit: nobody armed another schedule while this one ran.
		s.reconnMu.Lock()
		select {
		case <-stop:
			s.reconnMu.Unlock()
			return
		default:
		}
		if s.reconnPending {
			s.reconnMu.Unlock()
			continue
		}
		s.reconnStop = nil
		s.reconnArm = nil
		s.reconnMu.Unlock()
		return
	}
}

// retireReconnectLoop drops the loop's channels on the way out, so a later arm
// builds a fresh goroutine rather than signalling a dead one. Only the loop
// clears these, and only while holding reconnMu against arm.
func (s *Server) retireReconnectLoop(stop chan struct{}) {
	s.reconnMu.Lock()
	if s.reconnStop == stop {
		s.reconnStop = nil
		s.reconnArm = nil
	}
	s.reconnMu.Unlock()
}

// runReconnectSchedule is one backoff schedule: wait, dial, and either stop
// (success, terminal refusal, cancellation, shutdown) or wait longer. Returns
// false when the goroutine must stop for good (shutdown).
func (s *Server) runReconnectSchedule(stop chan struct{}, gen int64) bool {
	s.reconnMu.Lock()
	s.reconnScheduling = true
	cancel := make(chan struct{})
	s.reconnCancel = cancel
	s.reconnMu.Unlock()
	defer func() {
		s.reconnMu.Lock()
		s.reconnScheduling = false
		s.reconnCancel = nil
		s.reconnMu.Unlock()
	}()

	for attempt := 0; ; attempt++ {
		if s.uplinkDeclarationMoved(gen) {
			s.reconnStats.cancelled.Add(1)
			log.Printf("[forward] uplink re-dial abandoned: the declaration moved under the schedule (attempt %d) — the operator changed or dropped the link", attempt+1)
			return true
		}
		delay := uplinkBackoffDelay(attempt, s.reconnectBase(), s.reconnectCap(), rand.Float64)
		s.noteReconnectDelay(attempt, delay)

		t := time.NewTimer(delay)
		select {
		case <-stop:
			t.Stop()
			return false
		case <-cancel:
			t.Stop()
			return true
		case <-t.C:
		}

		ok, terminal := s.redialUplink(gen)
		if ok {
			s.reconnStats.successes.Add(1)
			log.Printf("[forward] uplink re-dial succeeded on attempt %d: link re-established by the timer, backoff reset to %s",
				attempt+1, s.reconnectBase())
			return true
		}
		if s.uplinkDeclarationMoved(gen) {
			s.reconnStats.cancelled.Add(1)
			log.Printf("[forward] uplink re-dial abandoned after attempt %d: the declaration moved (the link was retired or re-pointed)", attempt+1)
			return true
		}
		s.reconnStats.failures.Add(1)
		if terminal {
			s.reconnStats.terminal.Add(1)
			log.Printf("[forward] uplink re-dial stopped after attempt %d: the peer refused or the target is gone — retrying cannot fix a decision", attempt+1)
			return true
		}
	}
}

// uplinkDeclarationMoved reports whether a deliberate change has happened since
// the schedule captured gen.
func (s *Server) uplinkDeclarationMoved(gen int64) bool {
	s.forwardMu.RLock()
	cur := s.forwardGen
	s.forwardMu.RUnlock()
	return cur != gen
}

// redialUplink clears a dead link and dials a fresh one from the same
// declaration. It returns (established, terminal): terminal means the failure
// was a DECISION (a typed refusal, or no target) and the schedule must stop
// rather than hammer it.
//
// The dead pointer is cleared here and nowhere else. uplinkForward()'s
// check-and-build cannot do it: two concurrent callers would each build a
// forwarder and dial, which is the double-registration the connectMu comment in
// forward_uplink.go describes as measured. One author for the re-dial, and the
// build stays in uplinkForward so hostID/serverID/ownerListen/loss/control/
// origin are configured by the same code a client arrival gets.
func (s *Server) redialUplink(gen int64) (established, terminal bool) {
	s.forwardMu.Lock()
	if s.forwardGen != gen {
		s.forwardMu.Unlock()
		return false, false
	}
	old := s.forwarder
	addr := s.forwardURL
	if old != nil {
		// forwardMu → f.mu is the existing order (uplinkForward calls
		// SetPeerControlHandler while holding forwardMu), so this cannot
		// invert against RetireForwarder.
		if up, _, _, _, _ := old.selfUplinkReading(); up {
			s.forwardMu.Unlock()
			return true, false // already re-established by a forward
		}
		s.forwarder = nil
	}
	s.forwardMu.Unlock()
	if addr == "" {
		return false, true
	}
	f := s.uplinkForward()
	if f == nil {
		return false, true
	}
	chain, err := Chain{}.Next(f.LinkID())
	if err != nil {
		return false, true
	}
	s.reconnStats.attempts.Add(1)
	if err := f.connect(chain); err != nil {
		var ref *ForwardRefusalError
		if errors.As(err, &ref) {
			log.Printf("[forward] uplink re-dial refused by the peer (%s: %s)", ref.Code, ref.Reason)
			return false, true
		}
		log.Printf("[forward] uplink re-dial attempt failed: %v", err)
		return false, false
	}
	// The socket is back. Re-register the clients the dead link carried, so a
	// re-dial restores what the operator lost rather than only the edge — the
	// same carried-links path a rename uses (P30-15), so a client that cannot
	// be re-declared is forgotten by the existing rule instead of being
	// remembered as forwarded when it is not.
	if old != nil {
		if n, err := s.reforwardCarriedLinks(old); err != nil {
			log.Printf("[forward] uplink re-dial: %d client(s) re-registered, first failure: %v", n, err)
		} else if n > 0 {
			log.Printf("[forward] uplink re-dial: %d client(s) re-registered on the new link", n)
		}
	}
	return true, false
}

// noteReconnectDelay records one scheduled delay for the audit accessor and logs
// it: the delay an operator can read back is the schedule that actually ran, not
// the constants in the source.
func (s *Server) noteReconnectDelay(attempt int, delay time.Duration) {
	s.reconnMu.Lock()
	s.reconnDelays = append(s.reconnDelays, delay)
	if len(s.reconnDelays) > uplinkReconnectRecorded {
		s.reconnDelays = s.reconnDelays[len(s.reconnDelays)-uplinkReconnectRecorded:]
	}
	s.reconnMu.Unlock()
	log.Printf("[forward] uplink re-dial attempt %d in %s (timer schedule; no forward request was involved)",
		attempt+1, delay.Round(time.Millisecond))
}

// cancelUplinkReconnect stops the RUNNING schedule without forbidding a new one
// (a later genuine drop may still arm one — the next link is built under the new
// generation).
func (s *Server) cancelUplinkReconnect() {
	s.reconnMu.Lock()
	cancel := s.reconnCancel
	s.reconnMu.Unlock()
	if cancel == nil {
		return
	}
	select {
	case <-cancel:
	default:
		close(cancel)
	}
}

// stopUplinkReconnect ends the schedule for good and WAITS for its goroutine.
// Close calls it; the wait is what makes "no goroutine outlives the server" a
// fact rather than a claim.
func (s *Server) stopUplinkReconnect() {
	s.reconnMu.Lock()
	stop := s.reconnStop
	s.reconnStopped = true
	if stop == nil {
		s.reconnMu.Unlock()
		return
	}
	select {
	case <-stop:
	default:
		close(stop)
	}
	cancel := s.reconnCancel
	s.reconnMu.Unlock()
	if cancel != nil {
		select {
		case <-cancel:
		default:
			close(cancel)
		}
	}
	s.reconnWG.Wait()
}

// UplinkReconnectAttempts is how many dials the TIMER has made. A forward
// attempt does not increment it, which is what makes it the evidence that a
// re-dial came from the schedule.
func (s *Server) UplinkReconnectAttempts() int64 { return s.reconnStats.attempts.Load() }

// UplinkReconnectSuccesses is how many of those established a link.
func (s *Server) UplinkReconnectSuccesses() int64 { return s.reconnStats.successes.Load() }

// UplinkReconnectFailures is how many of those did not.
func (s *Server) UplinkReconnectFailures() int64 { return s.reconnStats.failures.Load() }

// UplinkReconnectTerminal is how many schedules stopped because the peer
// refused: a decision, not an outage.
func (s *Server) UplinkReconnectTerminal() int64 { return s.reconnStats.terminal.Load() }

// UplinkReconnectCancelled is how many schedules were abandoned because the
// declaration moved under them (a retire or a re-point).
func (s *Server) UplinkReconnectCancelled() int64 { return s.reconnStats.cancelled.Load() }

// UplinkReconnectCycles is how many schedule goroutines are alive right now.
// After Close it must be 0.
func (s *Server) UplinkReconnectCycles() int64 { return s.reconnStats.cycles.Load() }

// UplinkReconnectScheduling reports whether a schedule is running now.
func (s *Server) UplinkReconnectScheduling() bool {
	s.reconnMu.Lock()
	defer s.reconnMu.Unlock()
	return s.reconnScheduling
}

// UplinkReconnectDelays returns the delays this server's schedule ACTUALLY
// scheduled, oldest first. This is the sequence an operator can quote; the
// constants above are only its generator.
func (s *Server) UplinkReconnectDelays() []time.Duration {
	s.reconnMu.Lock()
	defer s.reconnMu.Unlock()
	out := make([]time.Duration, len(s.reconnDelays))
	copy(out, s.reconnDelays)
	return out
}
