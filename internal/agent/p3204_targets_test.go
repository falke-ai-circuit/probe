package agent

// P32-04 — `servers[]` of {url,pin} with the legacy single `server` form kept
// as a one-element alias. These cells are the unit-level half of the gate:
// the single normaliser, the sealed-pin refusal, and the New() fold that makes
// every pre-existing `agent.Config{URL: …}` literal resolve to the same list.
// The entrypoint halves (config file → resolved list) live in
// cmd/probe/p3204_servers_config_test.go and
// cmd/probe-client/p3204_servers_config_test.go.

import (
	"encoding/json"
	"strings"
	"testing"
)

const p3204Pin1 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const p3204Pin2 = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

// TestP3204_ResolveTargetsLegacySingleIsOneElement: rule 1 — a config with no
// servers[] is the single target today's code dials, /ws-completed, pin intact.
func TestP3204_ResolveTargetsLegacySingleIsOneElement(t *testing.T) {
	got, err := ResolveTargets("ws://only.example:7700", p3204Pin1, nil)
	if err != nil {
		t.Fatalf("legacy single server: %v", err)
	}
	want := []ServerTarget{{URL: "ws://only.example:7700/ws", Pin: p3204Pin1}}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("legacy resolve = %#v, want %#v", got, want)
	}
}

// TestP3204_ResolveTargetsTwoServersRoundTrip: a two-server `servers[]`
// survives JSON decode and keeps its order and per-entry pins.
func TestP3204_ResolveTargetsTwoServersRoundTrip(t *testing.T) {
	raw := `[{"url":"wss://first.example:7700","pin":"` + p3204Pin1 + `"},{"url":"wss://second.example:7700/ws","pin":"` + p3204Pin2 + `"}]`
	var servers []ServerTarget
	if err := json.Unmarshal([]byte(raw), &servers); err != nil {
		t.Fatalf("decode servers[]: %v", err)
	}
	got, err := ResolveTargets("", "", servers)
	if err != nil {
		t.Fatalf("resolve servers[]: %v", err)
	}
	want := []ServerTarget{
		{URL: "wss://first.example:7700/ws", Pin: p3204Pin1},
		{URL: "wss://second.example:7700/ws", Pin: p3204Pin2},
	}
	if len(got) != len(want) {
		t.Fatalf("resolved %d targets, want %d: %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("targets[%d] = %#v, want %#v", i, got[i], want[i])
		}
	}
}

