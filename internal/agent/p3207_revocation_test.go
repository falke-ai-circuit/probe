package agent

// P32-07 — revocation-aware failover gate cells (design §4.2/§4.3/§5).
//
//	1. a hop under the default failover_revocation marks revocation_state=unconfirmed on
//	   all three surfaces: the accessor, the published status record, the [failover] hop line;
//	2. failover_revocation=strict refuses the hop — the walk stays on the current candidate
//	   and retries it, so candidate 1 is never dialled;
//	3. an unknown failover_revocation value is a named error (exits 1 at load);
//	4. a revoked agent's refusal does not advance the walk and does not clear/launder the
//	   revocation state: FORWARD_AGENT_REVOKED stops the walk, and a hop that already
//	   happened stays unconfirmed;
//	5. a no-hop run publishes a status record with none of the three new keys (omitempty).

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/lifecycle"
)

// p3207Agent builds an agent with the given candidate URLs and failover_revocation
// knob. Mirrors p3205Agent (walker tests) with the knob added.
func p3207Agent(urls []string, failoverRevocation string, dialTimeout time.Duration) *Agent {
	targets := make([]ServerTarget, 0, len(urls))
	for _, u := range urls {
		targets = append(targets, ServerTarget{URL: u})
	}
	a := New(Config{
		Mode:               "outbound",
		URL:                urls[0],
		Targets:            targets,
		Token:              "p3207-token",
		Name:               "p3207-agent",
		Permissions:        "full",
		BackoffMin:         10 * time.Millisecond,
		BackoffMax:         20 * time.Millisecond,
		FailoverRevocation: failoverRevocation,
	})
	a.candidateDialTimeout = dialTimeout
	return a
}

// p3207ReadStatus decodes the run-state record the agent published.
func p3207ReadStatus(t *testing.T, path string) lifecycle.State {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read status record %s: %v", path, err)
	}
	var st lifecycle.State
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("decode status record: %v (raw=%s)", err, data)
	}
	return st
}

// Cell 1 — a hop under the default failover_revocation marks revocation_state=unconfirmed
// on all three surfaces (accessor, status JSON, hop log line) and the sensor counter.
func TestP3207_HopMarksUnconfirmed(t *testing.T) {
	dropURL, dropDials := p3205WSServer(t, p3205DropAfterHello)
	holdURL, holdDials := p3205WSServer(t, p3205HoldOpen)

	a := p3207Agent([]string{dropURL, holdURL}, "", 400*time.Millisecond)
	a.cfg.StatusPath = filepath.Join(t.TempDir(), "status.json")
	stopStatus := a.startStatusFile()
	defer stopStatus()

	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)
	sensorBefore := agentFailoverHops.Load()

	_, stop := p3205Run(a)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && holdDials.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	// the hop has happened by now; give the status write a moment to land.
	// Read every surface BEFORE stop(): stopping closes the live session, and
	// the drop path is a transport event that legitimately logs a hop then.
	time.Sleep(100 * time.Millisecond)
	hopLine := cap.String()
	revState := a.RevocationState()
	hops := a.FailoverHops()
	sensorNow := agentFailoverHops.Load()
	st := p3207ReadStatus(t, a.cfg.StatusPath)
	stop()

	if dropDials.Load() < 1 || holdDials.Load() < 1 {
		t.Fatalf("no hop occurred: cand0 dials=%d cand1 dials=%d — the cell is not measuring a hop",
			dropDials.Load(), holdDials.Load())
	}
	// Surface 1: the accessor.
	if revState != "unconfirmed" {
		t.Fatalf("RevocationState() = %q after a hop, want %q", revState, "unconfirmed")
	}
	// Surface 3: the hop line matches the design shape and carries the state.
	lineRe := regexp.MustCompile(`(?m)^.*\[failover\] hop=1 agent=\S+ from_index=0 to_index=1 from=\S+ to=\S+ trigger=transport attempts=\d+ revocation_state=unconfirmed err=".*"$`)
	if !lineRe.MatchString(hopLine) {
		t.Fatalf("hop line does not match the design shape with revocation_state=unconfirmed:\n%s", hopLine)
	}
	// Surface 2: the published status record (read above, before stop()).
	if st.RevocationState != "unconfirmed" {
		t.Fatalf("status JSON revocation_state = %q, want %q", st.RevocationState, "unconfirmed")
	}
	if st.ActiveServer != holdURL {
		t.Fatalf("status JSON active_server = %q, want %q", st.ActiveServer, holdURL)
	}
	if st.FailoverHops < 1 {
		t.Fatalf("status JSON failover_hops = %d, want >= 1", st.FailoverHops)
	}
	// The sensor counter advances once per hop line (delta, since the counter is
	// process-wide and other cells in this package hop too).
	if delta := sensorNow - sensorBefore; delta != int64(hops) || delta < 1 {
		t.Fatalf("agentFailoverHops delta = %d, agent.FailoverHops() = %d", delta, hops)
	}
	t.Logf("hop marks unconfirmed: RevocationState=%q status{%s,%s,%d} hops=%d\n%s",
		revState, st.RevocationState, st.ActiveServer, st.FailoverHops, hops, strings.TrimSpace(hopLine))
}

