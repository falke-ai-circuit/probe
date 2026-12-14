package server

// P31-14A — the observability surface, pinned cell by cell.
//
// Each cell here is paired with a mutation named in the spec's §8. A cell that
// stays green under its own mutation is coverage, not proof; the artefact says
// which is which after the mutations were actually run.
//
//	TestP3114A_PosturesAreTheLiveOnes                     step 1 (B2)
//	TestP3114A_NoSecretInSecBlock                          step 2 (§6.2-4)
//	TestP3114A_ReportedCountsMatchTheCellsOwnObservation   step 3 (B1), the bridge
//	TestP3114A_PinSourceIsAdoptionNotFirstContact          step 4
//	TestP3114A_EnrollmentRefusalIsCountedAndTokenSurvives  step 5
//	TestP3114A_AdmissionParityIsReported                   step 6
//
// These cells drive the REAL arrival path and read the REAL surface. Nothing
// here asserts an internal variable the handler does not also read: the whole
// point of the unit is that the number a test observes and the number an
// operator reads are one call (SecCounters) on one live state.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/gorilla/websocket"
)

// p3114Sec performs GET /api/v1/settings and returns the decoded `sec` object.
// It fails loudly if the block is absent — absence and zero must never be the
// same statement on this surface.
func p3114Sec(t *testing.T, srv *Server) map[string]interface{} {
	t.Helper()
	d := p1804get(t, srv)
	raw, ok := d["sec"]
	if !ok {
		t.Fatalf("GET /api/v1/settings has no `sec` block: %+v", d)
	}
	sec, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("`sec` is %T, want an object", raw)
	}
	return sec
}

// p3114Num reads one int64 leaf out of the sec object.
func p3114Num(t *testing.T, sec map[string]interface{}, group, key string) int64 {
	t.Helper()
	g, ok := sec[group].(map[string]interface{})
	if !ok {
		t.Fatalf("sec.%s is %T, want an object (%+v)", group, sec[group], sec)
	}
	v, ok := g[key]
	if !ok {
		t.Fatalf("sec.%s.%s is absent: %+v", group, key, g)
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("sec.%s.%s is %T, want a JSON number", group, key, v)
	}
	return int64(f)
}

// p3114Str reads one string leaf out of the sec object.
func p3114Str(t *testing.T, sec map[string]interface{}, key string) string {
	t.Helper()
	v, ok := sec[key]
	if !ok {
		t.Fatalf("sec.%s is absent: %+v", key, sec)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("sec.%s is %T, want a string", key, v)
	}
	return s
}

