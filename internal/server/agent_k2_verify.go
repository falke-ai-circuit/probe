package server

// P31-39 — the OPERATOR DIAGNOSIS half of the K2 binding document.
//
// P31-38 made a corrupt agent_k2_bindings.json boot-blocking on purpose: Start
// and StartTLS refuse to listen (server.go), loadFrom is all-or-nothing, and a
// failed load leaves ZERO pinned agents. That posture is correct and this file
// does not weaken it. What P31-38 left behind is its own open item: the recovery
// path is "repair the file by hand", and the only diagnostic is ONE boot log
// line that names the first entry Go's map iteration happened to visit.
//
// THE SHAPE DECISION, and why it is a CLI subcommand rather than a v1 endpoint
// (see cmd/probe/k2bindings.go for the surface itself):
//
//  1. The server REFUSES TO START over the exact document an operator needs
//     diagnosed. An authenticated endpoint therefore cannot answer in the
//     failure case that matters — it would require the outage to be over before
//     it could explain the outage.
//  2. The CLI precedent in this tree is real: cmd/probe/main.go dispatches
//     subcommands (serve/connect/relay/supervisor/guardian) to run* functions,
//     while cmd/probe-server/main.go is flat flags only. `probe <subcommand>`
//     is the established operator surface; a flag on probe-server is not.
//  3. require-api-auth defaults to FALSE (cmd/probe/serve.go:31), so an
//     endpoint would ship an unauthenticated read of every agent's enrolled
//     public key by default — a second, weaker decision this unit has no
//     business making.
//
// WHERE THE VALIDATION LIVES — auditAgentK2Bindings below is the ONE read path.
// loadFrom calls it and this file's report is built from it, so the diagnosis
// cannot drift from what boot actually enforces. A second parser written for
// the operator surface would eventually disagree with the loader, and the
// disagreement would surface as an outage the tool called healthy.
//
// WHAT THIS FILE DOES NOT DO: it does not drop, rewrite, quarantine or
// "repair" anything. Retiring a binding is a ROTATION event (P31-37 territory);
// P31-13 states the reason in loadFrom's own comment ("dropping it silently
// would make the next enrolment rotate a key some operator may already have
// published"). A repair that deletes an unparseable entry performs exactly that
// rotation, one operator flag poorer. So: verify only, and the diagnosis names
// the offending entry, the reason class, and where in the file it sits.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// k2FingerprintShortLen is how many fingerprint hex chars a diagnosis prints.
// Same width the enrolment log uses (Record's "fp=%s" with fp[:16]), so an
// operator comparing a verify line against a boot line compares like with like.
const k2FingerprintShortLen = 16

// k2BindingDiagnosis is one entry's verdict from the shared read path. It is
// unexported because it is an intermediate: the operator-facing shape is
// K2BindingEntryReport, filled from this by VerifyAgentK2BindingsFile.
type k2BindingDiagnosis struct {
	// Name is the doc key, trimmed — the spelling the loader would have used.
	Name string
	// PubB64 is the stored key material verbatim, so the report quotes the
	// bytes the operator has to look at rather than a paraphrase.
	PubB64 string
	// FP is SHA-256 hex of the DECODED key. Empty when the entry does not
	// decode: there is no honest fingerprint for bytes that are not a key.
	FP string
	// Err is why this entry cannot be pinned with; nil when it validates.
	Err error
	// Skipped marks an entry the loader ignores by design (empty agent name).
	// Reported, never hidden, and it does not compromise the document.
	Skipped bool
	// Binding is the doc value, carried so the loader can adopt the map only
	// after every entry has validated.
	Binding agentK2Binding
}

// k2BindingAuditResult is the whole-document verdict: the per-entry diagnoses,
// a document-level fault, and the map the loader may adopt (nil unless the
// document is entirely usable).
type k2BindingAuditResult struct {
	Path      string
	Exists    bool
	Version   int
	Entries   []k2BindingDiagnosis
	DocErr    error
	Adoptable map[string]agentK2Binding
}

// firstBad returns the first unusable entry, if any. Entries are appended in
// sorted-name order, so this answer is DETERMINISTIC — a boot refusal that named
// whichever entry map iteration reached first is how P31-38's single log line
// became un-actionable.
func (a k2BindingAuditResult) firstBad() *k2BindingDiagnosis {
	for i := range a.Entries {
		if a.Entries[i].Err != nil {
			return &a.Entries[i]
		}
	}
	return nil
}

