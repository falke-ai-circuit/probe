package server

// P28-03 (A-1, producer half) — prove the EXACT bytes the refusal producers
// write decode into protocol.Envelope with Error.Code == E2E_KEY_REQUIRED.
// Both producers are covered: the hello-path refusal (writeForwardRefusal, via
// its pure builder) and the in-session path (forwardRefusalPayload).

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/falke-ai-circuit/probe/internal/protocol"
)

func TestP2803_RefusalFrameIsAnEnvelope(t *testing.T) {
	// The hello-path producer's bytes, built by the same function
	// writeForwardRefusal writes to the socket.
	raw := refusalEnvelopePayload("E2E_KEY_REQUIRED",
		"server requires end-to-end encryption; agent sent a plaintext hello (E2E_KEY_REQUIRED)")

	var env protocol.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("the refusal frame does not decode as an Envelope: %v (%s)", err, raw)
	}
	if env.Type != "error" {
		t.Fatalf("type: got %q want \"error\" (%s)", env.Type, raw)
	}
	if env.Error == nil {
		t.Fatalf("error is nil — flat-shape regression? (%s)", raw)
	}
	if env.Error.Code != "E2E_KEY_REQUIRED" {
		t.Fatalf("error.code: got %q want E2E_KEY_REQUIRED (%s)", env.Error.Code, raw)
	}
	if !strings.Contains(env.Error.Message, "end-to-end encryption") {
		t.Fatalf("error.message lost the reason: %q", env.Error.Message)
	}
	if !protocol.IsTerminalRefusalCode(env.Error.Code) {
		t.Fatalf("%q is not a terminal refusal code — the client would retry it as a fault", env.Error.Code)
	}
}

func TestP2803_ForwardRefusalPayloadIsAnEnvelope(t *testing.T) {
	// The in-session path (P23-14 frame refusal) shares the payload builder;
	// it must not drift back to the flat shape.
	raw := forwardRefusalPayload(&ForwardRefusalError{
		Code:    RefusalPolicyDenied,
		AgentID: "p2803-agent",
		Reason:  "policy denies forwarding",
	})

	var env protocol.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("forward refusal payload does not decode as an Envelope: %v (%s)", err, raw)
	}
	if env.Error == nil || env.Error.Code != RefusalPolicyDenied {
		t.Fatalf("error.code: got %+v want %s (%s)", env.Error, RefusalPolicyDenied, raw)
	}
	if !strings.Contains(env.Error.Message, "policy denies forwarding") {
		t.Fatalf("error.message lost the reason: %q", env.Error.Message)
	}
}
