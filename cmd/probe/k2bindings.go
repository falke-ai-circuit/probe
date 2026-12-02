package main

// P31-39 — `probe k2-bindings verify`, the operator surface P31-38's boot
// refusal left missing.
//
// WHY A SUBCOMMAND ON `probe` AND NOT A FLAG ON probe-server: cmd/probe/main.go:63
// is a subcommand switch (serve / connect / relay / supervisor / guardian) that
// dispatches to run* functions, and cmd/probe-server/main.go is flat flags with
// no dispatch at all. `probe <subcommand>` is the operator-surface shape this
// tree already has; a flag on probe-server would be a second one.
//
// WHY NOT AN AUTHENTICATED v1 ENDPOINT, stated as the argument it actually is:
// the only document an operator needs diagnosed is the one that STOPS THE SERVER
// FROM BOOTING (internal/server/server.go Start/StartTLS refuse on k2LoadErr).
// An endpoint lives inside a running server, so it is unavailable in exactly the
// failure case it would exist for — the operator would have to fix the document
// by hand before the diagnostic could tell them what was wrong with it. The
// secondary reason: require-api-auth defaults to false (cmd/probe/serve.go:31),
// so a new GET would publish every agent's enrolled public key unauthenticated
// by default.
//
// WHAT THIS COMMAND DOES NOT DO: it never listens, never constructs a Server,
// never writes the document, and has no repair mode. Retiring a binding is a
// rotation event (P31-37's territory) and P31-13 refuses to do it as a side
// effect; a "drop the unreadable entry" repair is that same silent rotation one
// flag poorer. See internal/server/agent_k2_verify.go's header.
//
// Exit codes: 0 = every entry validates (or no document yet — the empty state
// the server itself accepts), 1 = compromised (the server would refuse to
// serve), 2 = usage error.

import (
	"flag"
	"fmt"
	"os"

	"github.com/falke-ai-circuit/probe/internal/server"
)

// runK2Bindings is the `k2-bindings` subcommand: verb first, then flags, so a
// typo in the verb is a usage error rather than a silently accepted flag.
func runK2Bindings(args []string) {
	if len(args) == 0 {
		k2BindingsUsage()
		os.Exit(2)
	}
	switch args[0] {
	case "verify":
		os.Exit(runK2BindingsVerify(args[1:]))
	case "--help", "-h", "help":
		k2BindingsUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown k2-bindings verb %q (only: verify)\n\n", args[0])
		k2BindingsUsage()
		os.Exit(2)
	}
}

func k2BindingsUsage() {
	fmt.Fprintf(os.Stderr, `Usage:
  probe k2-bindings verify [--path FILE] [--registry FILE]

Validates agent_k2_bindings.json WITHOUT starting a server and reports, per
entry, the agent name, its key fingerprint, and — when an entry is unusable —
the specific reason (undecodable pub_b64, malformed JSON, unreadable file,
document version newer than this build reads).

  --path FILE       the binding document itself (default: resolved from
                    PROBE_AGENT_K2_DB, else beside --registry)
  --registry FILE   the registry file whose directory holds the document
                    (default: PROBE_REGISTRY, else ./probe-registry.json — the
                    same default cmd/probe serve uses)

Exit 0 only when every entry validates. Exit 1 when the server would refuse to
serve over this document. This command never listens and never modifies the
file; repairing a binding is a rotation, not a diagnosis.
`)
}

func runK2BindingsVerify(args []string) int {
	fs := flag.NewFlagSet("k2-bindings verify", flag.ExitOnError)
	path := fs.String("path", "", "path to agent_k2_bindings.json (default: resolved from PROBE_AGENT_K2_DB or beside --registry)")
	registry := fs.String("registry", "", "registry file whose directory holds the document (default: PROBE_REGISTRY or ./probe-registry.json)")
	fs.Parse(args)

	docPath := *path
	if docPath == "" {
		reg := *registry
		if reg == "" {
			reg = os.Getenv("PROBE_REGISTRY")
		}
		if reg == "" {
			reg = "probe-registry.json"
		}
		docPath = server.ResolveAgentK2BindingsPath(reg)
	}
	if docPath == "" {
		fmt.Fprintln(os.Stderr, "k2-bindings verify: no document path — pass --path, or a --registry whose directory holds agent_k2_bindings.json")
		return 2
	}

	rep, err := server.VerifyAgentK2BindingsFile(docPath)
	server.RenderK2BindingReport(os.Stdout, rep)
	if err != nil {
		// The error line carries the same words the boot refusal carries: one
		// vocabulary for the operator reading this and the boot log beside it.
		fmt.Fprintf(os.Stderr, "\nk2-bindings verify: %v\n", err)
		return 1
	}
	return 0
}