// auditAgentK2Bindings is the SINGLE read path for agent_k2_bindings.json.
//
// It reads, parses, version-checks and decodes every entry WITHOUT adopting
// anything and without touching a Server — that is what makes it usable both at
// boot (loadFrom) and from a CLI that must not listen. The document-level
// refusals are the same three the loader has always had, in the same words:
// unreadable file, malformed JSON, newer document version.
func auditAgentK2Bindings(path string) k2BindingAuditResult {
	res := k2BindingAuditResult{Path: path, Adoptable: make(map[string]agentK2Binding)}

	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// First boot: nobody enrolled with a K2 yet. A valid empty state,
			// not a compromise — the loader's rule, and the report must not
			// invent a fault the server would not act on.
			return res
		}
		res.DocErr = fmt.Errorf("agent k2 bindings %s: unreadable: %w", path, err)
		return res
	}
	res.Exists = true

	var doc agentK2BindingsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		res.DocErr = fmt.Errorf("agent k2 bindings %s: malformed document%s: %w", path, jsonErrorPos(err, raw), err)
		return res
	}
	res.Version = doc.Version
	if doc.Version > agentK2BindingsDocVersion {
		// A newer writer's document may carry bindings this build cannot read.
		// Refusing beats loading a subset and believing it complete.
		res.DocErr = fmt.Errorf("agent k2 bindings %s: document version %d, this build reads %d",
			path, doc.Version, agentK2BindingsDocVersion)
		return res
	}

	// Sorted keys: the diagnosis must print in a stable order, and the loader's
	// "which entry is broken" answer must not depend on map iteration.
	names := make([]string, 0, len(doc.Bindings))
	for name := range doc.Bindings {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		b := doc.Bindings[name]
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			res.Entries = append(res.Entries, k2BindingDiagnosis{Name: name, PubB64: b.PubB64, Skipped: true})
			continue
		}
		pub, derr := decodeK2Pub(b.PubB64)
		if derr == nil && len(pub) != ed25519.PublicKeySize {
			derr = fmt.Errorf("decoded %d bytes, want %d", len(pub), ed25519.PublicKeySize)
		}
		if derr != nil {
			// A binding we cannot decode is not a binding we can pin with, and
			// dropping it silently would make the next enrolment rotate a key
			// some operator may already have published.
			res.Entries = append(res.Entries, k2BindingDiagnosis{Name: trimmed, PubB64: b.PubB64, Err: derr})
			continue
		}
		res.Entries = append(res.Entries, k2BindingDiagnosis{
			Name: trimmed, PubB64: b.PubB64, FP: k2Fingerprint(pub), Binding: b,
		})
		res.Adoptable[trimmed] = b
	}

	// ALL-OR-NOTHING (P31-38, preserved): a document with one unusable entry
	// yields NO adoptable map at all, never a map-order prefix of the valid ones.
	if res.firstBad() != nil {
		res.Adoptable = nil
	}
	return res
}

// jsonErrorPos renders where in the file a syntax error sits, as " (at line L
// col C)". For a hand-repair recovery path this is the difference between "the
// document is malformed" and knowing which line to open.
//
// Empty string when the error carries no usable offset (encoding/json only
// reports one for *json.SyntaxError), so the caller appends nothing rather than
// appending a guess.
func jsonErrorPos(err error, raw []byte) string {
	var se *json.SyntaxError
	if !errors.As(err, &se) || se.Offset <= 0 {
		return ""
	}
	off := int(se.Offset)
	if off > len(raw) {
		off = len(raw)
	}
	line := bytes.Count(raw[:off], []byte("\n")) + 1
	col := off - bytes.LastIndexByte(raw[:off], '\n')
	return fmt.Sprintf(" (at line %d col %d)", line, col)
}

// K2BindingEntryReport is one entry as the OPERATOR sees it.
type K2BindingEntryReport struct {
	// Name is the agent name the document keys this binding under.
	Name string
	// PubB64 is the stored key material exactly as the document carries it.
	PubB64 string
	// FP is the FULL SHA-256 hex of the decoded key; empty when undecodable.
	FP string
	// Err is the reason this entry cannot be pinned with; nil when it validates.
	Err error
	// Skipped marks an empty-name entry the loader ignores by design.
	Skipped bool
}

// K2BindingFileReport is the diagnosis of ONE binding document, produced
// without constructing a Server and without opening a listener.
type K2BindingFileReport struct {
	Path string
	// Exists is false for a missing document — a valid empty state (first boot),
	// which the loader also accepts.
	Exists  bool
	Version int
	// BuildVersion is the schema version this build reads.
	BuildVersion int
	// Entries is every entry in the document, sorted by agent name.
	Entries []K2BindingEntryReport
	// Fault is a DOCUMENT-level refusal (unreadable, malformed, newer version)
	// and is distinct from a per-entry Err, because the operator's next action
	// differs: a fault means the file itself is wrong, an entry error means one
	// line of it is.
	Fault error
}

// ValidCount is how many entries the server could pin with.
func (r K2BindingFileReport) ValidCount() int {
	n := 0
	for _, e := range r.Entries {
		if e.Err == nil && !e.Skipped {
			n++
		}
	}
	return n
}

// BadCount is how many entries the document holds that cannot be pinned with.
func (r K2BindingFileReport) BadCount() int {
	n := 0
	for _, e := range r.Entries {
		if e.Err != nil {
			n++
		}
	}
	return n
}

