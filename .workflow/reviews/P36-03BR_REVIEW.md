# P36-03BR — GATE of P36-03B (linux/arm64 probe-server build)

```
unit: P36-03BR
workflow: wf_probe1
milestone: P36 — ARM64 PROBE-SERVER BUILD
owner: reviewer=GATE-ARM64-BUILD
reviewed_by: reviewer
verdict: FIX-FIRST
verdict_sha_of_head: a225d93
under_review: commit a225d93 (/opt/data/workspace-operative/probe main), artefact /opt/data/tmp/probe123/P36/P36-03B_ARM64_SERVER_BUILD.md (5341 B)
parent_brief: /opt/data/tmp/probe123/P36/brief_P36-03B.txt
```

VERDICT FIX-FIRST P36-03B_ARM64_SERVER_BUILD.md a225d93 suite: make vet exit 0 | check-build-matrix exit 0 | go test log 12 ok 0 FAIL (not re-run)

## Gate items — re-measured

**G1 build target** — clean worktree at a225d93 (`git worktree add <scratch>/wt-p36-03b a225d93`):
`$ make server-arm64` → `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 /opt/data/sdk/go1.23.12/bin/go build -trimpath -o ./build/probe-server-linux-arm64 ./cmd/probe-server/`, exit 0. Binary 16,011,155 B, sha256
`40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696`. Rebuilt a second time with
`GOCACHE=<fresh>` and once with `GOFLAGS=-mod=vendor` — same bytes all three times.

**G2 arch** — `readelf -h build/probe-server-linux-arm64`: `Class: ELF64`, `Type: EXEC (Executable file)`,
`Machine: AArch64`; `readelf -l | grep -c INTERP` = 0 (static, no interpreter); `strings -a | grep -c '1\.20\.13'` = 1.
`go version -m`: `go1.23.12`, path `github.com/falke-ai-circuit/probe/cmd/probe-server`, deps
`github.com/gorilla/websocket v1.5.3`, `golang.org/x/crypto v0.23.0`, build `CGO_ENABLED=0 GOARCH=arm64 GOOS=linux`.
`file` is not installed on this container (`command -v file` empty) — the artefact's ELF-header read is the right substitute.

**G3 matrix** — at a225d93: `make check-build-matrix` exit 0, last line `build matrix OK (windows/linux/darwin amd64 x probe-client/probe)`.
The matrix carries **no** arm64 server entry and the child left it that way deliberately: `matrixPlatforms`
(internal/server/build_matrix.go:146-150) is the CLIENT deployment matrix, and the parent brief item (3)
says "do not silently widen the client matrix" — adding a server arch there would violate the brief.
Scope statement in the artefact is therefore correct, citation `build_matrix.go:147-151` verified.

**G4 diff** — `git show --stat a225d93`: 1 file changed, `Makefile | 18 +++++++++++++++---`; no `.go`
file, no source behaviour change. The Makefile change is the new `server-arm64` target, `.PHONY`, and a
`GO123`/`GOCMD` path fix (Makefile:6-7) because `/opt/data/go/bin/go1.23.12` no longer exists on this
container (verified: `No such file or directory`) while `/opt/data/sdk/go1.23.12/bin/go` does. Needed for
the target and for `vet`/`cross` to run at all; no toolchain version changed (still go1.23.12).

**G5 artefact header** — `sha: a225d9307eb…`, `suite:` counts, `reviewed_by: pending`, `verdict: NEEDS-REVIEW`,
`verdict_sha_of_head: a225d9307eb…`, open item present. `P36-03B_go_test.log` matches the quoted suite block
(12 ok, 0 FAIL, EXIT=0). `make vet` re-run at a225d93 → exit 0, no output.

## FINDINGS

**F1 — recorded binary sha256/size does not reproduce from a225d93.** The artefact records
`size: 16011123 bytes` / `sha256: 5fcf7f112f49c58b54c479bde6a8a9c8e65621e9423b6f704fdc1cb5d6b6b6d1`; a clean
build of the committed tree yields 16,011,155 B /
`40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696` — 32 bytes and a different hash, three
builds identical. Fix: rebuild from a clean tree at a225d93 (`git worktree add … a225d93 && make server-arm64`)
and re-record path/size/sha from that build; if the recorded bytes came from a tree with uncommitted
P32-04 files present, say so (the main working tree has uncommitted cmd/probe/connect.go,
internal/agent/agent.go, internal/agent/agent_sec.go, internal/agent/targets.go since 16:35) and rebuild clean.
The shipped pin must be the sha of what a225d93 builds.

**F2 — quoted command outputs are abridged, not verbatim.** Artefact `go version -m` block prints only 6
lines (ends at `build -buildmode=exe`); the real output is 13 lines (adds `-compiler=gc`, `-trimpath=true`,
`DefaultGODEBUG=…`, `CGO_ENABLED=0`, `GOARCH=arm64`, `GOOS=linux`, `GOARM64=v8.0`). The check-build-matrix
quote is a single compressed line where the command prints 7 lines ending `build matrix OK (… )`. Fix: paste
full output, or mark elision with `…`.

## NOTES

- N1 build/ is git-ignored; I rebuilt it in the main tree (the P32-04 dirty tree gives 16,000,644 B) and then
  restored the clean a225d93 output there: `build/probe-server-linux-arm64` = 40502274… / 16,011,155 B.
- N2 `go test ./...` not re-run (10 min; internal/server alone 510 s); the child's log was checked against
  the quoted block, `make vet` was re-run (exit 0).
- N3 the binary is not in the commit (build/ ignored) — record-only, as the brief asked.
- N4 open item stands: nothing executed the arm64 binary on dietpi-arr (no qemu-aarch64 on this container).

P36-03BR FIX-FIRST — /opt/data/tmp/probe123/P36/P36-03BR_REVIEW.md · verdict FIX-FIRST · sha a225d93 · open: re-record binary size/sha from a clean a225d93 build (recorded 5fcf7f11…/16011123 does not reproduce: 40502274…/16011155) and quote outputs verbatim