// Cell 2 — failover_revocation=strict refuses the hop: the walk stays on candidate 0
// (which is retried) and candidate 1 is never dialled.
func TestP3207_StrictKnobRefusesHop(t *testing.T) {
	deadURL, deadDials := p3205DeadListener(t)
	holdURL, holdDials := p3205WSServer(t, p3205HoldOpen)

	a := p3207Agent([]string{deadURL, holdURL}, "strict", 400*time.Millisecond)
	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	_, stop := p3205Run(a)
	time.Sleep(1200 * time.Millisecond)
	lines := cap.String()
	stop()

	if deadDials.Load() < 2 {
		t.Fatalf("candidate 0 dialled %d times under strict, want >= 2 (the walk must stay and retry it)",
			deadDials.Load())
	}
	if got := holdDials.Load(); got != 0 {
		t.Fatalf("failover_revocation=strict hopped: candidate 1 dialled %d times, want 0", got)
	}
	if hops := a.FailoverHops(); hops != 0 {
		t.Fatalf("FailoverHops() = %d under strict, want 0", hops)
	}
	if rs := a.RevocationState(); rs != "propagated" {
		t.Fatalf("RevocationState() = %q under strict with no hop, want %q", rs, "propagated")
	}
	if strings.Contains(lines, "[failover]") {
		t.Fatalf("strict emitted a [failover] line:\n%s", lines)
	}
	t.Logf("strict refuses hop: cand0 dials=%d, cand1 dials=%d, states=%v", deadDials.Load(), holdDials.Load(), a.CandidateStates())
}

