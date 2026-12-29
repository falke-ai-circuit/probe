package server

// P31-13 — builder minting after registry: the enrollment CARRIES the agent's K2.
//
// The gap this unit closes, in P31-10A's own words: "K2 provenance is the agent's
// own first run, not a server-issued enrollment record." An agent held a durable
// K2, and the server learned it only at handshake time — so P31-06's
// "pinning happens at peer-create, never at first contact" could not hold on the
// FIRST dial: the pin table had one production writer (SetAgentSecPin, the D14
// operator act) and an agent nobody had typed in was refused with ErrNoPin.
// Pinned-before-dial was therefore an operator's diligence, not a property.
//
// The cells below drive the two production surfaces and nothing else:
//
//	TestP3113_EnrolledK2IsPinnedBeforeFirstDial   acceptance 1: enrol over
//	                                              POST /api/v1/enroll, then dial a
//	                                              REAL agent with NO
//	                                              SetAgentSecPin anywhere, and the
//	                                              session seals on the first try
//	TestP3113_ReEnrollDoesNotRotate               acceptance 2: same key is
//	                                              idempotent, a different key is
//	                                              ENROLL_K2_MISMATCH and the
//	                                              recorded binding is unchanged
//	TestP3113_LegacyAgentStillEnrolls             acceptance 3 + 5: v1.20.5 shape
//	                                              enrols, registers, reports
//	                                              plaintext; the K2 fields are
//	                                              absent rather than false
//	TestP3113_UnpersistableK2FailsClosed          acceptance 4: no store dir = 500
//	                                              and NO binding, no in-memory-only
//	                                              identity
//	TestP3113_BindingSurvivesRestart              durability: a second Server over
//	                                              the same store directory adopts
//	                                              the binding with no re-enrol
//	TestP3113_NoEnrollmentRecordStillRefusesNoPin the negative that keeps the
//	                                              unit from becoming TOFU: an agent
//	                                              that never enrolled is still
//	                                              refused, exactly as before
//
// What is NOT claimed here: that a server-issued certificate is used for mTLS on
// this socket (the cert half is unchanged and out of scope), and that the K2 is
// rotated on demand (it deliberately is not — see the mismatch cell).

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/falke-ai-circuit/probe/internal/agent"
	"github.com/falke-ai-circuit/probe/internal/protocol"
	"github.com/falke-ai-circuit/probe/internal/session"
)

// p3113Server is p3110Server with a store directory chosen by the caller, so
// agent_k2_bindings.json resolves beside registry.json exactly as it does in
// production and a second Server can be built over the same directory.
func p3113Server(t *testing.T, dir string) (*Server, *httptest.Server, func()) {
	t.Helper()
	t.Setenv("PROBE_SERVERS_DB", filepath.Join(dir, "servers.json"))
	srv := NewServer("", "test-token", filepath.Join(dir, "registry.json"))
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	ts := httptest.NewServer(srv.mux)
	return srv, ts, func() {
		ts.Close()
		srv.registry.Stop()
	}
}

// p3113Enroll posts an enrolment the way the agent does, and returns the decoded
// response plus the raw recorder. k2Pub "" is the v1.20.5 shape.
func p3113Enroll(t *testing.T, srv *Server, token, k2Pub string) (EnrollResponse, *httptest.ResponseRecorder) {
	t.Helper()
	body, _ := json.Marshal(EnrollRequest{Token: token, AgentK2Pub: k2Pub})
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/enroll", bytes.NewReader(body)))
	var apiResp APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &apiResp); err != nil {
		t.Fatalf("enroll response is not a v1 envelope: %v (%s)", err, rec.Body.String())
	}
	if !apiResp.OK {
		return EnrollResponse{}, rec
	}
	dataBytes, _ := json.Marshal(apiResp.Data)
	var out EnrollResponse
	if err := json.Unmarshal(dataBytes, &out); err != nil {
		t.Fatalf("decode enroll data: %v", err)
	}
	return out, rec
}

// p3113Token mints an enrolment token naming agentName, over the real manager.
func p3113Token(t *testing.T, srv *Server, agentName string) string {
	t.Helper()
	et, err := srv.enrollment.CreateToken(agentName, time.Hour)
	if err != nil {
		t.Fatalf("CreateToken(%q): %v", agentName, err)
	}
	return et.Token
}

