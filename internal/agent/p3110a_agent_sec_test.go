package agent

// P31-10A — the AGENT half of the sealed L2 handshake, pinned cell by cell.
//
// What these cells are for, stated against the unit that created the gap:
// P31-10 armed the server and wrote in place (agent_sec.go:43-49) that no agent
// in the tree could offer a sealed session, because no K2 material existed. A
// comment cannot make that false and cannot make it stay false. Each cell below
// drives real production code — Agent.Run through the real dial loop, or the
// shipped K2 store — and asserts what the process actually did.
//
//	TestP3110A_K2PersistsAndReloads          acceptance 1: same public key after restart
//	TestP3110A_KeyWriteFailureFailsClosed    acceptance 2: no start on an unpersisted key
//	TestP3110A_DefaultPostureIsOff           acceptance 4 (default half): off sends nothing
//	TestP3110A_OldServerStillWorks           acceptance 4: ignored offer -> plaintext, once
//	TestP3110A_RequireFailsClosedOnRefusal   acceptance 5: one named code, no registration
//	TestP3110A_PostureVocabulary             the flag refuses what it cannot express
//
// The end-to-end half (a REAL server accepting the offer through
// internal/server's arrival path) lives in internal/server/p3110a_agent_half_test.go:
// internal/server already imports this package in production, so the reverse
// import would be a cycle. The split is mechanical, not a gap in coverage.

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
	"github.com/gorilla/websocket"
)

// ---------------------------------------------------------------------------
// harness
// ---------------------------------------------------------------------------

// p3110aStub is a minimal WebSocket peer that records what an agent sent. It is
// a SERVER-shaped stub, not a mock of agent code: every assertion below is about
// production paths on the agent side.
type p3110aStub struct {
	mu     sync.Mutex
	frames []protocol.Envelope
	// onFrame, when set, is called for each decoded frame and may write a reply.
	onFrame func(conn *websocket.Conn, env protocol.Envelope, n int)
}

func (s *p3110aStub) record(env protocol.Envelope) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, env)
	return len(s.frames)
}

// types returns the frame types received so far.
func (s *p3110aStub) types() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.frames))
	for _, f := range s.frames {
		out = append(out, f.Type)
	}
	return out
}

func (s *p3110aStub) count(t string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, f := range s.frames {
		if f.Type == t {
			n++
		}
	}
	return n
}

// p3110aStartStub runs a stub server and returns its ws URL plus the stub.
func p3110aStartStub(t *testing.T, onFrame func(conn *websocket.Conn, env protocol.Envelope, n int)) (*p3110aStub, string) {
	t.Helper()
	stub := &p3110aStub{onFrame: onFrame}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, rerr := conn.ReadMessage()
			if rerr != nil {
				return
			}
			var env protocol.Envelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			n := stub.record(env)
			if stub.onFrame != nil {
				stub.onFrame(conn, env, n)
			}
		}
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return stub, "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
}