// Cell 3 — failover_revocation validation: "" and "degraded" normalise to degraded,
// "strict" to strict, anything else is a named error (the entrypoints exit 1 on it).
func TestP3207_UnknownFailoverRevocationNamed(t *testing.T) {
	ok := []struct{ in, want string }{
		{"", "degraded"},
		{"degraded", "degraded"},
		{"  Degraded ", "degraded"},
		{"strict", "strict"},
		{" STRICT ", "strict"},
	}
	for _, tc := range ok {
		got, err := ResolveFailoverRevocation(tc.in)
		if err != nil {
			t.Fatalf("ResolveFailoverRevocation(%q) = err %v, want %q", tc.in, err, tc.want)
		}
		if got != tc.want {
			t.Fatalf("ResolveFailoverRevocation(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	_, err := ResolveFailoverRevocation("loose")
	if err == nil {
		t.Fatal("ResolveFailoverRevocation(\"loose\") = nil error, want a named error")
	}
	if !strings.Contains(err.Error(), `"loose"`) {
		t.Fatalf("error %q does not name the offending value", err.Error())
	}
	// The constructor-side resolver defaults an unusable value to degraded and
	// says so; the entrypoints validate first, so this is the in-process path.
	if a := p3207Agent([]string{"ws://127.0.0.1:1/ws"}, "loose", 50*time.Millisecond); a.cfg.FailoverRevocation != "degraded" {
		t.Fatalf("New() with failover_revocation=loose resolved to %q, want degraded", a.cfg.FailoverRevocation)
	}
}

// Cell 4 — a revoked agent's refusal does not advance the walk, and does not clear
// or launder the revocation state:
//
//	(a) FORWARD_AGENT_REVOKED on candidate 0 → candidate 1 never dialled, no hop line;
//	(b) after a transport hop (state unconfirmed), a FORWARD_AGENT_REVOKED refusal on
//	    candidate 1 does not hop again and leaves the state unconfirmed (not reset).
func TestP3207_RevokedRefusalNoAdvanceNoLaunder(t *testing.T) {
	const revokedFrame = `{"type":"error","error":{"code":"FORWARD_AGENT_REVOKED","message":"agent p3207 is on the deny list — this endpoint refuses it"}}`

	t.Run("refusal on candidate 0 does not advance", func(t *testing.T) {
		refuseURL, refuseDials := p3205FrameRefusalServer(t, revokedFrame)
		goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)

		a := p3207Agent([]string{refuseURL, goodURL}, "", 400*time.Millisecond)
		cap := &p3205LogCapture{}
		prev := log.Writer()
		log.SetOutput(cap)
		defer log.SetOutput(prev)

		_, stop := p3205Run(a)
		time.Sleep(1200 * time.Millisecond)
		lines := cap.String()
		stop()

		if refuseDials.Load() < 1 {
			t.Fatal("candidate 0 never dialled — the cell is not measuring the refusal path")
		}
		if got := goodDials.Load(); got != 0 {
			t.Fatalf("revocation refusal advanced the walk: candidate 1 dialled %d times, want 0", got)
		}
		if strings.Contains(lines, "[failover]") {
			t.Fatalf("revocation refusal emitted a [failover] line:\n%s", lines)
		}
		if rs := a.RevocationState(); rs != "propagated" {
			t.Fatalf("RevocationState() = %q after a refusal with no hop, want %q", rs, "propagated")
		}
		if hops := a.FailoverHops(); hops != 0 {
			t.Fatalf("FailoverHops() = %d after a refusal, want 0", hops)
		}
		t.Logf("revocation refusal held the walk: cand0 dials=%d cand1 dials=%d RevocationState=%q",
			refuseDials.Load(), goodDials.Load(), a.RevocationState())
	})

	t.Run("refusal after a hop does not clear the state", func(t *testing.T) {
		dropURL, dropDials := p3205WSServer(t, p3205DropAfterHello)
		refuseURL, refuseDials := p3205FrameRefusalServer(t, revokedFrame)
		goodURL, goodDials := p3205WSServer(t, p3205HoldOpen)

		a := p3207Agent([]string{dropURL, refuseURL, goodURL}, "", 400*time.Millisecond)
		cap := &p3205LogCapture{}
		prev := log.Writer()
		log.SetOutput(cap)
		defer log.SetOutput(prev)

		_, stop := p3205Run(a)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && refuseDials.Load() == 0 {
			time.Sleep(10 * time.Millisecond)
		}
		// let the refusal land and the loop turn a couple of times
		time.Sleep(400 * time.Millisecond)
		lines := cap.String()
		revState := a.RevocationState()
		hops := a.FailoverHops()
		stop()

		if dropDials.Load() < 1 || refuseDials.Load() < 1 {
			t.Fatalf("hop+refusal did not happen: cand0 dials=%d cand1 dials=%d", dropDials.Load(), refuseDials.Load())
		}
		if got := goodDials.Load(); got != 0 {
			t.Fatalf("revocation refusal after a hop advanced again: candidate 2 dialled %d times, want 0", got)
		}
		if hops != 1 {
			t.Fatalf("FailoverHops() = %d, want 1 (only the transport hop; the refusal must not hop)", hops)
		}
		if revState != "unconfirmed" {
			t.Fatalf("RevocationState() = %q after a hop then a revocation refusal, want %q (the refusal must not clear it)",
				revState, "unconfirmed")
		}
		if got := strings.Count(lines, "[failover] hop="); got != 1 {
			t.Fatalf("[failover] lines = %d, want 1:\n%s", got, lines)
		}
		t.Logf("revocation after hop: cand0=%d cand1=%d cand2=%d hops=%d RevocationState=%q",
			dropDials.Load(), refuseDials.Load(), goodDials.Load(), hops, revState)
	})
}

// Cell 5 — a no-hop run publishes a status record without the three failover keys
// (omitempty), so an unchanged client's record stays byte-identical to before P32-07.
func TestP3207_NoHopStatusKeepsOmitempty(t *testing.T) {
	holdURL, _ := p3205WSServer(t, p3205HoldOpen)

	a := p3207Agent([]string{holdURL}, "", 400*time.Millisecond)
	a.cfg.StatusPath = filepath.Join(t.TempDir(), "status.json")
	stopStatus := a.startStatusFile()
	defer stopStatus()

	cap := &p3205LogCapture{}
	prev := log.Writer()
	log.SetOutput(cap)
	defer log.SetOutput(prev)

	_, stop := p3205Run(a)
	time.Sleep(300 * time.Millisecond)
	lines := cap.String()
	stop()

	if strings.Contains(lines, "[failover]") {
		t.Fatalf("single-target run emitted a [failover] line:\n%s", lines)
	}
	if rs := a.RevocationState(); rs != "propagated" {
		t.Fatalf("RevocationState() = %q with no hop, want %q", rs, "propagated")
	}
	data, err := os.ReadFile(a.cfg.StatusPath)
	if err != nil {
		t.Fatalf("read status record: %v", err)
	}
	for _, key := range []string{"revocation_state", "active_server", "failover_hops"} {
		if strings.Contains(string(data), key) {
			t.Fatalf("no-hop status record contains %q:\n%s", key, data)
		}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("decode status record: %v", err)
	}
	for _, key := range []string{"revocation_state", "active_server", "failover_hops"} {
		if _, ok := m[key]; ok {
			t.Fatalf("no-hop status record has key %q:\n%s", key, data)
		}
	}
	// The record still carries the pre-existing fields.
	if _, ok := m["pid"]; !ok {
		t.Fatalf("no-hop status record lost the pid field:\n%s", data)
	}
	t.Logf("no-hop record omits the failover keys: %s", strings.TrimSpace(string(data)))
}