// p3113Agent builds a production agent under a requiring posture. It pins the
// server's K1 (a client must pin; that half is P31-10A's) and NOTHING pins the
// agent's own K2 — that is the whole point of every cell here.
func p3113Agent(t *testing.T, ts *httptest.Server, stateDir, name, serverPin string) *agent.Agent {
	t.Helper()
	a := agent.New(agent.Config{
		URL:               p3110WSURL(ts),
		Mode:              "outbound",
		Token:             "test-token",
		Name:              name,
		StateDir:          stateDir,
		E2EEnabled:        false,
		AgentSec:          agent.AgentSecRequire,
		AgentSecServerPin: serverPin,
		AgentSecMinter:    "srv-p3113",
		BackoffMin:        20 * time.Millisecond,
		BackoffMax:        60 * time.Millisecond,
	})
	return a
}

// p3113AgentDual is p3113Agent under the FALLING-BACK posture, for the cell
// that must observe what a refusal did not do. It is a separate helper rather
// than a mutate-parameter so the posture a cell runs under is visible at its
// call site.
func p3113AgentDual(t *testing.T, ts *httptest.Server, stateDir, name, serverPin string) *agent.Agent {
	t.Helper()
	return agent.New(agent.Config{
		URL:               p3110WSURL(ts),
		Mode:              "outbound",
		Token:             "test-token",
		Name:              name,
		StateDir:          stateDir,
		E2EEnabled:        false,
		AgentSec:          agent.AgentSecDual,
		AgentSecServerPin: serverPin,
		AgentSecMinter:    "srv-p3113",
		BackoffMin:        20 * time.Millisecond,
		BackoffMax:        60 * time.Millisecond,
	})
}

