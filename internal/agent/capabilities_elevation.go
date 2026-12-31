package agent

// CapExecSystem is advertised by every v1.19+ agent. It means "this build
// implements the as:\"SYSTEM\" contract" — the server gates the parameter on it
// so an old agent (which would silently ignore the unknown field and run the
// command unelevated as flk) is refused instead of producing a false success.
const CapExecSystem = "exec.system"

// CapCredential is advertised by every v1.19+ agent that implements credential
// delivery (P8-07). The server gates a referenced credential on this marker:
// an agent without it would ignore the handle and run the command with no
// login, which is the silent false success the unit exists to prevent.
const CapCredential = "credential"

// CapUpdate is advertised by every v1.19+ agent. The server gates
// agent_update on it (internal/server/enrollment.go capabilityForCommand), so a
// build that implements self-update but omits the marker is refused before the
// command reaches the wire — the node is then un-updatable while the operator
// sees a refusal. The marker describes the binary, not operator policy.
const CapUpdate = "update"

// defaultCapabilities is what a v1.19 agent advertises when the config leaves
// Capabilities empty (empty historically meant "all"). The list mirrors the
// commands this binary implements plus the contract markers. It must stay in
// step with the shipped binary's default config in cmd/probe/config.go: the
// server refuses agent_update for a node whose advertised list lacks "update",
// so an omission here makes every stock agent un-updatable (P12-04 F1).
var defaultCapabilities = []string{
	"exec", "filesystem", "process", "tunnel", "mitm", "debug",
	"capture", "input", "clipboard", CapExecSystem, CapCredential, CapUpdate,
}

// advertisedCapabilities returns the capability list to publish on connect.
// An explicit config list is honoured but always gains CapExecSystem: the
// marker describes the binary, not the operator's policy, and without it the
// server would refuse every elevated call from a correctly declared node.
func (a *Agent) advertisedCapabilities() []string {
	src := a.cfg.Capabilities
	var out []string
	if len(src) == 0 {
		out = append([]string(nil), defaultCapabilities...)
	} else {
		out = append([]string(nil), src...)
		found := false
		for _, c := range out {
			if c == CapExecSystem {
				found = true
				break
			}
		}
		if !found {
			out = append(out, CapExecSystem)
		}
	}
	// P41-03: "capture" is a host capability, not just a build capability. A
	// headless Linux agent cannot read a display; advertising capture would let
	// the server gate dispatch a call that is refused every time. The static
	// list stays untouched; the availability answer filters what this host
	// actually publishes.
	if !a.captureAvailable() {
		filtered := out[:0]
		for _, c := range out {
			if c != "capture" {
				filtered = append(filtered, c)
			}
		}
		out = filtered
	}
	return out
}