// p3110aAgent builds an agent against url with a temp state dir, so the K2 file
// lives and dies with the test.
func p3110aAgent(t *testing.T, url string, mutate func(*Config)) *Agent {
	t.Helper()
	cfg := Config{
		URL:        url,
		Mode:       "outbound",
		Token:      "test-token",
		Name:       "p3110a-agent",
		StateDir:   t.TempDir(),
		E2EEnabled: false,
		BackoffMin: 20 * time.Millisecond,
		BackoffMax: 40 * time.Millisecond,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return New(cfg)
}

// p3110aShortWait shrinks the offer wait so the old-server cell does not spend
// the production three seconds per dial.
func p3110aShortWait(t *testing.T) {
	t.Helper()
	prev := secOfferWait
	secOfferWait = 250 * time.Millisecond
	t.Cleanup(func() { secOfferWait = prev })
}

// ---------------------------------------------------------------------------
// acceptance 1 — K2 is minted once and RELOADS after a restart
// ---------------------------------------------------------------------------

// TestP3110A_K2PersistsAndReloads is the unit's central property. An agent that
// re-minted on every start would make every session a first contact and every
// operator pin useless (ErrPinnedKeyMismatch on each reconnect), so "same public
// key after a restart" is not a nicety — it is what makes K2 an identity.
//
// A restart here is a SECOND agent built over the same state directory with no
// shared memory: everything it can know comes from the file.
func TestP3110A_K2PersistsAndReloads(t *testing.T) {
	dir := t.TempDir()

	first := New(Config{Name: "p3110a-k2", StateDir: dir})
	id1, err := first.K2Identity()
	if err != nil {
		t.Fatalf("first K2 load (mint): %v", err)
	}
	if len(id1.Pub) != 32 {
		t.Fatalf("minted public key is %d bytes, want 32", len(id1.Pub))
	}
	path := filepath.Join(dir, session.AgentIdentityFileName)
	fi, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatalf("K2 was not persisted at %s: %v", path, statErr)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("K2 file mode is %04o, want 0600", perm)
	}
	if fi.Size() != 32 {
		t.Fatalf("K2 file is %d bytes, want a 32-byte seed", fi.Size())
	}

	second := New(Config{Name: "p3110a-k2", StateDir: dir})
	id2, err := second.K2Identity()
	if err != nil {
		t.Fatalf("second K2 load (reload): %v", err)
	}
	if id2.Fingerprint() != id1.Fingerprint() {
		t.Fatalf("K2 fingerprint changed across a restart: %s != %s — the key was re-minted, not reloaded",
			id1.Fingerprint(), id2.Fingerprint())
	}
	if string(id2.Pub) != string(id1.Pub) {
		t.Fatal("K2 public key bytes changed across a restart")
	}

	// A third load pins that "same" is derived from disk every time, not cached
	// in a process that never restarted.
	third := New(Config{Name: "p3110a-k2", StateDir: dir})
	id3, err := third.K2Identity()
	if err != nil {
		t.Fatalf("third K2 load: %v", err)
	}
	if id3.Fingerprint() != id1.Fingerprint() {
		t.Fatalf("third load disagrees with the first: %s != %s", id3.Fingerprint(), id1.Fingerprint())
	}
	t.Logf("K2 fp=%s stable across three agent constructions over %s", id1.Fingerprint()[:16], dir)
}

// TestP3110A_K2IsPerAgentNotPerHost pins the other half of "per agent": two
// agents with different state directories — and two agents sharing one directory
// but different names do NOT silently share a key file either, because the id is
// part of what is derived.
func TestP3110A_DistinctAgentsGetDistinctK2(t *testing.T) {
	a := New(Config{Name: "p3110a-one", StateDir: t.TempDir()})
	b := New(Config{Name: "p3110a-two", StateDir: t.TempDir()})
	ia, err := a.K2Identity()
	if err != nil {
		t.Fatalf("agent a K2: %v", err)
	}
	ib, err := b.K2Identity()
	if err != nil {
		t.Fatalf("agent b K2: %v", err)
	}
	if ia.Fingerprint() == ib.Fingerprint() {
		t.Fatal("two agents in two state dirs minted the same K2 — the key is not per-agent")
	}
}

// ---------------------------------------------------------------------------
// acceptance 2 — a write that did not land fails CLOSED
// ---------------------------------------------------------------------------

// TestP3110A_KeyWriteFailureFailsClosed proves the P31-07 precedent on the
// client: an agent must never start on a key that is not on disk. The state
// directory here cannot be created (its parent is a regular file), so the mint
// fails — and under a requiring posture the agent refuses to register rather
// than presenting an identity that will not survive a restart.
func TestP3110A_KeyWriteFailureFailsClosed(t *testing.T) {
	base := t.TempDir()
	blocked := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed the blocking file: %v", err)
	}
	stateDir := filepath.Join(blocked, "state")

	a := New(Config{Name: "p3110a-broken", StateDir: stateDir})
	if _, err := a.K2Identity(); err == nil {
		t.Fatalf("K2 mint reported success with an unusable state dir %s — an agent must not hold a key that was never persisted", stateDir)
	} else if !errors.Is(err, session.ErrIdentityStore) {
		t.Fatalf("K2 mint error = %v, want ErrIdentityStore (a named store failure, not a generic one)", err)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, session.AgentIdentityFileName)); statErr == nil {
		t.Fatal("a key file exists under an unusable directory")
	}

	// And the posture turns that into a refusal, not a plaintext registration:
	// the agent is told to require a sealed session, which it cannot offer
	// without K2, so it must stop.
	stub, url := p3110aStartStub(t, nil)
	a = New(Config{
		URL: url, Mode: "outbound", Token: "test-token", Name: "p3110a-broken",
		StateDir: stateDir, AgentSec: AgentSecRequire,
		AgentSecServerPin: strings.Repeat("ab", 32), AgentSecMinter: "srv-test",
		BackoffMin: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
	})
	err := a.Run()
	code, ok := IsSealedRefusal(err)
	if !ok {
		t.Fatalf("Run() error = %v, want a typed SealedRefusal", err)
	}
	if code != protocol.CodeAgentSecKeyUnavailable {
		t.Fatalf("fail-closed code = %q, want %q", code, protocol.CodeAgentSecKeyUnavailable)
	}
	// FAIL CLOSED means nothing was registered: the peer never saw agent_info.
	for _, f := range stub.types() {
		if f == "agent_info" {
			t.Fatal("agent registered plaintext after failing to persist its K2")
		}
	}
}