// p3113Quiesce stops the agent and WAITS for the server to see it go before the
// test tears down the store directory.
//
// Why this exists, measured: with a bare t.Cleanup(a.Stop) the defer order put
// the httptest server's Close and the registry Stop AHEAD of the agent's Stop, so
// the arrival goroutine was still unregistering (and persisting registry.json)
// while t.TempDir() was removing the directory — "unlinkat …: directory not
// empty", an intermittently red cell whose product behaviour was correct. A
// flake in the teardown is indistinguishable from a flake in the pin gate to
// everyone who reads the suite later, so it is fixed at the source.
func p3113Quiesce(t *testing.T, srv *Server, a *agent.Agent) {
	t.Helper()
	a.Stop()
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

// p3113ServerDual is p3113Server with the sealing posture armed, which is the
// prerequisite of every cell that dials a real agent.
func p3113ServerDual(t *testing.T, dir string) (*Server, *httptest.Server, func()) {
	t.Helper()
	srv, ts, cleanup := p3113Server(t, dir)
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		cleanup()
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	return srv, ts, cleanup
}

// p3113ServerK1 is the K1 the server will sign sec_sealed with, read from the
// same call the handshake makes.
func p3113ServerK1(t *testing.T, srv *Server) session.Identity {
	t.Helper()
	k1, err := srv.serverK1Identity()
	if err != nil {
		t.Fatalf("server K1: %v", err)
	}
	return k1
}

// ---------------------------------------------------------------------------
// acceptance 1 — enrolled K2 is pinned BEFORE the first sealed dial
// ---------------------------------------------------------------------------

// TestP3113_EnrolledK2IsPinnedBeforeFirstDial is the unit's acceptance cell.
//
// The order in this test is the property: ENROL (which records the binding),
// then a real agent dials, then the session is read. There is no SetAgentSecPin
// call in this test at all — if the enrolled binding were not adopted, the pin
// gate would answer ErrNoPin and the session would stay plaintext, which is what
// this cell would report as a failure with the state it actually observed.
func TestP3113_EnrolledK2IsPinnedBeforeFirstDial(t *testing.T) {
	dir := t.TempDir()
	srv, ts, cleanup := p3113Server(t, dir)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	serverPin := hex.EncodeToString(p3113ServerK1(t, srv).Pub)

	const name = "p3113-enrolled"
	a := p3113Agent(t, ts, t.TempDir(), name, serverPin)
	k2, err := a.K2Identity()
	if err != nil {
		t.Fatalf("agent K2: %v", err)
	}

	// The enrolment the agent performs, against the REAL handler.
	res, err := a.EnrollK2(ts.URL, p3113Token(t, srv, name))
	if err != nil {
		t.Fatalf("EnrollK2: %v", err)
	}
	if !res.K2Registered {
		t.Fatalf("enrolment did not register the K2 (response registered=%v fp=%q) — the server answered the v1.20.5 shape", res.K2Registered, res.K2FP)
	}
	if res.K2FP != k2Fingerprint(k2.Pub) {
		t.Fatalf("server recorded fp %s, agent holds fp %s", res.K2FP, k2Fingerprint(k2.Pub))
	}

	// THE PRECONDITION, asserted so the cell cannot pass for the wrong reason:
	// nothing has pinned this agent by the operator act, and the pin the gate
	// will verify against is the enrolled one.
	if _, err := srv.secLedgerOf().pins.Lookup(name); err == nil {
		t.Fatal("the operator pin table already holds this agent before the dial — the cell would prove the old path")
	}
	enrolled, ok := srv.k2bindings.Lookup(name)
	if !ok || !bytes.Equal(enrolled, k2.Pub) {
		t.Fatal("no enrolled binding for the agent before the dial — the server does not hold the pin it is about to check")
	}

	// FIRST SEALED DIAL. No SetAgentSecPin anywhere in this test.
	go func() { _ = a.Run() }()
	t.Cleanup(func() { p3113Quiesce(t, srv, a) })
	p2104Wait(t, "the sealed registration", func() bool { return p2104RegistryHas(srv, name) })

	// Wait for the state the cell asserts, not merely for the registry row.
	//
	// MEASURED RACE (not a product defect): server_ws.go registers the agent id
	// (:489) BEFORE it publishes the transport (:492/:524), and AgentSecState
	// answers "sealed" only when BOTH the negotiated record and a live conn
	// exist — by design, so a record whose socket died can never promote a row.
	// Reading the label the instant the registry row appears therefore samples
	// the window between those two writes and reports plaintext for a session
	// that WAS sealed (the log for the failing run shows "sealed session
	// negotiated" and "agent connected"). The honest cell waits for the terminal
	// state with a bound, then asserts it.
	p2104Wait(t, "the server to record sec_state=sealed", func() bool {
		return srv.AgentSecState(name) == AgentSecStateSealed
	})

	if got := srv.AgentSecState(name); got != AgentSecStateSealed {
		t.Fatalf("server sec_state = %q after enrolling and dialling, want %q — the enrolled K2 was not adopted as the pin, so the first dial was refused", got, AgentSecStateSealed)
	}
	if got := a.SecState(); got != "sealed" {
		t.Fatalf("agent SecState = %q, want \"sealed\"", got)
	}
	// The adoption is what happened, and it is inspectable: the pin now in force
	// IS the enrolled key, not the presented-key shortcut.
	pinned, err := srv.secLedgerOf().pins.Lookup(name)
	if err != nil {
		t.Fatalf("pin lookup after a sealed session: %v", err)
	}
	if !bytes.Equal(pinned, k2.Pub) {
		t.Fatalf("pin in force fp %s != enrolled K2 fp %s", k2Fingerprint(pinned), k2Fingerprint(k2.Pub))
	}
}

// ---------------------------------------------------------------------------
// acceptance 2 — re-enrolment does not rotate
// ---------------------------------------------------------------------------

// TestP3113_ReEnrollDoesNotRotate proves both halves of the idempotency rule:
// the SAME key re-enrols as a no-op (and does not consume the operator's
// attention), and a DIFFERENT key is refused with the named code while the
// recorded binding stays exactly what it was.
//
// The refusal half is the one that matters: a silent rotation here would break
// every pin the operator derived from this record, and the agent would find out
// at its next dial as an ErrPinnedKeyMismatch it cannot explain.
func TestP3113_ReEnrollDoesNotRotate(t *testing.T) {
	dir := t.TempDir()
	srv, _, cleanup := p3113Server(t, dir)
	defer cleanup()

	const name = "p3113-idempotent"
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ident, err := session.NewIdentity(name, seed)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(ident.Pub)

	first, rec := p3113Enroll(t, srv, p3113Token(t, srv, name), pubB64)
	if rec.Code != http.StatusCreated {
		t.Fatalf("first enrol: status %d (%s)", rec.Code, rec.Body.String())
	}
	if !first.AgentK2Registered || first.AgentK2FP != k2Fingerprint(ident.Pub) {
		t.Fatalf("first enrol registered=%v fp=%q, want true/%s", first.AgentK2Registered, first.AgentK2FP, k2Fingerprint(ident.Pub))
	}

	// SAME key, fresh token (a reinstall of the same install, a retried enrol).
	same, rec := p3113Enroll(t, srv, p3113Token(t, srv, name), pubB64)
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-enrol with the SAME key: status %d (%s) — an idempotent re-enrol must succeed", rec.Code, rec.Body.String())
	}
	if same.AgentK2FP != first.AgentK2FP {
		t.Fatalf("re-enrol changed the fingerprint %s -> %s", first.AgentK2FP, same.AgentK2FP)
	}

	// DIFFERENT key: refused by name, and NOT adopted.
	otherSeed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(otherSeed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	other, err := session.NewIdentity(name, otherSeed)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	tokenForRefusal := p3113Token(t, srv, name)
	_, rec = p3113Enroll(t, srv, tokenForRefusal, base64.StdEncoding.EncodeToString(other.Pub))
	if rec.Code != http.StatusConflict {
		t.Fatalf("re-enrol with a DIFFERENT key: status %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	var apiErr APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil || apiErr.Error == nil {
		t.Fatalf("refusal is not a v1 error envelope: %s", rec.Body.String())
	}
	if apiErr.Error.Code != protocol.CodeEnrollK2Mismatch {
		t.Fatalf("refusal code = %q, want %q", apiErr.Error.Code, protocol.CodeEnrollK2Mismatch)
	}

	// The recorded binding is UNCHANGED — the pinned key still matches.
	stillPinned, ok := srv.k2bindings.Lookup(name)
	if !ok {
		t.Fatal("the binding disappeared after a refused rotation")
	}
	if !bytes.Equal(stillPinned, ident.Pub) {
		t.Fatalf("binding rotated to fp %s after a REFUSED enrol (recorded was fp %s) — the refusal did not protect the pin",
			k2Fingerprint(stillPinned), k2Fingerprint(ident.Pub))
	}

	// And the refused enrolment did not burn its token: a refusal the operator
	// cannot retry is indistinguishable from an outage.
	if _, verr := srv.enrollment.ValidateToken(tokenForRefusal); verr != nil {
		t.Fatalf("the token used for the refused enrol is no longer valid (%v) — a refusal must be retryable", verr)
	}
}

// ---------------------------------------------------------------------------
// acceptance 3 + 5 — a v1.20.5-shaped agent still enrols and connects
// ---------------------------------------------------------------------------

// TestP3113_LegacyAgentStillEnrolls is the compatibility cell, and it checks the
// WIRE SHAPE rather than a decode: the request is byte-for-byte what v1.20.5
// sends (token only), the response is 201 with the five original fields intact,
// and the K2 fields are ABSENT from the JSON — not present-and-false. A client
// that predates this unit must not be able to tell it landed.
//
// It then drives a real agent with no AgentSec posture (off) through the same
// server and asserts it registers and is reported plaintext, which is the other
// half of acceptance 3.
func TestP3113_LegacyAgentStillEnrolls(t *testing.T) {
	dir := t.TempDir()
	srv, ts, cleanup := p3113Server(t, dir)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}

	const name = "p3113-legacy"
	// v1.20.5 request body: exactly one field.
	body := []byte(`{"token":"` + p3113Token(t, srv, name) + `"}`)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/enroll", bytes.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("legacy enrol: status %d (%s)", rec.Code, rec.Body.String())
	}

	var envelope struct {
		OK   bool                   `json:"ok"`
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, required := range []string{"agent_id", "certificate", "private_key", "server_ca"} {
		if v, ok := envelope.Data[required]; !ok || v == "" {
			t.Fatalf("legacy enrol response is missing %q — the certificate half must be unchanged", required)
		}
	}
	for _, forbidden := range []string{"agent_k2_registered", "agent_k2_fp"} {
		if _, present := envelope.Data[forbidden]; present {
			t.Fatalf("legacy enrol response carries %q — the K2 fields must be OMITTED when no K2 was presented, not false", forbidden)
		}
	}
	if srv.k2bindings.Len() != 0 {
		t.Fatalf("a legacy enrolment recorded %d K2 binding(s) — no key was presented, so nothing may be recorded", srv.k2bindings.Len())
	}

	// The agent itself, v1.20.5 posture (no AgentSec at all): registers, and is
	// honestly labelled plaintext. Its state dir is retained so the "off touches
	// no key" assertion below names a real path.
	stateDir := t.TempDir()
	legacy := agent.New(agent.Config{
		URL:        p3110WSURL(ts),
		Mode:       "outbound",
		Token:      "test-token",
		Name:       name,
		StateDir:   stateDir,
		E2EEnabled: false,
		BackoffMin: 20 * time.Millisecond,
		BackoffMax: 60 * time.Millisecond,
	})
	go func() { _ = legacy.Run() }()
	t.Cleanup(func() { p3113Quiesce(t, srv, legacy) })
	p2104Wait(t, "the legacy registration", func() bool { return p2104RegistryHas(srv, name) })
	if got := srv.AgentSecState(name); got != AgentSecStatePlaintext {
		t.Fatalf("legacy agent sec_state = %q, want %q", got, AgentSecStatePlaintext)
	}
	// And no key file was minted for it: off must touch nothing (P31-10A's cell,
	// re-asserted here because this unit could have broken it by enrolling early).
	if _, err := os.Stat(filepath.Join(stateDir, session.AgentIdentityFileName)); !os.IsNotExist(err) {
		t.Fatal("the legacy agent minted a K2 — the default posture must stay byte-identical")
	}
}

// ---------------------------------------------------------------------------
// acceptance 4 — a K2 that cannot be persisted fails closed
// ---------------------------------------------------------------------------

// TestP3113_UnpersistableK2FailsClosed builds a Server with NO store directory
// (the memory-only shape NewServer("", token, "") produces) and enrols a K2
// against it. The handler must refuse with ENROLL_K2_NOT_PERSISTED, record
// nothing, and leave the token spendable — the alternative, keeping the binding
// in memory, is the in-memory-only identity P31-10A refuses on the agent side
// and this unit refuses on the server side.
func TestP3113_UnpersistableK2FailsClosed(t *testing.T) {
	srv := NewServer("", "test-token", "")
	srv.mux = http.NewServeMux()
	srv.registerRoutes()
	defer srv.registry.Stop()

	const name = "p3113-unpersistable"
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ident, err := session.NewIdentity(name, seed)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	token := p3113Token(t, srv, name)
	_, rec := p3113Enroll(t, srv, token, base64.StdEncoding.EncodeToString(ident.Pub))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("enrol with no store dir: status %d, want 500 (%s)", rec.Code, rec.Body.String())
	}
	var apiErr APIResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil || apiErr.Error == nil {
		t.Fatalf("refusal is not a v1 error envelope: %s", rec.Body.String())
	}
	if apiErr.Error.Code != "ENROLL_K2_NOT_PERSISTED" {
		t.Fatalf("refusal code = %q, want ENROLL_K2_NOT_PERSISTED", apiErr.Error.Code)
	}
	if srv.k2bindings.Len() != 0 {
		t.Fatalf("a refused enrolment left %d binding(s) in memory", srv.k2bindings.Len())
	}
	if _, verr := srv.enrollment.ValidateToken(token); verr != nil {
		t.Fatalf("the refused enrolment burned its token (%v)", verr)
	}
}

