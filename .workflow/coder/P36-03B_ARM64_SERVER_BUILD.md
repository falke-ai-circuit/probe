# P36-03B — ARM64 PROBE-SERVER BUILD (rework r1)

```
unit: P36-03B
rework: r1 — answers P36-03BR (FIX-FIRST at 7577e4c) F1 + F2
workflow: wf_probe1
milestone: P36 — ARM64 PROBE-SERVER BUILD
owner: coder=ARM64-SERVER-BUILD-REWORK
head_at_fix: a225d9307eb3e0e5f1f1d00f2073c5f3eed6e2f8 (P36-03B commit; rework r1 changes no code, adds this artefact only)
suite: make vet exit 0 | make check-build-matrix exit 0 | make server-arm64 exit 0 on clean a225d93 → 16011155 B / sha256 40502274… (4 builds identical) | go test ./... NOT re-run in this rework
reviewed_by: pending-P36-03BS
verdict: NEEDS-REVIEW
verdict_sha_of_head: a225d93 (code head graded by P36-03BR) · rework commit d63574a (new main sha in the close report)
artefact: /opt/data/tmp/probe123/P36/P36-03B_ARM64_SERVER_BUILD.md
repo_copy: .workflow/coder/P36-03B_ARM64_SERVER_BUILD.md
```

## F1 — binary re-recorded from a CLEAN a225d93 worktree

Tree state (fresh worktree, no P32-04 working-tree file present):

```
$ git worktree add /opt/data/tmp/probe123/wt-p36-03b a225d93
Preparing worktree (detached HEAD a225d93)
…  (updating-files progress lines elided)
HEAD is now at a225d93 P36-03B: linux/arm64 probe-server build target + binary

$ git rev-parse HEAD
a225d9307eb3e0e5f1f1d00f2073c5f3eed6e2f8

$ git status --short
(no output — clean)
```

Build (verbatim):

```
$ make server-arm64
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 /opt/data/sdk/go1.23.12/bin/go build -trimpath -o ./build/probe-server-linux-arm64 ./cmd/probe-server/
EXIT=0

$ stat -c '%s bytes' build/probe-server-linux-arm64
16011155 bytes

$ sha256sum build/probe-server-linux-arm64
40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696  build/probe-server-linux-arm64
```

Reproducibility — identical bytes on re-run with a fresh GOCACHE, with `GOFLAGS=-mod=vendor`, and
with the default cache error-semantics (all from the same clean a225d93 worktree):

```
$ GOCACHE=<fresh dir> make server-arm64
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 /opt/data/sdk/go1.23.12/bin/go build -trimpath -o ./build/probe-server-linux-arm64 ./cmd/probe-server/
EXIT=0
16011155 bytes
40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696  build/probe-server-linux-arm64

$ GOFLAGS=-mod=vendor GOCACHE=<fresh dir> make server-arm64
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 /opt/data/sdk/go1.23.12/bin/go build -trimpath -o ./build/probe-server-linux-arm64 ./cmd/probe-server/
40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696  build/probe-server-linux-arm64
16011155

$ make server-arm64
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 /opt/data/sdk/go1.23.12/bin/go build -trimpath -o ./build/probe-server-linux-arm64 ./cmd/probe-server/
40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696  build/probe-server-linux-arm64
16011155 bytes
```

**Recorded binary (the pin):**

- build path: `build/probe-server-linux-arm64` in the clean worktree `/opt/data/tmp/probe123/wt-p36-03b` at a225d93
- record-only path in the main tree: `/opt/data/workspace-operative/probe/build/probe-server-linux-arm64` —
  holds the same bytes (`sha256sum` there: `40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696`), `build/` is git-ignored
- size: **16011155 bytes**
- sha256: **`40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696`**
- WITHDRAWN pin: `5fcf7f112f49c58b54c479bde6a8a9c8e65621e9423b6f704fdc1cb5d6b6b6d1` / 16011123 B

## R5 — did the previously recorded bytes come from a dirty tree?

**Yes in the only sense that is provable: they were not produced from the committed a225d93 tree, and
they are not reproducible from any tree state that still exists.** Measured:

- a225d93 is Makefile-only (1 file, `Makefile`); its parent has identical Go sources, so a clean a225d93
  build is deterministic: 40502274e3a5705a2ebdd2c2325e5caa9071a4699a5f5424e813044fbad13696 / 16011155 B, four builds (two caches, ±`-mod=vendor`).
- a225d93 was committed `2026-12-26 16:20:57 +0000`. P32-04's uncommitted files (`cmd/probe/connect.go`,
  `internal/agent/agent.go`, `internal/agent/agent_sec.go`, `internal/agent/targets.go`) appeared in the
  main tree later (~16:35, recorded in P36-03BR F1); that dirty tree builds 16,000,644 B — not 16,011,123.