// TestP3204_ResolveTargetsRefusals: every malformed servers[] shapes named by
// the design's rule 2 are a returned error, never a silently-accepted list.
func TestP3204_ResolveTargetsRefusals(t *testing.T) {
	cases := []struct {
		name    string
		legacy  string
		pin     string
		servers []ServerTarget
		wantSub string
	}{
		{
			name:    "no usable url",
			servers: []ServerTarget{{URL: "   "}},
			wantSub: "contains no usable url",
		},
		{
			name: "same url different pins",
			servers: []ServerTarget{
				{URL: "wss://a.example:7700", Pin: p3204Pin1},
				{URL: "wss://a.example:7700/ws", Pin: p3204Pin2},
			},
			wantSub: "different pins",
		},
		{
			name:    "legacy pin alongside servers[]",
			pin:     p3204Pin1,
			servers: []ServerTarget{{URL: "wss://a.example:7700", Pin: p3204Pin1}},
			wantSub: "agent_sec_server_pin is the single-server field",
		},
		{
			name:    "server alias disagrees",
			legacy:  "ws://b.example:7700",
			servers: []ServerTarget{{URL: "wss://a.example:7700", Pin: p3204Pin1}},
			wantSub: `both "server" and "servers" are set and disagree`,
		},
		{
			name: "mixed pinned and unpinned",
			servers: []ServerTarget{
				{URL: "wss://a.example:7700", Pin: p3204Pin1},
				{URL: "wss://b.example:7700"},
			},
			wantSub: "mixes pinned and unpinned entries",
		},
		{
			// P32-04RW F1.2: an explicit `"servers": []` decodes to a non-nil
			// empty slice. It must be refused, NOT read as "no list, use the
			// legacy single `server` alias" — even when `server` is set.
			name:    "explicit empty servers[]",
			legacy:  "ws://legacy.example:7700",
			servers: []ServerTarget{},
			wantSub: "servers[] is present but empty",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResolveTargets(tc.legacy, tc.pin, tc.servers)
			if err == nil {
				t.Fatalf("expected an error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want it to contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

// TestP3204_ResolveTargetsDuplicatesCollapse: rule 2d — the SAME (url,pin) pair
// listed twice collapses to ONE target, the first occurrence kept, and the
// order of the surviving list preserved. (Same url with a DIFFERENT pin is the
// refusal cell above.)
func TestP3204_ResolveTargetsDuplicatesCollapse(t *testing.T) {
	servers := []ServerTarget{
		{URL: "wss://first.example:7700", Pin: p3204Pin1},
		{URL: "wss://first.example:7700/ws", Pin: p3204Pin1}, // same after /ws normalisation
		{URL: "wss://second.example:7700", Pin: p3204Pin2},
	}
	got, err := ResolveTargets("", "", servers)
	if err != nil {
		t.Fatalf("duplicate pair refused: %v", err)
	}
	want := []ServerTarget{
		{URL: "wss://first.example:7700/ws", Pin: p3204Pin1},
		{URL: "wss://second.example:7700/ws", Pin: p3204Pin2},
	}
	if len(got) != len(want) {
		t.Fatalf("resolved %d targets, want %d (duplicates collapse to one, order kept): %#v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("targets[%d] = %#v, want %#v", i, got[i], want[i])
		}
	}
}

// TestP3204_ValidateSealedPins: a pinless servers[] entry under a sealed
// posture is refused with the cause named; the off posture still accepts it.
func TestP3204_ValidateSealedPins(t *testing.T) {
	pinless := []ServerTarget{{URL: "wss://a.example:7700/ws"}}
	for _, posture := range []string{AgentSecDual, AgentSecRequire} {
		err := ValidateSealedPins(pinless, posture)
		if err == nil {
			t.Fatalf("posture %s: pinless servers[] accepted, want refusal", posture)
		}
		if !strings.Contains(err.Error(), "has no pin but agent_sec="+posture+" requires a sealed session") {
			t.Fatalf("posture %s: error = %q, want the named refusal", posture, err.Error())
		}
	}
	if err := ValidateSealedPins(pinless, AgentSecOff); err != nil {
		t.Fatalf("off posture must accept a pinless list, got %v", err)
	}
	if err := ValidateSealedPins(pinless, ""); err != nil {
		t.Fatalf("absent posture (off) must accept a pinless list, got %v", err)
	}
	pinned := []ServerTarget{{URL: "wss://a.example:7700/ws", Pin: p3204Pin1}}
	if err := ValidateSealedPins(pinned, AgentSecRequire); err != nil {
		t.Fatalf("pinned list under %s refused: %v", AgentSecRequire, err)
	}
}

// TestP3204_NewFoldsLegacyConfigToSameTargetList: the back-compat cell. A
// Config carrying only the legacy URL + agent_sec_server_pin resolves to the
// same candidate list (and therefore the same dial target and pin) as one
// built with the equivalent servers[] entry.
func TestP3204_NewFoldsLegacyConfigToSameTargetList(t *testing.T) {
	legacy := New(Config{Name: "p3204", URL: "ws://only.example:7700/ws", AgentSecServerPin: p3204Pin1})
	listed := New(Config{Name: "p3204", URL: "ws://only.example:7700/ws", Targets: []ServerTarget{{URL: "ws://only.example:7700/ws", Pin: p3204Pin1}}})

	if len(legacy.cfg.Targets) != 1 || len(listed.cfg.Targets) != 1 {
		t.Fatalf("targets lens: legacy=%d listed=%d, want 1/1", len(legacy.cfg.Targets), len(listed.cfg.Targets))
	}
	if legacy.cfg.Targets[0] != listed.cfg.Targets[0] {
		t.Fatalf("legacy folded target %#v != servers[] target %#v", legacy.cfg.Targets[0], listed.cfg.Targets[0])
	}
	if legacy.activeTarget() != listed.activeTarget() {
		t.Fatalf("active target differs: %#v vs %#v", legacy.activeTarget(), listed.activeTarget())
	}
	// The pin the sealed handshake verifies against is the drawn target's pin.
	pinLegacy, err := legacy.serverPin()
	if err != nil {
		t.Fatalf("legacy serverPin: %v", err)
	}
	pinListed, err := listed.serverPin()
	if err != nil {
		t.Fatalf("servers[] serverPin: %v", err)
	}
	if string(pinLegacy) != string(pinListed) {
		t.Fatalf("serverPin differs between the legacy and servers[] forms")
	}
}
