package main

// P32-04 — the `probe connect` entrypoint's half of the config-schema gate:
// a `servers[]` of {url,pin} parses from the config file in order, the legacy
// single `server` (+ agent_sec_server_pin) form resolves to the same one-element
// list it always did, and a pinless entry under a sealed agent_sec fails loud
// with the cause named while the off posture still accepts it.

import (
	"encoding/json"
	"strings"
	"testing"
)

const p3204PinA = "1111111111111111111111111111111111111111111111111111111111111111"
const p3204PinB = "2222222222222222222222222222222222222222222222222222222222222222"

const p3204TwoServersJSON = `{
	"servers": [
		{"url": "wss://first.example:7700", "pin": "` + p3204PinA + `"},
		{"url": "wss://second.example:7700/ws", "pin": "` + p3204PinB + `"}
	],
	"token": "t",
	"name": "p3204-probe"
}`

// TestP3204_ProbeConnect_ServersParsesBoth: A1 — a two-server config file
// decodes and resolves to two ordered candidates with their own pins, and the
// list survives a re-marshal (round trip) unchanged.
func TestP3204_ProbeConnect_ServersParsesBoth(t *testing.T) {
	var fcfg ConfigFile
	if err := json.Unmarshal([]byte(p3204TwoServersJSON), &fcfg); err != nil {
		t.Fatalf("decode two-server config: %v", err)
	}
	targets, err := resolveConnectTargets(fcfg, "off")
	if err != nil {
		t.Fatalf("resolveConnectTargets: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("resolved %d targets, want 2: %#v", len(targets), targets)
	}
	if targets[0].URL != "wss://first.example:7700/ws" || targets[0].Pin != p3204PinA {
		t.Fatalf("targets[0] = %#v", targets[0])
	}
	if targets[1].URL != "wss://second.example:7700/ws" || targets[1].Pin != p3204PinB {
		t.Fatalf("targets[1] = %#v", targets[1])
	}
	// Round trip: marshal the decoded config back and re-resolve — same list.
	out, err := json.Marshal(fcfg)
	if err != nil {
		t.Fatalf("re-marshal config: %v", err)
	}
	var again ConfigFile
	if err := json.Unmarshal(out, &again); err != nil {
		t.Fatalf("re-decode config: %v", err)
	}
	targets2, err := resolveConnectTargets(again, "off")
	if err != nil {
		t.Fatalf("resolve after round trip: %v", err)
	}
	if len(targets2) != len(targets) {
		t.Fatalf("round trip changed target count: %d vs %d", len(targets2), len(targets))
	}
	for i := range targets {
		if targets2[i] != targets[i] {
			t.Fatalf("round trip changed targets[%d]: %#v vs %#v", i, targets2[i], targets[i])
		}
	}
}

// TestP3204_ProbeConnect_LegacySingleServerUnchanged: A2 — the legacy config
// resolves to exactly the one-element list (and dial target) it resolves to
// today: URL is /ws-completed and the pin is agent_sec_server_pin.
func TestP3204_ProbeConnect_LegacySingleServerUnchanged(t *testing.T) {
	var fcfg ConfigFile
	if err := json.Unmarshal([]byte(`{"server":"ws://legacy.example:7700","agent_sec_server_pin":"`+p3204PinA+`","agent_sec":"require","token":"t"}`), &fcfg); err != nil {
		t.Fatalf("decode legacy config: %v", err)
	}
	if len(fcfg.Servers) != 0 {
		t.Fatalf("legacy config decoded servers[]=%#v, want empty", fcfg.Servers)
	}
	targets, err := resolveConnectTargets(fcfg, "require")
	if err != nil {
		t.Fatalf("resolveConnectTargets(legacy): %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("legacy resolved %d targets, want 1: %#v", len(targets), targets)
	}
	if targets[0].URL != "ws://legacy.example:7700/ws" || targets[0].Pin != p3204PinA {
		t.Fatalf("legacy target = %#v, want {URL:ws://legacy.example:7700/ws Pin:%s}", targets[0], p3204PinA)
	}
}

// TestP3204_ProbeConnect_PinlessUnderSealedFailsLoud: A3 — a servers[] entry
// without a pin while agent_sec is sealed is refused with the cause named; the
// same config under the off posture still resolves.
func TestP3204_ProbeConnect_PinlessUnderSealedFailsLoud(t *testing.T) {
	var fcfg ConfigFile
	if err := json.Unmarshal([]byte(`{"servers":[{"url":"wss://first.example:7700"}],"agent_sec":"require","token":"t"}`), &fcfg); err != nil {
		t.Fatalf("decode pinless config: %v", err)
	}
	_, err := resolveConnectTargets(fcfg, "require")
	if err == nil {
		t.Fatal("pinless servers[] entry under agent_sec=require was accepted, want loud refusal")
	}
	if !strings.Contains(err.Error(), "has no pin but agent_sec=require requires a sealed session") {
		t.Fatalf("refusal = %q, want the named error", err.Error())
	}
	targets, err := resolveConnectTargets(fcfg, "off")
	if err != nil {
		t.Fatalf("off posture must accept a pinless servers[] list, got %v", err)
	}
	if len(targets) != 1 || targets[0].Pin != "" {
		t.Fatalf("off posture targets = %#v, want one pinless candidate", targets)
	}
}

// TestP3204_ProbeConnect_ExplicitEmptyServersRefused: P32-04RW F1.2 — an
// explicit `"servers": []` in the config file is refused by the entrypoint with
// the cause named, even when the legacy `server` alias is also set (no silent
// fallback to the single-server path).
func TestP3204_ProbeConnect_ExplicitEmptyServersRefused(t *testing.T) {
	var fcfg ConfigFile
	raw := `{"server":"ws://legacy.example:7700","servers":[],"token":"t"}`
	if err := json.Unmarshal([]byte(raw), &fcfg); err != nil {
		t.Fatalf("decode explicit-empty config: %v", err)
	}
	if fcfg.Servers == nil || len(fcfg.Servers) != 0 {
		t.Fatalf("explicit \"servers\": [] decoded as %#v (nil=%v), want a non-nil empty slice", fcfg.Servers, fcfg.Servers == nil)
	}
	_, err := resolveConnectTargets(fcfg, "off")
	if err == nil {
		t.Fatal("explicit servers[]:[] was accepted (fell back to the legacy server alias), want loud refusal")
	}
	if !strings.Contains(err.Error(), "servers[] is present but empty") {
		t.Fatalf("refusal = %q, want the named explicit-empty error", err.Error())
	}
}