// ---------------------------------------------------------------------------
// durability — the binding outlives the process that recorded it
// ---------------------------------------------------------------------------

// TestP3113_BindingSurvivesRestart is why the store is a FILE. A second Server
// over the same store directory must already know the K2 — with no enrolment
// against it — because an in-memory binding would make the next boot's
// re-enrolment look like a first enrolment and silently rotate a pinned key.
func TestP3113_BindingSurvivesRestart(t *testing.T) {
	dir := t.TempDir()

	const name = "p3113-durable"
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	ident, err := session.NewIdentity(name, seed)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(ident.Pub)

	srv1, _, cleanup1 := p3113Server(t, dir)
	if _, rec := p3113Enroll(t, srv1, p3113Token(t, srv1, name), pubB64); rec.Code != http.StatusCreated {
		t.Fatalf("enrol: status %d (%s)", rec.Code, rec.Body.String())
	}
	cleanup1()

	// The document is on disk, at the path the server says it uses, with the
	// key in it — read as bytes, not through the store we are about to test.
	path := srv1.AgentK2BindingsPath()
	if path == "" {
		t.Fatal("no store dir configured, so this cell would prove nothing")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("binding document %s: %v", path, err)
	}
	if !strings.Contains(string(raw), pubB64) {
		t.Fatalf("binding document does not contain the enrolled key: %s", raw)
	}

	srv2, _, cleanup2 := p3113Server(t, dir)
	defer cleanup2()
	if err := srv2.k2LoadErr; err != nil {
		t.Fatalf("second server failed to load the binding document: %v", err)
	}
	got, ok := srv2.k2bindings.Lookup(name)
	if !ok {
		t.Fatal("the second server holds no binding — the record did not survive the process")
	}
	if !bytes.Equal(got, ident.Pub) {
		t.Fatalf("reloaded binding fp %s != enrolled fp %s", k2Fingerprint(got), k2Fingerprint(ident.Pub))
	}

	// And the loaded record still REFUSES a rotation, which is the property the
	// durability exists for.
	_, rec := p3113Enroll(t, srv2, p3113Token(t, srv2, name), base64.StdEncoding.EncodeToString(ident.Pub))
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-enrol of the SAME key after a restart: status %d (%s)", rec.Code, rec.Body.String())
	}
	otherSeed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(otherSeed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	other, err := session.NewIdentity(name, otherSeed)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	_, rec = p3113Enroll(t, srv2, p3113Token(t, srv2, name), base64.StdEncoding.EncodeToString(other.Pub))
	if rec.Code != http.StatusConflict {
		t.Fatalf("rotation after restart: status %d, want 409 — a reloaded binding must still refuse", rec.Code)
	}
}

