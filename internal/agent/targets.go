package agent

import (
	"fmt"
	"log"
	"strings"
)

// P32-07: the two values of the agent's revocation state (design §4.2).
//
//	revocationPropagated  — the initial value: the walk has not hopped, so the
//	                        session is the one the agent dialled as configured.
//	revocationUnconfirmed — set on EVERY hop and never cleared in-process:
//	                        there is no server→agent revocation watermark at
//	                        this sha, so the client cannot know whether a
//	                        revocation has reached the new candidate. The
//	                        degraded state is reported explicitly rather than
//	                        connecting silently.
const (
	revocationPropagated  = "propagated"
	revocationUnconfirmed = "unconfirmed"
)

// P32-07: the failover_revocation knob values (design §4.3).
//
//	"" / "degraded" — hop allowed on a transport failure; the session is marked
//	                  revocation_state=unconfirmed. The default.
//	"strict"        — a hop is refused while no revocation-propagation proof
//	                  exists: the walk stays on the current candidate and
//	                  retries it (single-target behaviour). At this sha strict
//	                  means "never hop".
const (
	FailoverRevocationDegraded = "degraded"
	FailoverRevocationStrict   = "strict"
)

// ResolveFailoverRevocation validates the failover_revocation config value and
// returns the normalised spelling ("degraded" or "strict"). An unknown value
// is a config error naming the value, so every entrypoint can exit 1 at load
// before any dial rather than silently taking a default.
func ResolveFailoverRevocation(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", FailoverRevocationDegraded:
		return FailoverRevocationDegraded, nil
	case FailoverRevocationStrict:
		return FailoverRevocationStrict, nil
	default:
		return "", fmt.Errorf("failover_revocation %q is not a known value: use \"degraded\" (default: hop allowed, session marked revocation_state=unconfirmed) or \"strict\" (hop refused while revocation propagation is unconfirmed)", v)
	}
}

// resolveFailoverRevocation is the constructor-side resolver: an unusable value
// falls back to degraded and says so, mirroring resolveAgentSecPosture. The
// entrypoints validate first (ResolveFailoverRevocation) and exit 1, so this
// fallback only covers a Config built in-process.
func resolveFailoverRevocation(v string) string {
	r, err := ResolveFailoverRevocation(v)
	if err != nil {
		log.Printf("[failover] unusable failover_revocation; using degraded: %v", err)
		return FailoverRevocationDegraded
	}
	return r
}

// ServerTarget is one candidate the client may connect to, in priority order.
// Pin is the K1 public key of THIS server (hex or base64, 32 bytes), the same
// spelling agent_sec_server_pin takes (agent_sec.go:278-295). A config that
// names only the legacy single `server` (+ `agent_sec_server_pin`) is folded
// into a one-element list of this type by ResolveTargets, so every downstream
// reader sees exactly one shape.
type ServerTarget struct {
	URL string `json:"url"`
	Pin string `json:"pin,omitempty"`
}

// NormalizeWSURL applies the one /ws-suffix rule every entrypoint has always
// used for the single `server` field: append "/ws" when the URL does not carry
// it. Exported so the entrypoints' legacy single-`server` path keeps its own
// one-line if while servers[] gets the same rule from this single place.
func NormalizeWSURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if !strings.Contains(u, "/ws") {
		u = strings.TrimRight(u, "/") + "/ws"
	}
	return u
}

