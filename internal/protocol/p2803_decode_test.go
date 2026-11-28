package protocol

// P28-03 (A-1, protocol half) — the wire shape of a refusal must decode into
// the Envelope the agent's read loop uses. The pre-fix producer wrote
// {"type":"error","code":"E2E_KEY_REQUIRED","error":"<string>"}; Envelope
// declares Error *ErrorInfo, so the string slot made the frame undecodable and
// the refusal was lost (which is what let the client redial at zero delay).
//
// These tests pin both directions of a rolling upgrade: the new nested shape
// decodes strictly, and the legacy flat shape is salvaged — and nothing else is.

import (
	"encoding/json"
	"testing"
)

func TestP2803_NestedRefusalDecodesStrictly(t *testing.T) {
	raw := []byte(`{"type":"error","error":{"code":"E2E_KEY_REQUIRED","message":"server requires end-to-end encryption"}}`)
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("nested refusal does not decode as Envelope: %v (%s)", err, raw)
	}
	if env.Type != "error" {
		t.Fatalf("type: got %q want error", env.Type)
	}
	if env.Error == nil || env.Error.Code != "E2E_KEY_REQUIRED" {
		t.Fatalf("error.code: got %+v want E2E_KEY_REQUIRED", env.Error)
	}
	if !IsTerminalRefusalCode(env.Error.Code) {
		t.Fatalf("%q is not classified terminal — the reconnect loop would retry it as a fault", env.Error.Code)
	}
	if RefusalRemediation(env.Error.Code) == "" {
		t.Fatal("E2E_KEY_REQUIRED has no operator remediation")
	}
}

func TestP2803_LegacyFlatRefusalIsSalvaged(t *testing.T) {
	// Exactly the bytes the pre-P28-03 server wrote (code + a string in the
	// "error" slot). A strict decode fails — that is the defect, pinned.
	raw := []byte(`{"type":"error","code":"E2E_KEY_REQUIRED","error":"server requires end-to-end encryption; agent sent a plaintext hello (E2E_KEY_REQUIRED)"}`)

	var strict Envelope
	if err := json.Unmarshal(raw, &strict); err == nil {
		t.Fatal("strict decode of the flat shape succeeded — the defect this unit fixes is not what the test thinks it is")
	}

	env, err := DecodeEnvelope(raw)
	if err != nil {
		t.Fatalf("tolerant decode lost the legacy refusal: %v (%s)", err, raw)
	}
	if env.Type != "error" || env.Error == nil || env.Error.Code != "E2E_KEY_REQUIRED" {
		t.Fatalf("salvaged envelope: %+v (error=%+v)", env, env.Error)
	}
	if env.Error.Message == "" {
		t.Fatal("salvaged refusal has no message — the operator line would be blank")
	}
}

func TestP2803_ToleranceIsNarrow(t *testing.T) {
	// The tolerant path exists for one legacy refusal shape, not as a
	// permissive parser. A frame that is already a valid Envelope passes
	// through UNCHANGED (no fabricated ErrorInfo), and malformed bytes still
	// fail the decode.
	for _, raw := range []string{
		`{"type":"error"}`,
		`{"type":"ping","code":"E2E_KEY_REQUIRED"}`,
		`{"type":"ping","id":"ping-1"}`,
	} {
		env, err := DecodeEnvelope([]byte(raw))
		if err != nil {
			t.Errorf("DecodeEnvelope(%s) errored on a valid envelope: %v", raw, err)
			continue
		}
		if env.Error != nil {
			t.Errorf("DecodeEnvelope(%s) fabricated an ErrorInfo: %+v", raw, env.Error)
		}
	}
	for _, raw := range []string{
		`not json at all`,
		`[1,2,3]`,
		`{"type":"error","code":"","error":"no code"}`,
	} {
		if env, err := DecodeEnvelope([]byte(raw)); err == nil {
			t.Errorf("DecodeEnvelope(%s) = %+v, nil; want an error", raw, env)
		}
	}
}