// ---------------------------------------------------------------------------
// the negative — this unit is not trust-on-first-use
// ---------------------------------------------------------------------------

// TestP3113_NoEnrollmentRecordStillRefusesNoPin keeps the unit honest. Adopting
// an enrolled binding removes the need for SetAgentSecPin; it must NOT remove the
// need for a binding. An agent that never enrolled has no record, so the pin gate
// answers ErrNoPin exactly as it did before this unit and NO sealed session is
// recorded. Without this cell, "adopt the presented key when none is pinned"
// would pass every positive above and be TOFU.
//
// Under `dual` the pin gate refuses the offer with PEER_ADMITTED_DENIED and,
// since P32-09F F3, the agent FAILS CLOSED: no plaintext fallback registration,
// no sealed session, nothing enters the pin table. That is the honest
// observable: the refusal is about the KEY, not the link.
func TestP3113_NoEnrollmentRecordStillRefusesNoPin(t *testing.T) {
	dir := t.TempDir()
	srv, ts, cleanup := p3113Server(t, dir)
	defer cleanup()
	if err := srv.SetAgentSec(AgentSecDual); err != nil {
		t.Fatalf("SetAgentSec(dual): %v", err)
	}
	serverPin := hex.EncodeToString(p3113ServerK1(t, srv).Pub)

	const name = "p3113-never-enrolled"
	// Posture is dual for this cell only: the agent must survive the refusal so
	// the cell can read what the refusal did NOT do (no sealed record, no pin).
	a := p3113AgentDual(t, ts, t.TempDir(), name, serverPin)
	if _, err := a.K2Identity(); err != nil {
		t.Fatalf("agent K2: %v", err)
	}
	// No EnrollK2, no SetAgentSecPin.
	done := make(chan error, 1)
	go func() { done <- a.Run() }()
	t.Cleanup(func() { p3113Quiesce(t, srv, a) })
	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("agent with no enrollment record kept running after the sealed refusal; want FAIL CLOSED")
	}
	if runErr == nil {
		t.Fatal("Run() returned nil: an unpinned, unenrolled agent must not fall back to plaintext")
	}
	code, ok := agent.IsSealedRefusal(runErr)
	if !ok {
		t.Fatalf("run error = %v (%T), want a typed sealed refusal", runErr, runErr)
	}
	if code != protocol.CodePeerAdmittedDenied {
		t.Fatalf("refusal code = %q, want %q", code, protocol.CodePeerAdmittedDenied)
	}
	if p2104RegistryHas(srv, name) {
		t.Fatal("an agent with no enrollment record was admitted in plaintext")
	}
	if got := srv.AgentSecState(name); got == AgentSecStateSealed {
		t.Fatalf("sec_state = %q for an agent with NO enrollment record, want not sealed — the handshake sealed against a key nobody recorded", got)
	}
	srv.sec.mu.RLock()
	_, recorded := srv.sec.sealed[name]
	srv.sec.mu.RUnlock()
	if recorded {
		t.Fatal("a refused offer left a sealed session record for an agent with no enrollment record")
	}
	if _, err := srv.secLedgerOf().pins.Lookup(name); err == nil {
		t.Fatal("an agent with no enrollment record and no operator pin ended up in the pin table — that is trust-on-first-use")
	}
	if srv.k2bindings.Len() != 0 {
		t.Fatalf("%d binding(s) recorded for an agent that never enrolled", srv.k2bindings.Len())
	}
}