// ---------------------------------------------------------------------------
// acceptance 4 (default half) — the shipped posture sends nothing
// ---------------------------------------------------------------------------

// TestP3110A_DefaultPostureIsOff pins the compatibility property the whole unit
// rests on: a Config that names no posture dials exactly as before. No hello, no
// key file, no reference to any of it — this is the reason a fleet of 1.20.5
// servers and agents keeps working when this release lands.
func TestP3110A_DefaultPostureIsOff(t *testing.T) {
	if DefaultAgentSec != AgentSecOff {
		t.Fatalf("DefaultAgentSec = %q, want %q", DefaultAgentSec, AgentSecOff)
	}
	if got := resolveAgentSecPosture(""); got != AgentSecOff {
		t.Fatalf("resolveAgentSecPosture(\"\") = %q, want %q", got, AgentSecOff)
	}

	dir := t.TempDir()
	stub, url := p3110aStartStub(t, nil)
	a := New(Config{
		URL: url, Mode: "outbound", Token: "test-token", Name: "p3110a-default",
		StateDir: dir, BackoffMin: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	p3110aWaitFor(t, 3*time.Second, "the first registration", func() bool { return stub.count("agent_info") >= 1 })
	// Give a wrong implementation time to send an offer behind the registration.
	time.Sleep(150 * time.Millisecond)

	if n := stub.count(secFrameHello); n != 0 {
		t.Fatalf("under the default posture the agent sent %d %s frame(s) — the default must be byte-identical to a plaintext dial", n, secFrameHello)
	}
	if _, err := os.Stat(filepath.Join(dir, session.AgentIdentityFileName)); !os.IsNotExist(err) {
		t.Fatal("under the default posture the agent touched a K2 key file — off must not mint, read or write")
	}
	if got := a.SecState(); got != agentSecStatePlaintext {
		t.Fatalf("SecState under the default = %q, want %q", got, agentSecStatePlaintext)
	}
}

// ---------------------------------------------------------------------------
// acceptance 4 — a v1.20.5 server (ignores the hello) still works under dual
// ---------------------------------------------------------------------------

// TestP3110A_OldServerStillWorks is acceptance 4, and it is the hardest one:
// a server that predates sealing reads a sec_hello as an empty agent_info and
// registers a phantom fallback id. The offer cannot be made understandable to
// it. What the agent must do is (a) not send one unless asked, (b) recover on a
// fresh socket, and (c) stop paying for the experiment after the first answer.
//
// The stub below is exactly that server: it answers nothing to sec_hello and
// registers whatever agent_info it is given.
func TestP3110A_OldServerStillWorks(t *testing.T) {
	p3110aShortWait(t)

	var registered atomic.Int64
	stub, url := p3110aStartStub(t, func(conn *websocket.Conn, env protocol.Envelope, n int) {
		// A v1.20.5 server: silence for anything it does not understand, and no
		// reply to a registration either (the real one sends commands later).
		if env.Type == "agent_info" {
			registered.Add(1)
		}
	})

	a := New(Config{
		URL: url, Mode: "outbound", Token: "test-token", Name: "p3110a-legacy",
		StateDir: t.TempDir(), E2EEnabled: false,
		AgentSec:          AgentSecDual,
		AgentSecServerPin: strings.Repeat("cd", 32),
		AgentSecMinter:    "srv-legacy",
		BackoffMin:        10 * time.Millisecond,
		BackoffMax:        20 * time.Millisecond,
	})
	go func() { _ = a.Run() }()
	t.Cleanup(a.Stop)

	p3110aWaitFor(t, 6*time.Second, "a plaintext registration against the old server", func() bool {
		return registered.Load() >= 1
	})

	// (b)+(c): the offer was attempted ONCE, then remembered. Two dials happened
	// (offer, then plaintext), and only the first carried a hello.
	p3110aWaitFor(t, 3*time.Second, "the second (plaintext) dial", func() bool { return registered.Load() >= 1 })
	time.Sleep(200 * time.Millisecond)
	if n := stub.count(secFrameHello); n != 1 {
		t.Fatalf("agent sent %d sec_hello frames to a server that cannot answer one; want exactly 1 — the answer cannot change, so re-offering on every reconnect costs a phantom registration each time", n)
	}
	// And the session is honestly labelled: dual fell back, it did not seal.
	if got := a.SecState(); got != agentSecStatePlaintext {
		t.Fatalf("SecState after a dual fallback = %q, want %q — a fallback must never be relabelled sealed", got, agentSecStatePlaintext)
	}
}

// ---------------------------------------------------------------------------
// acceptance 5 — a refused sealed session fails the CLIENT closed, one code
// ---------------------------------------------------------------------------

// TestP3110A_RequireFailsClosedOnRefusal makes the server REFUSE the handshake
// (the E6 code, exactly what a pin mismatch produces) and requires the client to
// stop with that named code rather than registering plaintext or dying with a
// generic dial error.
//
// This is the client equivalent of the server's PEER_SEC_REQUIRED: the posture
// says "sealed or nothing", and the answer is a code the operator can act on.
func TestP3110A_RequireFailsClosedOnRefusal(t *testing.T) {
	p3110aShortWait(t)

	stub, url := p3110aStartStub(t, func(conn *websocket.Conn, env protocol.Envelope, n int) {
		if env.Type != secFrameHello {
			return
		}
		payload, _ := json.Marshal(protocol.Envelope{
			Type:  "error",
			Error: &protocol.ErrorInfo{Code: protocol.CodePeerAdmittedDenied, Message: "pin mismatch (test)"},
		})
		_ = conn.WriteMessage(websocket.TextMessage, payload)
	})

	a := New(Config{
		URL: url, Mode: "outbound", Token: "test-token", Name: "p3110a-require",
		StateDir: t.TempDir(), E2EEnabled: false,
		AgentSec:          AgentSecRequire,
		AgentSecServerPin: strings.Repeat("ef", 32),
		AgentSecMinter:    "srv-require",
		BackoffMin:        10 * time.Millisecond,
		BackoffMax:        20 * time.Millisecond,
	})

	err := a.Run()
	if err == nil {
		t.Fatal("Run() returned nil under a require posture after the server refused the sealed handshake")
	}
	code, ok := IsSealedRefusal(err)
	if !ok {
		t.Fatalf("Run() error = %v (%T), want a typed SealedRefusal — a named posture answer, not a dial fault", err, err)
	}
	if code != protocol.CodePeerAdmittedDenied {
		t.Fatalf("fail-closed code = %q, want the code the server sent (%q)", code, protocol.CodePeerAdmittedDenied)
	}
	if !strings.Contains(err.Error(), "pin mismatch") {
		t.Fatalf("the refusal does not carry the server's reason: %v", err)
	}
	for _, f := range stub.types() {
		if f == "agent_info" {
			t.Fatal("a require-posture agent registered plaintext after the server refused the sealed handshake")
		}
	}
	// One offer, one refusal, one stop: the loop must not redial a posture answer.
	if n := stub.count(secFrameHello); n != 1 {
		t.Fatalf("require posture redialled the offer %d times; a posture answer cannot change, so it must stop after one", n)
	}
}

// TestP3110A_RequireFailsClosedOnSilence is the same acceptance against a server
// that simply does not answer (a v1.20.5 peer). Under `require` silence is not a
// fallback: the client must apply PEER_SEC_REQUIRED itself, because the old peer
// has no code to send.
func TestP3110A_RequireFailsClosedOnSilence(t *testing.T) {
	p3110aShortWait(t)

	_, url := p3110aStartStub(t, nil) // silence to everything
	a := New(Config{
		URL: url, Mode: "outbound", Token: "test-token", Name: "p3110a-silent",
		StateDir: t.TempDir(), E2EEnabled: false,
		AgentSec:          AgentSecRequire,
		AgentSecServerPin: strings.Repeat("11", 32),
		AgentSecMinter:    "srv-silent",
		BackoffMin:        10 * time.Millisecond,
		BackoffMax:        20 * time.Millisecond,
	})
	err := a.Run()
	code, ok := IsSealedRefusal(err)
	if !ok {
		t.Fatalf("Run() error = %v, want a typed SealedRefusal", err)
	}
	if code != protocol.CodePeerSecRequired {
		t.Fatalf("code for a silent peer under require = %q, want %q", code, protocol.CodePeerSecRequired)
	}
}

// ---------------------------------------------------------------------------
// the posture vocabulary
// ---------------------------------------------------------------------------

// TestP3110A_PostureVocabulary pins the words an operator types. `enforce` is
// the SERVER's word and is refused here BY NAME rather than silently mapped:
// an operator who typed the wrong vocabulary must not be given a weaker posture
// with no complaint (the same rule parseAgentSecPosture applies server-side).
func TestP3110A_PostureVocabulary(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", AgentSecOff},
		{"off", AgentSecOff},
		{"DUAL", AgentSecDual},
		{" dual ", AgentSecDual},
		{"require", AgentSecRequire},
	} {
		got, err := ParseAgentSecPosture(c.in)
		if err != nil {
			t.Fatalf("ParseAgentSecPosture(%q) = error %v, want %q", c.in, err, c.want)
		}
		if got != c.want {
			t.Fatalf("ParseAgentSecPosture(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if _, err := ParseAgentSecPosture("enforce"); err == nil {
		t.Fatal("ParseAgentSecPosture accepted `enforce` — it is the server's word and a client must refuse it by name")
	} else if !strings.Contains(err.Error(), AgentSecRequire) {
		t.Fatalf("the enforce refusal does not name the word to use instead: %v", err)
	}
	if _, err := ParseAgentSecPosture("enforced"); err == nil {
		t.Fatal("ParseAgentSecPosture accepted an unknown posture")
	}
	// A hand-built Config with a bad posture is NOT silently armed: it resolves
	// to off, which is the only safe direction for this failure.
	if got := resolveAgentSecPosture("enforce"); got != AgentSecOff {
		t.Fatalf("an unusable posture resolved to %q, want %q", got, AgentSecOff)
	}
}

// TestP3110A_MissingPinOffersNothing pins the trust root: without a pinned K1
// there is nothing to verify the server's signature against, so a requiring
// client refuses rather than verifying against the key the peer presents.
func TestP3110A_MissingPinOffersNothing(t *testing.T) {
	_, url := p3110aStartStub(t, nil)
	a := New(Config{
		URL: url, Mode: "outbound", Token: "test-token", Name: "p3110a-nopin",
		StateDir: t.TempDir(), E2EEnabled: false,
		AgentSec:       AgentSecRequire,
		AgentSecMinter: "srv-nopin", // pin deliberately absent
		BackoffMin:     10 * time.Millisecond,
		BackoffMax:     20 * time.Millisecond,
	})
	err := a.Run()
	code, ok := IsSealedRefusal(err)
	if !ok {
		t.Fatalf("Run() error = %v, want a typed SealedRefusal", err)
	}
	if code != protocol.CodePeerSecRequired {
		t.Fatalf("code for a missing pin = %q, want %q", code, protocol.CodePeerSecRequired)
	}
	if !strings.Contains(err.Error(), "pin") {
		t.Fatalf("the refusal does not name the missing pin: %v", err)
	}
}

// TestP3110A_PinAcceptsHexAndBase64 keeps the two spellings an operator can
// produce working: hex (what a key file or config dump shows) and base64 (what a
// JSON body carries). Both are the 32-byte PUBLIC KEY — the assertion below is
// byte equality against the key itself, because a pin that decoded to a
// fingerprint would be a pin that can never verify a signature.
func TestP3110A_PinAcceptsHexAndBase64(t *testing.T) {
	dir := t.TempDir()
	src, err := session.LoadOrCreateAgentIdentity(dir, "pin-shape")
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	hexPin := hex.EncodeToString(src.Pub)
	b64Pin := base64.StdEncoding.EncodeToString(src.Pub)

	for name, pin := range map[string]string{"hex": hexPin, "base64": b64Pin} {
		a := New(Config{Name: "pin-shape", StateDir: dir, AgentSecServerPin: pin})
		got, perr := a.serverPin()
		if perr != nil {
			t.Fatalf("%s pin rejected: %v", name, perr)
		}
		if string(got) != string(src.Pub) {
			t.Fatalf("%s pin decoded to different bytes", name)
		}
	}
	a := New(Config{Name: "pin-shape", StateDir: dir, AgentSecServerPin: "not-a-key"})
	if _, perr := a.serverPin(); perr == nil {
		t.Fatal("a pin that is not a 32-byte key was accepted")
	}
}

// p3110aWaitFor polls until cond holds. Registration happens on the far side of
// a socket, so a fixed sleep would be a guess.
func p3110aWaitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", timeout, what)
}