- The original unit built in the main working tree (prior artefact: "binary bytes produced from the same
  source tree before commit"), so the recorded bytes came from a working-tree state that matched neither
  a225d93 clean nor the later P32-04 dirty tree. That state was never captured and cannot be reconstructed;
  the exact file(s) behind the 32-byte delta are unidentified.
- Excluded variant: untrimmed build (`-trimpath` omitted) → 16015573 B /
  `7933f3cc73e8171e168af5f770021e1efe2bef274e767364aa4077c770be1621`.

The old pin is withdrawn; the pin is the clean a225d93 build above. Process rule for future binary records:
build in a `git worktree` at the committed sha, never in the dirty main tree.

## F2 — quoted outputs, verbatim and full

`readelf -h build/probe-server-linux-arm64` (`file` is not installed on this container):

```
ELF Header:
  Magic:   7f 45 4c 46 02 01 01 00 00 00 00 00 00 00 00 00 
  Class:                             ELF64
  Data:                              2's complement, little endian
  Version:                           1 (current)
  OS/ABI:                            UNIX - System V
  ABI Version:                       0
  Type:                              EXEC (Executable file)
  Machine:                           AArch64
  Version:                           0x1
  Entry point address:               0x85ac0
  Start of program headers:          64 (bytes into file)
  Start of section headers:          400 (bytes into file)
  Flags:                             0x0
  Size of this header:               64 (bytes)
  Size of program headers:           56 (bytes)
  Number of program headers:         6
  Size of section headers:           64 (bytes)
  Number of section headers:         23
  Section header string table index: 20
```

```
$ readelf -l build/probe-server-linux-arm64 | grep -c INTERP
0

$ strings -a build/probe-server-linux-arm64 | grep -c '1\.20\.13'
1
```

`go version -m` — full 13-line output (bare `go` is not on PATH here, so the pinned toolchain was called by path):

```
$ /opt/data/sdk/go1.23.12/bin/go version -m build/probe-server-linux-arm64
build/probe-server-linux-arm64: go1.23.12
	path	github.com/falke-ai-circuit/probe/cmd/probe-server
	mod	github.com/falke-ai-circuit/probe	(devel)	
	dep	github.com/gorilla/websocket	v1.5.3	
	dep	golang.org/x/crypto	v0.23.0	
	build	-buildmode=exe
	build	-compiler=gc
	build	-trimpath=true
	build	DefaultGODEBUG=asynctimerchan=1,gotypesalias=0,httpservecontentkeepheaders=1,tls3des=1,tlskyber=0,winreadlinkvolume=0,winsymlink=0,x509keypairleaf=0,x509negativeserial=1
	build	CGO_ENABLED=0
	build	GOARCH=arm64
	build	GOOS=linux
	build	GOARM64=v8.0
```

## Suite evidence (R3) — re-run in the clean a225d93 worktree

```
$ make vet
/opt/data/sdk/go1.23.12/bin/go vet ./...
VET_EXIT=0

$ make check-build-matrix
GOOS=windows GOARCH=amd64 ./cmd/probe-client/
GOOS=windows GOARCH=amd64 ./cmd/probe/
GOOS=linux GOARCH=amd64 ./cmd/probe-client/
GOOS=linux GOARCH=amd64 ./cmd/probe/
GOOS=darwin GOARCH=amd64 ./cmd/probe-client/
GOOS=darwin GOARCH=amd64 ./cmd/probe/
build matrix OK (windows/linux/darwin amd64 x probe-client/probe)
MATRIX_EXIT=0
```

Full-output files: `/opt/data/tmp/probe123/P36/p3603b_vet.txt`, `p3603b_matrix.txt`,
`p3603b_goversionm.txt`, `p3603b_readelf_h.txt`, `p3603b_sha.txt`, `p3603b_size.txt`.

`go test ./...` — **NOT re-run in this rework.** This rework changes no source file (a225d93's tree is
untouched; the diff of r1 is the artefact only). The standing record is the earlier log
`/opt/data/tmp/probe123/P36/P36-03B_go_test.log`: 12 ok, 0 FAIL, exit 0, `internal/server 509.752s`
(graded against the artefact text by P36-03BR G5, not re-run there either). Note `internal/server` is
load-sensitive on this host (its flake/timeout history appears in P32-04's log); a re-run may need
`-timeout 1800s`.

## Carry notes (from P36-03BR)

- N1 `build/` is git-ignored — the binary is record-only, as the brief asked; the commit carries the target, not the bytes.
- N2 `go test ./...` not re-run here (see above) — stated plainly, not claimed green by this rework.
- N3 The build matrix (`matrixPlatforms`, `internal/server/build_matrix.go:147-151`) is CLIENT-scoped and was
  left unchanged; no server arch was added to it (parent brief item 3).
- N4 Nothing has executed the arm64 binary on a target host (no qemu-aarch64 on this container; P36-03I owns
  the deploy/run unit against dietpi-arr).

## Open item

The arm64 server binary is built, recorded and pinned to a clean a225d93 build, but no arm64 host has run it
(P36-03I: ship `build/probe-server-linux-arm64` to dietpi-arr and exercise a live handshake).

P36-03B REWORK — /opt/data/tmp/probe123/P36/P36-03B_ARM64_SERVER_BUILD.md · sha d63574a · binary 16011155 B / 40502274 · open: arm64 binary not yet executed on dietpi-arr (P36-03I)
