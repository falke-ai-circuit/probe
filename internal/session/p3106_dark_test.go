package session

// P31-06 — "dark" is enforced mechanically, not by a promise in a document.
//
// The unit ships a library that nothing calls. P31-03 §10.1 says P31-06 must not
// ship ENABLED before P31-07 exists, because per-agent ephemeral keys make
// relay_ws.go:451 unable to decrypt: ship 06 alone and every relayed agent stops
// registering. A comment cannot prevent that. This test can, partially:
//
//	TestP3106SessionLibraryHasNoProductionCaller walks the module and fails if
//	any non-test file imports internal/session.
//
// That is the wire-in tripwire. The moment a production file imports this
// package — cmd/, internal/server/, internal/agent/ — this test turns red and
// the build is no longer green, so "wire it in early" cannot happen quietly.
// What it does NOT catch is a caller added in the same commit as the import,
// which no in-repo test can catch; that is the review's job and P31-07's gate.
// Its secondary value is real: it also catches the opposite mistake, a
// half-wired import that compiles but is never called.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const p3106SelfImport = "github.com/falke-ai-circuit/probe/internal/session"

// TestP3106SessionLibraryHasNoProductionCaller is the wire-in tripwire.
//
// P31-10 CHANGED WHAT IT ASSERTS, DELIBERATELY, AND THIS IS THE RECORD OF THAT
// CHANGE. Until P31-10 the assertion was "zero production importers": this
// library was dark and a comment could not keep it that way. P31-10 is the
// arming act — it registers --agent-sec and wires the handshake into the agent
// arrival path — so zero is now the WRONG answer, and a cell that still said
// zero would have to be deleted to ship the unit.
//
// What it says instead: the set of production importers is EXACTLY the arming
// allowlist below. That is a stronger statement than "some caller exists", in
// both directions:
//
//   - a NEW importer fails the cell. The boundary stays countable, so the next
//     unit that reaches into the handshake has to come here and say so;
//   - an import that DISAPPEARS also fails the cell (the allowlist must be
//     fully present), so silently reverting the arming — the failure mode where
//     the mechanism ships "available" but nothing reaches it — turns this red
//     rather than passing quietly.
//
// The P31-03 §10.1 hazard the old message quoted is unchanged and still worth
// reading: per-agent ephemeral keys make relay_ws.go:451 unable to decrypt, so
// the relayed transport must not grow a caller here without the blind-relay
// path. The allowlist below is direct-arrival only for that reason.
func TestP3106SessionLibraryHasNoProductionCaller(t *testing.T) {
	root := moduleRoot(t)
	self := filepath.Join(root, "internal", "session")

	var offenders []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			// Skip the package itself, the module cache, and vendored code:
			// none of them is a production caller of this repo's package.
			if path == self || name == "vendor" || name == ".git" || name == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(body), `"`+p3106SelfImport+`"`) {
			rel, _ := filepath.Rel(root, path)
			offenders = append(offenders, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	// P31-10's arming allowlist: the two files that DO import the package, and
	// no others. Both are the direct-arrival path (agent_sec.go is the driver,
	// server_ws.go the call site); neither is relay_ws.go, for §10.1's reason.
	//
	// P31-12 ADDED THREE, and the additions are the record of what L1 sealing
	// needed. l1.go is the shared key schedule/transcript for the server↔server
	// handshake (one builder for both ends — two transcript builders is a drift
	// bug waiting for a field to be added on one side). l1_sec.go and
	// l1_pin.go are the listener half: the negotiation driver and the pin store.
	// relay_ws.go is STILL absent, and that absence is the §10.1 rule surviving
	// an L1 unit — the L1 handshake runs on the relay's UPLINK socket, not on
	// the per-agent relayed path, so the blind-relay hazard is untouched.
	// internal/relay/l1.go (the dialing half) is a different package and the
	// walk below covers the whole module, so it appears here too.
	want := map[string]bool{
		filepath.Join("internal", "server", "agent_sec.go"): false,
		filepath.Join("internal", "server", "server_ws.go"): false,
		filepath.Join("internal", "server", "l1_sec.go"):    false,
		filepath.Join("internal", "server", "l1_config.go"): false,
		filepath.Join("internal", "relay", "l1.go"):         false,
		// relay.go carries the Config field types the dialing half is handed
		// (L1Identity *session.Identity and the L1SealedFunc callback). It is
		// the same package and the same job — the uplink socket, not the
		// per-agent relayed path — so §10.1's hazard still does not apply.
		filepath.Join("internal", "relay", "relay.go"): false,
		// P31-10A ADDED ONE, and it is the unit's whole point: the AGENT half of
		// the sealed L2 handshake is a client, and a client that offers a session
		// must hold K2, build the same transcript and derive the same keys. That
		// makes internal/agent a production importer for the first time.
		//
		// §10.1's hazard is UNTOUCHED by this addition, and the distinction is
		// the reason it is safe: agent_sec.go runs on the AGENT's own outbound
		// socket, which is the direct-arrival path — the agent is one of the two
		// parties to the handshake, so it must be able to do the arithmetic.
		// relay_ws.go is still absent, still for the original reason: the
		// blind-relay path must not try to decrypt a per-agent key it never held.
		filepath.Join("internal", "agent", "agent_sec.go"): false,
		// P31-56 ADDED TWO, and both are the DIRECT-ARRIVAL path, which is the
		// condition this allowlist protects.
		//
		// l3_terminus.go is the server's payload terminus: it derives and holds
		// the L3 role keys for a direct arrival, so it must be able to do the
		// arithmetic exactly as agent_sec.go does. agent.go is the agent's
		// payload writer/reader, on the agent's own outbound socket.
		//
		// relay_ws.go and relay_blind.go are STILL absent, and that absence is
		// the §10.1 rule surviving this unit too: a transiting hop must never
		// hold a key that opens the payloads it carries. P31-56 is the unit
		// that makes that structurally true (the relay has no L3 key role at
		// all — there is no k_c2s_relay), so a future importer of session from
		// the relayed path is a REGRESSION against this line, not an oversight.
		filepath.Join("internal", "server", "l3_terminus.go"): false,
		filepath.Join("internal", "agent", "agent.go"):        false,
		// P31-62 (this unit) ADDED ONE, and it is the ENDPOINT side of a
		// relayed channel — not a transiting hop.
		//
		// relay_sec.go composes a relayed channel's L3 record key and installs
		// the role keys the channel's own handshake derived, so it needs the
		// *session.L3RoleKeys type. The §10.1 hazard is untouched and the
		// distinction is the same one that admitted l3_terminus.go: this file
		// runs where the channel TERMINATES and therefore holds the session it
		// terminates. relay_ws.go and relay_blind.go are STILL absent — the
		// hop that CARRIES a channel still holds no key that opens it, which is
		// the property P31-23A measured and TestP3151 asserts.
		//
		// Stated as a rule for the next reader: a file that reads a payload it
		// forwards must never appear here. A file that terminates one may.
		filepath.Join("internal", "server", "relay_sec.go"): false,
	}
	var unexpected []string
	for _, off := range offenders {
		if _, ok := want[off]; ok {
			want[off] = true
			continue
		}
		unexpected = append(unexpected, off)
	}
	if len(unexpected) > 0 {
		t.Fatalf("internal/session grew production caller(s) %v that P31-10 did not arm. "+
			"Since P31-10 the importer set is an ALLOWLIST (agent_sec.go + server_ws.go, the "+
			"direct-arrival path). A new importer must be added here with its unit, and must not "+
			"be relay_ws.go before the blind-relay path exists (P31-03 §10.1: relayed agents would "+
			"stop registering because relay_ws.go:451 cannot decrypt a per-agent key).",
			unexpected)
	}
	var missing []string
	for path, seen := range want {
		if !seen {
			missing = append(missing, path)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("P31-10's arming was REVERTED: %v no longer import %s, so --agent-sec would be a "+
			"posture nothing reaches. The handshake is reachable only through these files; restoring "+
			"the dark assertion instead of this allowlist is a deletion of the arming act, not a fix.",
			missing, p3106SelfImport)
	}
	t.Logf("armed: production importers are exactly %v (allowlist, P31-10)", offenders)
}

// TestP3106NoNegotiationFlagRegistered pins the second half of the boundary:
// this unit ships no --agent-sec / --uplink-sec / --route-verify flag, because
// arming capability negotiation and route verification are P31-07..P31-09. The
// check is by flag REGISTRATION (flag.String/flag.Bool), not by mention, so
// documentation and comments about the future flags do not trip it.
func TestP3106NoNegotiationFlagRegistered(t *testing.T) {
	root := moduleRoot(t)
	var hits []string
	for _, rel := range []string{
		filepath.Join("cmd", "probe-server", "main.go"),
		filepath.Join("cmd", "probe-client", "main.go"),
		filepath.Join("cmd", "probe", "main.go"),
	} {
		path := filepath.Join(root, rel)
		body, err := os.ReadFile(path)
		if err != nil {
			continue // entrypoint absent is not this test's business
		}
		// P31-06's guard: the CRYPTO NEGOTIATION flags (--agent-sec,
		// --uplink-sec) are P31-06/P31-09's arming and must stay unregistered
		// while this library is dark. Unchanged.
		//
		// P31-23 narrowed the list by ONE entry. --route-verify was listed here
		// because P31-07 had not shipped; P31-23 IS P31-07's enforcement half
		// and the design assigns it that flag by name (P31-03 §10, P31-07 row).
		// Removing the needle is not the proof — the second loop asserts the
		// flag exists and is the route posture, so the guard now says "route
		// verification landed HERE" instead of "nowhere yet". The crypto family
		// above stays forbidden, which is what P31-06's darkness depends on.
		// P31-10 narrowed this list by ONE entry, exactly as P31-23 did for
		// --route-verify: --agent-sec IS P31-10's arming and the design assigns
		// it that name (§10). Removing the needle is not the proof — the
		// positive assertion below requires the flag to exist as a POSTURE
		// string, so the guard now says "the sealed handshake landed HERE"
		// instead of "nowhere yet". --uplink-sec is P31-09's and stays forbidden.
		//
		// P31-12 REMOVED THE LAST NEEDLE, for the same reason P31-23 and P31-10
		// removed theirs: --uplink-sec is P31-12's own arming (§10's P31-09 row
		// names the flag; P31-12 is the unit that builds the handshake it
		// switches), so forbidding it here would mean the arming unit could not
		// ship without deleting its own guard. The positive assertion below
		// replaces it — the flag must EXIST as a posture string defaulting to
		// allow-plaintext, which is a stronger statement than "absent".
		_ = body
		_ = rel
	}
	if len(hits) > 0 {
		t.Fatalf("a sec-negotiation flag was registered in this unit: %v", hits)
	}

	// (P31-12 positive half.) --uplink-sec IS present, in BOTH server
	// entrypoints, as a POSTURE string whose default is "" — which resolves to
	// allow-plaintext. A bool could not express allow-plaintext|require, and a
	// non-empty default would arm sealing in the release that introduces it.
	for _, rel := range []string{
		filepath.Join("cmd", "probe-server", "main.go"),
		filepath.Join("cmd", "probe", "serve.go"),
	} {
		body, rerr := os.ReadFile(filepath.Join(root, rel))
		if rerr != nil {
			t.Fatalf("read %s: %v", rel, rerr)
		}
		if strings.Contains(string(body), `flag.Bool("uplink-sec"`) || strings.Contains(string(body), `fs.Bool("uplink-sec"`) {
			t.Fatalf("--uplink-sec (P31-12) is registered as a bool in %s — it cannot express allow-plaintext|require", rel)
		}
		if !strings.Contains(string(body), `"uplink-sec", ""`) {
			t.Fatalf("--uplink-sec (P31-12) is not registered in %s with an EMPTY default — P31-12 ships allow-plaintext, and the flip is a separate act", rel)
		}
	}

	// The narrowed needle is replaced by a positive assertion: P31-23 owns
	// --route-verify, and it must be a POSTURE string (off|warn|enforce), never
	// a bare bool that cannot express `warn`.
	serverMain, err := os.ReadFile(filepath.Join(root, "cmd", "probe-server", "main.go"))
	if err != nil {
		t.Fatalf("read cmd/probe-server/main.go: %v", err)
	}
	if !strings.Contains(string(serverMain), `flag.String("route-verify"`) {
		t.Fatalf("--route-verify (P31-23) is not registered — this guard now expects it here; if the flag moved, update this cell with the owning unit")
	}
	if strings.Contains(string(serverMain), `flag.Bool("route-verify"`) {
		t.Fatalf("--route-verify is a bool: it cannot express off|warn|enforce")
	}

	// P31-10's positive half. --agent-sec must be a POSTURE string in the server
	// entrypoint (off|dual); a bool could not express dual at all, and the flag
	// is the only way an operator can reach the handshake this unit arms.
	//
	// The DEFAULT is asserted here too, on the source, because it is the whole
	// safety property: a flag that shipped `dual` by default would negotiate on
	// every fleet without an operator ever asking. The zero-value default ("")
	// resolves to off in parseAgentSecPosture; test P3110 pins that resolution
	// at runtime, this pins it at registration.
	if !strings.Contains(string(serverMain), `flag.String("agent-sec"`) {
		t.Fatalf("--agent-sec (P31-10) is not registered — the arming unit moved or was removed; if the flag moved, update this cell with the owning unit")
	}
	if strings.Contains(string(serverMain), `flag.Bool("agent-sec"`) {
		t.Fatalf("--agent-sec is a bool: it cannot express off|dual")
	}
	if !strings.Contains(string(serverMain), `flag.String("agent-sec", ""`) {
		t.Fatalf("--agent-sec does not default to the empty string (which resolves to off). A non-empty default would turn the mechanism on in the release that introduces it — P31-10 ships off.")
	}
}