// ResolveTargets is the single normaliser for the client's server target list.
//
// legacyURL/legacyPin are the config's `server` / `agent_sec_server_pin`
// values; servers is the optional ordered `servers[]` list. Every entrypoint
// (cmd/probe/connect.go, cmd/probe-client/main.go, and the supervisor factory)
// calls this instead of reading `server` directly, so a single-`server` config
// and a one-element `servers[]` config produce the same list, and the order
// of `servers[]` is preserved verbatim (never sorted, never re-ordered).
//
// Rule 1 (len(servers) == 0) is the legacy branch and has no other rules: the
// result is the one-element list today's single-target code already dials.
// With servers[] present the list is validated per the P32-02 design §1.2:
// empty-url entries dropped, `/ws` normalised, empty list refused, conflicting
// (same url, different pin) refused while exact duplicates collapse, the
// single-server pin refused as a second source of truth when servers[] is set,
// a disagreeing `server` alias refused, and pinned/unpinned mixing refused.
//
// Any error is a config error: the caller prints `Error: <err>` and exits 1
// before any dial.
func ResolveTargets(legacyURL, legacyPin string, servers []ServerTarget) ([]ServerTarget, error) {
	// nil means the key is absent: the legacy single-`server` branch. A non-nil
	// empty slice is an explicit `"servers": []` in the config (encoding/json
	// decodes `[]` to a non-nil empty slice and an absent key to nil) and is
	// refused rather than being read as "use the legacy server alias".
	if servers == nil {
		return []ServerTarget{{URL: NormalizeWSURL(legacyURL), Pin: strings.TrimSpace(legacyPin)}}, nil
	}
	if len(servers) == 0 {
		return nil, fmt.Errorf("servers[] is present but empty: remove servers[] to use the single \"server\" alias, or list at least one {url,pin} entry")
	}
	legacyURL = strings.TrimSpace(legacyURL)
	legacyPin = strings.TrimSpace(legacyPin)

	// 2a/2b: trim, drop entries with no usable url, normalise each url.
	trimmed := make([]ServerTarget, 0, len(servers))
	for _, s := range servers {
		u := NormalizeWSURL(s.URL)
		if u == "" {
			continue
		}
		trimmed = append(trimmed, ServerTarget{URL: u, Pin: strings.TrimSpace(s.Pin)})
	}
	// 2c: a servers[] that names nothing usable is an error, not an empty list.
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("servers[] is present but contains no usable url")
	}

	// 2d: dedup — exact (url,pin) duplicates collapse to the first (order
	// preserved); the same url with a DIFFERENT pin is a config error.
	out := make([]ServerTarget, 0, len(trimmed))
	indexByURL := make(map[string]int, len(trimmed))
	for i, s := range trimmed {
		if j, seen := indexByURL[s.URL]; seen {
			if out[j].Pin != s.Pin {
				return nil, fmt.Errorf("servers[%d] and servers[%d] both name %s with different pins", j, i, s.URL)
			}
			continue
		}
		indexByURL[s.URL] = len(out)
		out = append(out, s)
	}

	// 2e: the single-server pin is not a second source of truth once a list is
	// in force.
	if legacyPin != "" {
		return nil, fmt.Errorf("agent_sec_server_pin is the single-server field; with servers[] set, put the pin on each entry as servers[i].pin")
	}

	// 2f: `server` alongside `servers[]` is accepted only when it agrees with
	// servers[0]; the list wins and the ignored alias is named in a log line.
	if legacyURL != "" {
		normLegacy := NormalizeWSURL(legacyURL)
		if normLegacy != out[0].URL {
			return nil, fmt.Errorf("both \"server\" and \"servers\" are set and disagree (server=%s, servers[0]=%s); remove one", normLegacy, out[0].URL)
		}
		log.Printf("[config] \"server\"=%s agrees with servers[0]; using servers[] (the \"server\" alias is ignored)", normLegacy)
	}

	// 2g: pin homogeneity — every surviving entry carries a pin, or none does.
	// A mixed list would let a hop land on a pinless candidate behind a pinned
	// one, i.e. a downgrade path.
	pinned := 0
	for _, s := range out {
		if s.Pin != "" {
			pinned++
		}
	}
	if pinned != 0 && pinned != len(out) {
		for i, s := range out {
			if s.Pin == "" {
				return nil, fmt.Errorf("servers[] mixes pinned and unpinned entries (index %d has no pin); a pinless candidate would be a downgrade path", i)
			}
		}
	}

	return out, nil
}

// ValidateSealedPins refuses a servers[] candidate list that carries no pin
// while the agent's sealed-session posture is active (dual or require).
//
// A sealed session is verified against the PINNED key, never against the key
// the peer presents — so a pinless entry under a sealed posture has nothing to
// verify with, and silently falling back to the presented key (or to
// plaintext, as `dual` does when an offer is refused) would be a downgrade
// path. Fail loud at config load, before any dial. The posture resolves to
// `off` for an absent/off value, and that path accepts a pinless list: the
// plaintext dial has nothing to verify.
func ValidateSealedPins(targets []ServerTarget, posture string) error {
	p, err := ParseAgentSecPosture(posture)
	if err != nil {
		return err
	}
	if p == AgentSecOff {
		return nil
	}
	for i, t := range targets {
		if strings.TrimSpace(t.Pin) == "" {
			return fmt.Errorf("servers[%d] (%s) has no pin but agent_sec=%s requires a sealed session: a sealed session is verified against the PINNED key, never against the key the peer presents", i, t.URL, p)
		}
	}
	return nil
}

// activeTarget is the candidate the agent is currently dialling. New() folds
// the legacy single-target fields into a one-element Targets list, so the
// fallback here only covers a Config built without going through New().
// P32-05: the active candidate is the walker's index, not always Targets[0] —
// the sealed handshake must verify against the pin of the candidate actually
// dialled.
func (a *Agent) activeTarget() ServerTarget {
	if n := len(a.cfg.Targets); n > 0 {
		if n == 1 {
			// single target: cfg.URL stays the live field (existing callers
			// rewrite it after New); the pin is the folded one.
			return ServerTarget{URL: a.cfg.URL, Pin: a.cfg.Targets[0].Pin}
		}
		return a.cfg.Targets[a.activeCandidateIndex()]
	}
	return ServerTarget{URL: a.cfg.URL, Pin: a.cfg.AgentSecServerPin}
}