// SkippedCount is how many entries the loader ignores (empty agent name).
func (r K2BindingFileReport) SkippedCount() int {
	n := 0
	for _, e := range r.Entries {
		if e.Skipped {
			n++
		}
	}
	return n
}

// Compromised reports whether the server would refuse to serve over this
// document: any document-level fault, or any entry it cannot decode. A missing
// document is NOT compromised — it is the empty first-boot state.
func (r K2BindingFileReport) Compromised() bool {
	return r.Fault != nil || r.BadCount() > 0
}

// K2FingerprintShort is the short fingerprint form a diagnosis prints: the same
// 16 hex chars the enrolment log line shows.
func K2FingerprintShort(fp string) string {
	if len(fp) <= k2FingerprintShortLen {
		return fp
	}
	return fp[:k2FingerprintShortLen]
}

// RenderK2BindingReport writes the operator-facing diagnosis to w.
//
// Kept in the server package beside the audit so the report's vocabulary is
// pinned to the audit's verdicts, and so a test can assert the exact text an
// operator sees. Every line an operator needs is here: the path, the document
// version, the entry count, one line per entry with its short fingerprint, and
// the offending entry named with its reason.
func RenderK2BindingReport(w io.Writer, r K2BindingFileReport) {
	fmt.Fprintf(w, "document : %s\n", r.Path)
	if !r.Exists {
		fmt.Fprintf(w, "state    : absent (first boot — the server starts empty; this is NOT a compromise)\n")
		fmt.Fprintf(w, "entries  : 0\n")
		fmt.Fprintf(w, "verdict  : OK — no binding document to validate\n")
		return
	}
	fmt.Fprintf(w, "version  : %d (this build reads %d)\n", r.Version, r.BuildVersion)
	fmt.Fprintf(w, "entries  : %d (%d valid, %d unusable, %d skipped)\n",
		len(r.Entries), r.ValidCount(), r.BadCount(), r.SkippedCount())

	for _, e := range r.Entries {
		switch {
		case e.Skipped:
			// Reported, never hidden: the loader ignores it, so an operator
			// wondering why agent "" is not pinned gets the answer here.
			fmt.Fprintf(w, "  - %-28s SKIPPED  empty agent name (the loader ignores this entry)\n", strconv.Quote(e.Name))
		case e.Err != nil:
			fmt.Fprintf(w, "  - %-28s UNUSABLE pub_b64=%q reason=%v\n", e.Name, e.PubB64, e.Err)
		default:
			fmt.Fprintf(w, "  - %-28s fp=%s\n", e.Name, K2FingerprintShort(e.FP))
		}
	}

	if r.Fault != nil {
		fmt.Fprintf(w, "fault    : %v\n", r.Fault)
		fmt.Fprintf(w, "verdict  : COMPROMISED — the server REFUSES to serve this document\n")
		return
	}
	if bad := r.BadCount(); bad > 0 {
		fmt.Fprintf(w, "verdict  : COMPROMISED — %d unusable entr%s; the server REFUSES to serve and pins NOTHING (all-or-nothing)\n",
			bad, plural(bad))
		return
	}
	fmt.Fprintf(w, "verdict  : OK — every entry validates; the server will serve these %d pin(s)\n", r.ValidCount())
}

// plural is the 1/other suffix for a count in a report line.
func plural(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

// VerifyAgentK2BindingsFile diagnoses the binding document at path and returns
// the report plus a non-nil error exactly when the server would refuse to serve
// over it.
//
// The returned error carries the SAME words the boot refusal carries (it is
// built from the same audit), so an operator who runs this and then reads the
// boot log is reading one vocabulary rather than two.
//
// Side effects: none. The document is read, never written — a diagnose step
// that mutated the file could not be trusted in front of a repair decision.
func VerifyAgentK2BindingsFile(path string) (K2BindingFileReport, error) {
	a := auditAgentK2Bindings(path)
	rep := K2BindingFileReport{
		Path:         a.Path,
		Exists:       a.Exists,
		Version:      a.Version,
		BuildVersion: agentK2BindingsDocVersion,
		Fault:        a.DocErr,
	}
	for _, d := range a.Entries {
		rep.Entries = append(rep.Entries, K2BindingEntryReport{
			Name: d.Name, PubB64: d.PubB64, FP: d.FP, Err: d.Err, Skipped: d.Skipped,
		})
	}
	if rep.Fault != nil {
		return rep, rep.Fault
	}
	if bad := rep.BadCount(); bad > 0 {
		// Name the offending entry in the error itself: a caller that only
		// prints err (a shell prompt, a script's stderr) still learns which
		// agent and which reason class, not merely "compromised".
		for _, e := range rep.Entries {
			if e.Err != nil {
				return rep, fmt.Errorf("agent k2 bindings %s: agent %q holds an unusable pub_b64: %v", path, e.Name, e.Err)
			}
		}
	}
	return rep, nil
}
