package server

// P31-159: the sensor enable path stores a caller-supplied name. Before this
// unit it wrote a.Sensors[r.PathValue("name")] with no catalog lookup, so any
// string became an assignment no agent could ever read. These cells pin the
// server-side check against the agent sensor registry (agent.HasSensor) plus
// the deliberate asymmetry on disable.

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/agent"
)

// newSensorTestServer builds a server with token auth and a real sensor
// assignment store under a temp dir; routes are the production v1 set.
func newSensorTestServer(t *testing.T) *Server {
	t.Helper()
	srv := &Server{token: "test-token", requireAPIAuth: true}
	srv.sensorAssign = NewSensorAssignmentManager(filepath.Join(t.TempDir(), "sensors.json"))
	srv.mux = http.NewServeMux()
	srv.registerV1Routes()
	return srv
}

// sensorPost issues an authenticated POST as the UI would (the client encodes
// the name segment — web/src/api/client.ts enableSensor).
func sensorPost(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest("POST", path, nil)
	} else {
		r = httptest.NewRequest("POST", path, strings.NewReader(body))
	}
	r.Header.Set("Authorization", "Bearer test-token")
	r.Header.Set("Content-Type", "application/json")
	srv.mux.ServeHTTP(rec, r)
	return rec
}

// wantSensorRefusal asserts the v1 refusal shape for an unknown sensor name
// and returns the decoded error. (The package already has decodeAPIError;
// this adds the status/code/message assertions these cells need.)
func wantSensorRefusal(t *testing.T, rec *httptest.ResponseRecorder, mustName string) *APIError {
	t.Helper()
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	resp := decodeAPIError(t, rec)
	if resp.OK {
		t.Fatalf("ok=true on a refusal: %s", rec.Body.String())
	}
	if resp.Error == nil {
		t.Fatalf("expected an error object, got %s", rec.Body.String())
	}
	if resp.Error.Code != "BAD_REQUEST" {
		t.Errorf("expected code BAD_REQUEST, got %q", resp.Error.Code)
	}
	if !strings.Contains(resp.Error.Message, mustName) {
		t.Errorf("error message must name the offending sensor %q, got %q", mustName, resp.Error.Message)
	}
	return resp.Error
}