// p3114Quiesce drains the live transports and gives the unregister path one
// settle pass, so the store directory is not removed while an arrival goroutine
// is still persisting registry.json.
//
// Why this exists, measured: with a bare `defer cleanup()`, two raw sockets and
// the http test server closing in one defer chain, the teardown raced the
// arrival goroutine's unregister — `testing.go: TempDir RemoveAll cleanup:
// unlinkat <dir>: directory not empty`, which presents as an intermittent red
// cell (1 of 3 full-package runs, 2 of 10 repeated) whose product behaviour was
// CORRECT. This is the same failure P31-13 fixed at the source with
// p3113Quiesce; a flake in teardown is indistinguishable from a flake in the
// pin gate to everyone who reads the suite later.
func p3114Quiesce(t *testing.T, srv *Server, conns ...*websocket.Conn) {
	t.Helper()
	for _, c := range conns {
		if c != nil {
			c.Close()
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.RLock()
		live := len(srv.conns)
		srv.mu.RUnlock()
		if live == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// One settle pass: the unregister path persists the registry just after it
	// drops the connection, and that write must land before the directory goes.
	time.Sleep(30 * time.Millisecond)
}

// p3114QuietStoreDir waits until dir stops changing for `quiet`, bounded by
// budget. It exists because a server's writes outlive its sockets: the arrival
// goroutine persists the identity row it minted after the connection is gone,
// and testing's TempDir cleanup then meets a file arriving mid-RemoveAll.
func p3114QuietStoreDir(dir string, quiet, budget time.Duration) {
	deadline := time.Now().Add(budget)
	var last string
	stableSince := time.Now()
	for time.Now().Before(deadline) {
		var b strings.Builder
		_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil {
				return nil
			}
			fmt.Fprintf(&b, "%s:%d:%d;", p, info.Size(), info.ModTime().UnixNano())
			return nil
		})
		if snap := b.String(); snap != last {
			last, stableSince = snap, time.Now()
		} else if time.Since(stableSince) >= quiet {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---------------------------------------------------------------------------
// step 1 (B2) — the postures are the live ones
// ---------------------------------------------------------------------------

// TestP3114A_PosturesAreTheLiveOnes is the meaning cell: `sec_state: plaintext`
// on a row means one thing when the posture is `off` (nothing was expected) and
// a completely different thing when it is `dual` (the peer failed or was
// refused). Without the posture, the label is ambiguous; with it, the diagnosis
// is two fields.
//
// Both arms matter. The DEFAULT arm is the one most fleets run, and a cell that
// only tested the non-default would prove the rare path.
func TestP3114A_PosturesAreTheLiveOnes(t *testing.T) {
	srv, _, cleanup := p3110Server(t)
	defer cleanup()

	// Default arm — the shipped vocabulary, on a server nobody configured.
	sec := p3114Sec(t, srv)
	if got, want := p3114Str(t, sec, "agent_sec"), DefaultAgentSec; got != want {
		t.Fatalf("default sec.agent_sec = %q, want %q", got, want)
	}
	if got, want := p3114Str(t, sec, "uplink_sec"), DefaultUplinkSec; got != want {
		t.Fatalf("default sec.uplink_sec = %q, want %q", got, want)
	}
	if got, want := p3114Str(t, sec, "route_verify"), DefaultRouteVerify; got != want {
		t.Fatalf("default sec.route_verify = %q, want %q", got, want)
	}
	if since := p3114Str(t, sec, "since"); since == "" {
		t.Fatal("sec.since is empty — a zero must be readable as \"zero since T\", never \"zero ever\"")
	} else if _, err := time.Parse(time.RFC3339, since); err != nil {
		t.Fatalf("sec.since = %q is not RFC3339: %v", since, err)
	}

	// Live arm — every posture set through the REAL setter an operator's flag
	// lands in, read back off the surface in the flag's own words.
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	if err := srv.SetUplinkSec(UplinkSecRequire); err != nil {
		t.Fatalf("SetUplinkSec(require): %v", err)
	}
	if err := srv.SetRouteVerify(RouteVerifyWarn); err != nil {
		t.Fatalf("SetRouteVerify(warn): %v", err)
	}
	sec = p3114Sec(t, srv)
	for _, tc := range []struct{ key, want string }{
		{"agent_sec", AgentSecDual},
		{"uplink_sec", UplinkSecRequire},
		{"route_verify", RouteVerifyWarn},
	} {
		if got := p3114Str(t, sec, tc.key); got != tc.want {
			t.Fatalf("after the real setter, sec.%s = %q, want %q", tc.key, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------------------
// step 2 (§6.2-4) — the block is structurally incapable of carrying a secret
// ---------------------------------------------------------------------------

// TestP3114A_NoSecretInSecBlock walks EVERY leaf of the served sec object and
// asserts the four shape guarantees:
//
//	(a) every leaf is bool, float64 or string — no arrays, no nested objects
//	    keyed by an entity id;
//	(b) no string leaf is a full fingerprint (64 hex) or a seed/pub hex (32);
//	(c) no string leaf carries PEM markers or a base64 run long enough to be a
//	    32-byte key;
//	(d) the leaf count is EXACTLY the constant bound, so a per-entity field
//	    added later is a red cell and not a review comment.
//
// This is the cell that makes "secrets-free by type construction" true rather
// than asserted: a future unit that "helpfully" adds a detail field here fails
// before it can ship.
func TestP3114A_NoSecretInSecBlock(t *testing.T) {
	srv, _, cleanup := p3110Server(t)
	defer cleanup()

	// Populate every counter this unit can move without a socket, so the walk
	// is over a NON-zero block: a walk over all zeros would not prove that a
	// counted value stays scalar.
	srv.noteSealHandshake(sealRefusalNoPin)
	srv.noteSealHandshake(sealRefusalPinMismatch)
	srv.noteSealHandshake(sealRefusalTranscript)
	srv.noteSealHandshake(sealRefusalOther)
	srv.noteNegotiatedSeal()
	srv.noteEnrollment(enrollOKK2)
	srv.noteEnrollment(enrollOKNoK2)
	srv.noteEnrollment(enrollRefusedK2Mismatch)
	srv.noteEnrollment(enrollRefusedK2Unpersisted)

	sec := p3114Sec(t, srv)

	fullFP := regexp.MustCompile(`^[0-9a-f]{64}$`)
	halfFP := regexp.MustCompile(`^[0-9a-f]{32}$`)
	// A 32-byte key is 44 base64 chars; §6.1-N2/N3 are the fields this would be.
	longB64 := regexp.MustCompile(`[A-Za-z0-9+/]{44,}={0,2}`)

	leaves := 0
	var walk func(path string, v interface{})
	walk = func(path string, v interface{}) {
		switch val := v.(type) {
		case map[string]interface{}:
			for k, child := range val {
				walk(path+"."+k, child)
			}
		case []interface{}:
			t.Fatalf("%s is an ARRAY — the sec block must be constant size, never per-entity", path)
		case bool, float64:
			leaves++
		case string:
			leaves++
			if fullFP.MatchString(val) {
				t.Fatalf("%s is a full 64-hex fingerprint: %q", path, val)
			}
			if halfFP.MatchString(val) {
				t.Fatalf("%s is a 32-hex key-shaped value: %q", path, val)
			}
			for _, marker := range []string{"BEGIN", "PRIVATE", "PRV"} {
				if strings.Contains(val, marker) {
					t.Fatalf("%s contains %q: %q", path, marker, val)
				}
			}
			if longB64.MatchString(val) {
				t.Fatalf("%s contains a base64 run long enough to be key material: %q", path, val)
			}
		default:
			t.Fatalf("%s is %T — only string/int64/bool leaves are permitted", path, v)
		}
	}
	walk("sec", sec)

	if leaves != secBlockKeyCount {
		t.Fatalf("sec block has %d leaves, want exactly %d — the block is CONSTANT SIZE by design (P31-14A §5.2); a per-entity field here is an out-of-spec cardinality increase", leaves, secBlockKeyCount)
	}

	// §6.2-3, the arm the served-leaf walk CANNOT cover: secCounters is the
	// writer struct, not a wire type, so a string field added to it would never
	// appear in the response. The guarantee is structural, so it is checked
	// structurally — every field is an atomic.Int64 and nothing else. This is
	// what makes "the counters cannot carry text" a red cell rather than a
	// convention nobody re-reads.
	writer := reflect.TypeOf(secCounters{})
	for i := 0; i < writer.NumField(); i++ {
		f := writer.Field(i)
		if f.Type.String() != "atomic.Int64" {
			t.Fatalf("secCounters.%s has type %s — only atomic.Int64 counters are permitted (§6.2-3); a string field here gives a fingerprint or a refusal reason a place to hide",
				f.Name, f.Type)
		}
	}

	// The three postures are the only free-text strings allowed, and they must
	// come from the closed vocabularies — a re-spelled enum would break a
	// reader grepping the flag they passed.
	if got := p3114Str(t, sec, "agent_sec"); got != AgentSecOff && got != AgentSecDual {
		t.Fatalf("sec.agent_sec = %q is outside the closed vocabulary", got)
	}
	if got := p3114Str(t, sec, "uplink_sec"); got != UplinkSecAllowPlaintext && got != UplinkSecRequire {
		t.Fatalf("sec.uplink_sec = %q is outside the closed vocabulary", got)
	}
	if got := p3114Str(t, sec, "route_verify"); got != RouteVerifyOff && got != RouteVerifyWarn && got != RouteVerifyEnforce {
		t.Fatalf("sec.route_verify = %q is outside the closed vocabulary", got)
	}
}

// ---------------------------------------------------------------------------
// step 3 (B1) — the bridge: the reported count IS the cell's own observation
// ---------------------------------------------------------------------------

// TestP3114A_ReportedCountsMatchTheCellsOwnObservation drives a REAL WebSocket
// through the REAL arrival path and forces a refused_no_pin on a `dual` server,
// then asserts three things:
//
//	accessor == 1        (the count moved, and moved once)
//	http     == accessor (the surface serves the same number)
//	http     == 1        (a non-zero anchor: equality alone passes if both are
//	                      wrong, so the anchor is what makes equality mean
//	                      something)
//
// Step 3's three assertions are why this cell is the bridge and not decoration.
func TestP3114A_ReportedCountsMatchTheCellsOwnObservation(t *testing.T) {
	srv, ts, cleanup := p3110Server(t)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	// A peer with NO operator pin and NO enrolment binding: the adoption site
	// finds nothing, so the pin gate answers ErrNoPin. That is the population
	// §4.4's `none` row is the pre-flight for.
	peer := p3110NewPeer(t, "p3114-nopin", "srv-test")
	if _, err := srv.secLedgerOf().pins.Lookup(peer.id); err == nil {
		t.Fatal("the pin table already holds this peer — the cell would not exercise refused_no_pin")
	}

	conn := p3110Dial(t, ts)
	defer conn.Close()

	env, ok := p3110HandshakeExpectRefusal(t, conn, peer, peer.ident)
	if !ok {
		t.Fatal("the refusal closed the socket with no named answer")
	}
	if env.Error == nil || env.Error.Code != RefusalAgentSecPinMismatch {
		t.Fatalf("refusal code = %+v, want %q", env.Error, RefusalAgentSecPinMismatch)
	}

	// 1. the accessor
	accessor := srv.SecCounters().L2Handshake.RefusedNoPin
	if accessor != 1 {
		t.Fatalf("SecCounters().L2Handshake.RefusedNoPin = %d after one refused handshake, want 1 — the refusal path is not counted", accessor)
	}
	// The other buckets must not have absorbed it: the SPLIT is the value.
	if other := srv.SecCounters(); other.L2Handshake.RefusedPinMismatch != 0 ||
		other.L2Handshake.RefusedTranscript != 0 || other.L2Handshake.RefusedOther != 0 {
		t.Fatalf("a no-pin refusal was classified into another bucket: %+v", other.L2Handshake)
	}
	if neg := srv.SecCounters().L2Handshake.Negotiated; neg != 0 {
		t.Fatalf("negotiated = %d after a REFUSED handshake, want 0 — a refusal must never count as a negotiation", neg)
	}

	// 2. the surface
	httpVal := p3114Num(t, p3114Sec(t, srv), "l2_handshake", "refused_no_pin")

	// 3. equality PLUS the anchor
	if httpVal != accessor {
		t.Fatalf("HTTP sec.l2_handshake.refused_no_pin = %d but SecCounters() = %d — the handler is reading something other than the accessor (the second-computation defect)", httpVal, accessor)
	}
	if httpVal != 1 {
		t.Fatalf("HTTP refused_no_pin = %d, want 1", httpVal)
	}
}

// ---------------------------------------------------------------------------
// step 4 — pin_source is adoption provenance, not first contact
// ---------------------------------------------------------------------------

// TestP3114A_PinSourceIsAdoptionNotFirstContact proves the three values are
// DISTINGUISHABLE, which is the whole content of the step: an operator pin and a
// pin adopted from the enrolment record produce the same wire refusal code when
// they fail, so the row is the only place the difference can live.
func TestP3114A_PinSourceIsAdoptionNotFirstContact(t *testing.T) {
	dir := t.TempDir()
	srv, ts, cleanup := p3113Server(t, dir)
	var conn, bareConn *websocket.Conn
	// Teardown order is the fix, not housekeeping: close both sockets, wait for
	// the arrival goroutines to finish persisting, and only THEN remove the
	// store directory. See p3114Quiesce's comment for the measured failure.
	defer func() {
		p3114Quiesce(t, srv, conn, bareConn)
		cleanup()
		// P31-166: persisting is not finished when the sockets are. Under a
		// full-repo run this cell failed at testing's TempDir cleanup —
		// "unlinkat ...: directory not empty" — because an arrival goroutine
		// was still writing the identity row it had just minted. Wait for the
		// DIRECTORY to go quiet; TempDir's RemoveAll runs after this defer.
		p3114QuietStoreDir(dir, 100*time.Millisecond, 3*time.Second)
	}()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	const name = "p3114-pinsource"
	peer := p3110NewPeer(t, name, "srv-p3114")
	pubB64 := base64.StdEncoding.EncodeToString(peer.ident.Pub)

	// Enrol the K2 the way a real agent does — through the real handler.
	if _, rec := p3113Enroll(t, srv, p3113Token(t, srv, name), pubB64); rec.Code != http.StatusCreated {
		t.Fatalf("enrol: status %d (%s)", rec.Code, rec.Body.String())
	}
	// PRECONDITION: nothing has pinned this name by the operator act.
	if _, err := srv.secLedgerOf().pins.Lookup(name); err == nil {
		t.Fatal("the pin table already holds this name — the cell would prove the operator path")
	}
	if got := srv.AgentPinSource(name); got != PinSourceNone {
		t.Fatalf("before any dial, pin_source = %q, want %q (an enrolled binding is not a pin until adoption)", got, PinSourceNone)
	}

	// First sealed dial: the pin is ADOPTED from the enrolment record.
	conn = p3110Dial(t, ts)
	_, l3keys := p3110Handshake(t, conn, peer, peer.ident)
	p3110SendSealedInfo(t, conn, l3keys, name)
	p2104Wait(t, "the sealed registration", func() bool { return p2104RegistryHas(srv, name) })

	// Wait for the state the cell asserts, not merely for the registry row.
	//
	// MEASURED RACE (not a product defect, and the same one P31-13's own cell
	// documents): server_ws.go registers the agent id before it publishes the
	// transport, so a single read taken the instant the row appears samples the
	// window between those two writes. This cell was observed red 1 of 3 times
	// under full-package load and green 10/10 in isolation on exactly that read.
	// The honest cell waits for the terminal state with a bound, then asserts.
	p2104Wait(t, "the adopted pin to be reported", func() bool {
		return srv.AgentPinSource(name) == PinSourceEnrolled
	})

	if got := srv.AgentPinSource(name); got != PinSourceEnrolled {
		t.Fatalf("after adoption, pin_source = %q, want %q — the row cannot tell an enrolled pin from an operator one", got, PinSourceEnrolled)
	}
	if row := p3110AgentRow(t, srv, name); row == nil {
		t.Fatalf("no agent row for %s", name)
	} else if row.PinSource != PinSourceEnrolled {
		t.Fatalf("agent row pin_source = %q, want %q", row.PinSource, PinSourceEnrolled)
	}
	if got := srv.SecCounters().Pin.Enrolled; got != 1 {
		t.Fatalf("sec.pin.enrolled = %d, want 1 (the aggregate must sum the row truth)", got)
	}

	// The OPERATOR act now overwrites the origin. That is the truth: the pin in
	// force is the operator's, and the ledger records the decision rather than
	// arguing with it.
	if err := srv.SetAgentSecPin(name, peer.ident.Pub); err != nil {
		t.Fatalf("SetAgentSecPin: %v", err)
	}
	if got := srv.AgentPinSource(name); got != PinSourceOperator {
		t.Fatalf("after SetAgentSecPin, pin_source = %q, want %q", got, PinSourceOperator)
	}

	// The third arm: a live agent with neither pin nor binding reports `none` —
	// an unpinned row must be FINDABLE, which is why the field has no omitempty.
	const bare = "p3114-pinsource-none"
	bareConn = p3110Dial(t, ts)
	p3110SendInfo(t, bareConn, bare)
	p2104Wait(t, "the bare registration", func() bool { return p2104RegistryHas(srv, bare) })
	if row := p3110AgentRow(t, srv, bare); row == nil {
		t.Fatalf("no agent row for %s", bare)
	} else if row.PinSource != PinSourceNone {
		t.Fatalf("an unpinned, unenrolled agent reports pin_source = %q, want %q — absence must be a reported VALUE, not an empty string", row.PinSource, PinSourceNone)
	}
}

// ---------------------------------------------------------------------------
// step 5 — a counted refusal must leave the token spendable
// ---------------------------------------------------------------------------

// TestP3114A_EnrollmentRefusalIsCountedAndTokenSurvives asserts 409 + the named
// code + the counter +1 AND that the token is still usable.
//
// The third assertion is why the cell exists. P31-13 deliberately leaves the
// token unburned so a K2 mismatch is retryable; a future unit must not be able
// to count the refusal while burning the token — that failure is invisible on
// the client (it gets its 409 either way) and fatal to the operator, who then
// holds a key they cannot re-present.
func TestP3114A_EnrollmentRefusalIsCountedAndTokenSurvives(t *testing.T) {
	dir := t.TempDir()
	srv, _, cleanup := p3113Server(t, dir)
	defer cleanup()

	const name = "p3114-enroll-refusal"
	first := p3110NewPeer(t, name, "srv-p3114")
	second := p3110NewPeer(t, name, "srv-p3114")

	// A good enrolment first, so the mismatch has a recorded key to disagree
	// with and ok_k2 has a non-zero baseline.
	if _, rec := p3113Enroll(t, srv, p3113Token(t, srv, name), base64.StdEncoding.EncodeToString(first.ident.Pub)); rec.Code != http.StatusCreated {
		t.Fatalf("first enrol: status %d (%s)", rec.Code, rec.Body.String())
	}
	if got := srv.SecCounters().Enrollment.OKK2; got != 1 {
		t.Fatalf("ok_k2 = %d after one K2 enrolment, want 1", got)
	}

	// A DIFFERENT key for the same name, on a FRESH token we keep a handle on.
	refusalToken := p3113Token(t, srv, name)
	_, rec := p3113Enroll(t, srv, refusalToken, base64.StdEncoding.EncodeToString(second.ident.Pub))
	if rec.Code != http.StatusConflict {
		t.Fatalf("mismatched re-enrol: status %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	var apiErr APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil || apiErr.Error == nil {
		t.Fatalf("refusal is not a v1 error envelope: %s", rec.Body.String())
	}
	if apiErr.Error.Code != protocol.CodeEnrollK2Mismatch {
		t.Fatalf("refusal code = %q, want %q", apiErr.Error.Code, protocol.CodeEnrollK2Mismatch)
	}

	// THE COUNTER — accessor and surface, same number.
	accessor := srv.SecCounters().Enrollment.RefusedK2Mismatch
	if accessor != 1 {
		t.Fatalf("SecCounters().Enrollment.RefusedK2Mismatch = %d after one 409, want 1 — a client-visible refusal the server keeps no tally of", accessor)
	}
	httpVal := p3114Num(t, p3114Sec(t, srv), "enrollment", "refused_k2_mismatch")
	if httpVal != accessor {
		t.Fatalf("HTTP refused_k2_mismatch = %d but SecCounters() = %d — second computation", httpVal, accessor)
	}
	// And ok_k2 did not move on a refusal: the success counter is not a request
	// counter.
	if got := srv.SecCounters().Enrollment.OKK2; got != 1 {
		t.Fatalf("ok_k2 = %d after a refused enrolment, want 1", got)
	}

	// THE TOKEN IS STILL USABLE — the assertion the cell exists for.
	if _, retry := p3113Enroll(t, srv, refusalToken, base64.StdEncoding.EncodeToString(first.ident.Pub)); retry.Code != http.StatusCreated {
		t.Fatalf("re-enrol with the SAME token after a refusal: status %d (%s) — the refusal burned the token, so the operator cannot retry",
			retry.Code, retry.Body.String())
	}
	if got := srv.SecCounters().Enrollment.OKK2; got != 2 {
		t.Fatalf("ok_k2 = %d after the successful retry, want 2", got)
	}
}

// ---------------------------------------------------------------------------
// step 6 — the admission counters that already existed become readable
// ---------------------------------------------------------------------------

// TestP3114A_AdmissionParityIsReported drives one RELAYED admission through the
// real relay path (the same frame sequence p2104 uses) and asserts the number
// appears on the HTTP surface.
//
// No new writer exists for this — forward_policy.go already increments it and
// nothing in production read it. The step is a reader, and the cell is what
// proves the reader reads the live field rather than a fresh zero value.
func TestP3114A_AdmissionParityIsReported(t *testing.T) {
	srv, ts, cleanup := p2104Server(t)
	defer cleanup()

	const link, bare = "p3114-relay", "p3114-relayed"
	wantID := "relay/" + link + "/" + bare

	conn := p2104RelayRegistration(t, ts, 0x51, map[string]interface{}{
		"type": "relay_register", "relay_id": link,
	})
	defer conn.Close()

	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x51, 0,
		[]byte(`{"type":"channel_open","channel_id":1,"relay_id":"`+link+`"}`))); err != nil {
		t.Fatalf("channel_open: %v", err)
	}
	info, _ := json.Marshal(protocol.AgentInfo{Name: bare, Version: "v-test", OS: "linux", Arch: "amd64"})
	reg, _ := json.Marshal(protocol.Envelope{ID: "reg-1", Type: "agent_info", Result: info})
	if err := conn.WriteMessage(websocket.BinaryMessage, p2104Frame(0x51, 1, reg)); err != nil {
		t.Fatalf("relayed agent_info: %v", err)
	}
	p2104Wait(t, "the relayed registration", func() bool { return p2104RegistryHas(srv, wantID) })

	// The writer already did its job; the READER is what this step adds.
	if got := srv.SecCounters().Admission.AdmittedRelayed; got != 1 {
		t.Fatalf("SecCounters().Admission.AdmittedRelayed = %d after one relayed admission, want 1", got)
	}
	httpVal := p3114Num(t, p3114Sec(t, srv), "admission", "admitted_relayed")
	if httpVal != 1 {
		t.Fatalf("HTTP sec.admission.admitted_relayed = %d, want 1 — the existing counter is still invisible", httpVal)
	}
	// And the split is honest: this was a relayed admission, so the direct
	// bucket did not absorb it.
	if got := p3114Num(t, p3114Sec(t, srv), "admission", "admitted_direct"); got != 0 {
		t.Fatalf("admitted_direct = %d after a relayed-only admission, want 0", got)
	}
}