// sensorPut issues an authenticated PUT of a whole assignment, the way the
// UI's setAgentSensors does (web/src/api/client.ts) — note that the client
// sends the map unencoded: the keys are JSON object keys, not path segments.
func sensorPut(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("PUT", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer test-token")
	r.Header.Set("Content-Type", "application/json")
	srv.mux.ServeHTTP(rec, r)
	return rec
}

// sensorStateSnapshot deep-copies an agent's stored assignment. A cell that
// asserts "the stored map is unchanged" must compare a value, not a pointer:
// Assignment.Get returns the live *SensorAssignment, so a shallow copy would
// pass even if the handler mutated the map in place.
func sensorStateSnapshot(t *testing.T, srv *Server, agentID string) map[string]SensorState {
	t.Helper()
	out := make(map[string]SensorState)
	for name, st := range srv.sensorAssign.Get(agentID).Sensors {
		cp := SensorState{Enabled: st.Enabled}
		if st.Args != nil {
			cp.Args = make(map[string]string, len(st.Args))
			for k, v := range st.Args {
				cp.Args[k] = v
			}
		}
		out[name] = cp
	}
	return out
}

// Cell (a): a name the server does not know is refused with 400, the body
// names it, and the stored map is untouched.
func TestP31159_SensorEnableRejectsUnknownName(t *testing.T) {
	srv := newSensorTestServer(t)
	const agentID = "agent-a"
	const junk = "definitely_not_a_sensor"

	if err := srv.sensorAssign.Set(&SensorAssignment{
		AgentID: agentID,
		Sensors: map[string]SensorState{"memory_stats": {Enabled: true}},
	}); err != nil {
		t.Fatalf("seed assignment: %v", err)
	}

	rec := sensorPost(t, srv, "/api/v1/agents/"+agentID+"/sensors/"+junk+"/enable", `{"args":{}}`)
	wantSensorRefusal(t, rec, junk)

	got := srv.sensorAssign.Get(agentID)
	if len(got.Sensors) != 1 {
		t.Fatalf("map changed: want 1 entry, got %d (%v)", len(got.Sensors), got.Sensors)
	}
	if _, wrote := got.Sensors[junk]; wrote {
		t.Fatalf("unknown sensor %q was stored", junk)
	}
	if st, ok := got.Sensors["memory_stats"]; !ok || !st.Enabled {
		t.Fatalf("pre-existing assignment disturbed: %v", got.Sensors)
	}
}

// Cell (b): a registered catalog name is accepted and the key is written with
// its args.
func TestP31159_SensorEnableAcceptsCatalogName(t *testing.T) {
	srv := newSensorTestServer(t)
	const agentID = "agent-b"
	const name = "disk_usage"

	if !agent.HasSensor(name) {
		t.Fatalf("test premise: %q is not in the agent sensor registry", name)
	}

	rec := sensorPost(t, srv, "/api/v1/agents/"+agentID+"/sensors/"+name+"/enable", `{"args":{"path":"/"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	got := srv.sensorAssign.Get(agentID)
	st, ok := got.Sensors[name]
	if !ok {
		t.Fatalf("%q not written; map = %v", name, got.Sensors)
	}
	if !st.Enabled {
		t.Errorf("%q stored as disabled", name)
	}
	if st.Args["path"] != "/" {
		t.Errorf("args not preserved: %v", st.Args)
	}
}

// Cell (c): `disk%2Fio` reaches the handler as `disk/io` (net/http decodes the
// segment after matching, so it never splits the path). It is refused because
// the catalog is the flat set of registered names and no sensor is registered
// under a path-shaped name: %-encoding is transport hygiene on the client
// (web/src/api/client.ts), not a name check, so the decoded value must still
// exist in the registry.
func TestP31159_SensorEnableRefusesNamespacedName(t *testing.T) {
	srv := newSensorTestServer(t)
	const agentID = "agent-c"

	if agent.HasSensor("disk/io") {
		t.Fatalf("test premise: %q is now registered; pick another namespaced name", "disk/io")
	}

	rec := sensorPost(t, srv, "/api/v1/agents/"+agentID+"/sensors/disk%2Fio/enable", `{"args":{}}`)
	// The asserted name is the decoded one, which proves the handler saw the
	// unescaped segment rather than the literal "disk%2Fio".
	wantSensorRefusal(t, rec, "disk/io")
	if len(srv.sensorAssign.Get(agentID).Sensors) != 0 {
		t.Fatalf("namespaced name was stored: %v", srv.sensorAssign.Get(agentID).Sensors)
	}
}

// Cell (d): disable of a stored-but-unknown name is not a 5xx. The name is in
// the store (it was enabled while its sensor was registered) but absent from
// the catalog now; disable must still tombstone it.
func TestP31159_SensorDisableStoredUnknownNameNo500(t *testing.T) {
	srv := newSensorTestServer(t)
	const agentID = "agent-d"
	const name = "retired_sensor"

	if agent.HasSensor(name) {
		t.Fatalf("test premise: %q is registered; the point is a name outside the catalog", name)
	}
	if err := srv.sensorAssign.Set(&SensorAssignment{
		AgentID: agentID,
		Sensors: map[string]SensorState{name: {Enabled: true}},
	}); err != nil {
		t.Fatalf("seed assignment: %v", err)
	}

	rec := sensorPost(t, srv, "/api/v1/agents/"+agentID+"/sensors/"+name+"/disable", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	st, ok := srv.sensorAssign.Get(agentID).Sensors[name]
	if !ok {
		t.Fatalf("disable dropped the key %q", name)
	}
	if st.Enabled {
		t.Errorf("%q still enabled after disable", name)
	}
}

// Cell (e): the sibling wholesale PUT is a write path too. A body containing a
// name the registry does not know is refused with 400 naming it, and the stored
// assignment is byte-identical before and after — the refusal precedes Set, so
// the good-and-bad map is never applied.
func TestP31159_SensorAssignRejectsUnknownName(t *testing.T) {
	srv := newSensorTestServer(t)
	const agentID = "agent-e"
	const junk = "definitely_not_a_sensor"

	if err := srv.sensorAssign.Set(&SensorAssignment{
		AgentID: agentID,
		Sensors: map[string]SensorState{
			"memory_stats": {Enabled: true, Args: map[string]string{"note": "seeded"}},
		},
	}); err != nil {
		t.Fatalf("seed assignment: %v", err)
	}
	before := sensorStateSnapshot(t, srv, agentID)

	rec := sensorPut(t, srv, "/api/v1/agents/"+agentID+"/sensors",
		`{"sensors":{"`+junk+`":{"enabled":true}}}`)
	wantSensorRefusal(t, rec, junk)

	after := sensorStateSnapshot(t, srv, agentID)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("refused PUT mutated the store: before %v, after %v", before, after)
	}
	if _, wrote := after[junk]; wrote {
		t.Fatalf("unknown sensor %q was stored by the wholesale PUT", junk)
	}
}

// Cell (f): a wholesale PUT of catalog names is still accepted and the stored
// map matches the body exactly (enabled flags and args).
func TestP31159_SensorAssignAcceptsCatalogNames(t *testing.T) {
	srv := newSensorTestServer(t)
	const agentID = "agent-f"
	want := map[string]SensorState{
		"process_detail": {Enabled: true},
		"disk_usage":     {Enabled: true, Args: map[string]string{"path": "/"}},
	}
	for name := range want {
		if !agent.HasSensor(name) {
			t.Fatalf("test premise: %q is not in the agent sensor registry", name)
		}
	}

	rec := sensorPut(t, srv, "/api/v1/agents/"+agentID+"/sensors",
		`{"sensors":{"process_detail":{"enabled":true},`+
			`"disk_usage":{"enabled":true,"args":{"path":"/"}}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	got := sensorStateSnapshot(t, srv, agentID)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stored map does not match the body: got %v, want %v", got, want)
	}
}

// Cell (g): a mixed body (one catalog name, one junk name) is all-or-nothing —
// 400 naming only the offending name, and the catalog name in the same body is
// NOT applied. This is the recorded decision for partial bodies: the route is a
// wholesale replace (SensorAssignmentManager.Set), so a per-name partial apply
// would leave the store matching neither the body nor its previous state.
func TestP31159_SensorAssignMixedIsAllOrNothing(t *testing.T) {
	srv := newSensorTestServer(t)
	const agentID = "agent-g"
	const good = "process_detail"
	const junk = "definitely_not_a_sensor"

	if agent.HasSensor(junk) {
		t.Fatalf("test premise: %q is registered; the point is a name outside the catalog", junk)
	}
	if err := srv.sensorAssign.Set(&SensorAssignment{
		AgentID: agentID,
		Sensors: map[string]SensorState{"memory_stats": {Enabled: true}},
	}); err != nil {
		t.Fatalf("seed assignment: %v", err)
	}
	before := sensorStateSnapshot(t, srv, agentID)

	rec := sensorPut(t, srv, "/api/v1/agents/"+agentID+"/sensors",
		`{"sensors":{"`+good+`":{"enabled":true},"`+junk+`":{"enabled":true}}}`)
	errObj := wantSensorRefusal(t, rec, junk)
	if strings.Contains(errObj.Message, good) {
		t.Errorf("refusal named a catalog sensor %q: %q", good, errObj.Message)
	}

	after := sensorStateSnapshot(t, srv, agentID)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("mixed body was partially applied: before %v, after %v", before, after)
	}
	if _, wrote := after[good]; wrote {
		t.Fatalf("catalog name %q from a refused mixed body was stored: %v", good, after)
	}
}
