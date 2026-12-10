# IMAGE-PUBLISH — the committed tag-path image pipeline

**Status:** normative for `.github/workflows/image-publish.yml`.
**Provenance:** written at `p31-147/ci-publish` / `69096fa`, from measurements taken
on that tree (docker buildx v0.36.0 / BuildKit v0.35.1, LXC 100, builder
`p31builder`, linux/amd64 host with qemu-aarch64 binfmt). Every number in §5 was
produced by a command quoted beside it; nothing here is inferred from intention.

---

## 1. What actually produces an image for this repo

Two committed workflows can produce `ghcr.io/falke-ai-circuit/probe`, and they are
not interchangeable:

| workflow | trigger | what it writes | what it refuses |
|---|---|---|---|
| `docker.yml` | push to `main` / `r119-build`, push of `v*`, dispatch | `<full-sha>`, `<semver>`, tag name | any build whose revision sha carries no `v<semver>` tag (P24-03 Guard B) |
| `image-publish.yml` | push of `v*`, dispatch | `sha-<short>` only | any push from a ref that is not a `v*` tag |

`build.yml` produces no image at all: vet, build, test on `main` and PRs, then stops.

The "host never builds" rule lives in `docker-compose.yml` (image pinned, no
`build:`), which is a separate unit. This document covers only what CI is allowed
to write and how that output is verified.

## 2. Coexistence with `docker.yml` — why a second workflow, and what it may not do

`docker.yml` already publishes the release image on a tag push. Run `48246701890`
(tag `v1.20.10` → `4727552`, 2026-12-09) is green through both guards and the push
step, and the published index carries
`org.opencontainers.image.revision = 4727552070ced3b64b4e2878cba2a5df525a6ffe`
on `linux/amd64` **and** `linux/arm64` (read back from ghcr with a pull token, §5).
So any claim that release images are produced outside the committed CI is false for
this tag, and `image-publish.yml` does not claim to be the sole producer.

What `docker.yml` cannot do is publish a commit that has no `v<semver>` tag. That
refusal is the point of Guard B, and it fires on every push to `main`: run
`48552717871` at `69096fa` is red at the guard step with

```
GUARD-FAIL: Guard B: no tag 'v1.20.10' exists; image …:guards-probe
(revision 69096fa…, version 1.20.10) cannot claim release identity
```

`docker.yml` checks out with `fetch-depth: 1`, and the guard script (which runs both
guards) executes in the *Guard A* step — before that workflow's own
`git fetch --tags`. A depth-1 clone therefore has no tags to see, and the step
fails before any push can happen. The gate is correct for a release claim and
useless as a pre-tag proof.

`image-publish.yml` exists for exactly three things, and nothing else:

1. **A companion tag `sha-<short>`.** `docker.yml` writes the full sha, the semver
   and the tag name; it has never written the short-sha form. Writing a ref that
   `docker.yml` already writes would be a race with no upside, so this workflow
   writes *only* `sha-<short>` (`Compute tags` step, `type=sha,prefix=sha-` with
   `flavor: latest=false`).
2. **A dispatch lane that proves the multiarch build without a tag.** On a
   non-tag ref the build runs with the same `--platform linux/amd64,linux/arm64`
   set and exports `type=oci`, so the manifest list is inspectable on any commit
   instead of only on a release tag. `PUBLISH` is
   `startsWith(github.ref, 'refs/tags/')` and gates the login, the `--push` and
   the registry-side verification together, so the three cannot diverge.
3. **A hard both-platforms gate on the produced index** (§5), which fails the job
   instead of trusting that `--platform` was honoured.

`docker.yml` is left byte-identical by this unit. It is not "fixed" here, and its
behaviour — including the guard refusal above — is not something this workflow
may change.

## 3. Trigger shape and the publish gate

```yaml
on:
  push:
    tags:
      - 'v*'
  workflow_dispatch:
```

`workflow_dispatch` is only offered by GitHub once the workflow file exists on the
**default branch** (`main` here). This branch is `p31-147/ci-publish`, so on it the
dispatch lane is not yet reachable; the push trigger is. Merging to `main` is what
makes dispatch available, and this document does not pretend otherwise.

## 4. Provenance the image must carry

- `org.opencontainers.image.revision` — stamped by the Dockerfile from the
  `GIT_SHA` build arg, which the workflow passes as `${GITHUB_SHA}`. The build step
  greps the Dockerfile for that exact wiring before building, so an edit that drops
  the label fails the job rather than shipping an anonymous image.
- `org.opencontainers.image.version` — the Semver literal read from
  `internal/version/version.go` at that commit (`1.20.10` at `69096fa`), never the
  tag text and never a hand-written value.
- The tag/source/commit assertion step refuses a `v*` push whose tag is not
  `v<semver>` from the tree, or whose tag resolves to a different commit.

## 5. Measured: what a multiarch index looks like, and what one arch looks like

All commands run on the tree at `69096fa` with
`--build-arg GIT_SHA=69096fa18ad8f34b3005ca41e01ed0561e565066 --build-arg VERSION=1.20.10`.

**5a. Two arches, exported with `--output type=oci` (the workflow's own path).**

```
docker buildx build --builder p31builder --platform linux/amd64,linux/arm64 \
  --build-arg GIT_SHA=… --build-arg VERSION=1.20.10 \
  --output type=oci,dest=/tmp/p31147/multi.tar .
# export finished: manifest list sha256:7f867a90bdb7bab774a9937868aab48d7ab0cef4343063a611b38e505edf8670
# multi.tar = 428,350,976 bytes
```

`index.json` inside that tar has **one entry and it carries no `platform`** — it is
a wrapper whose single descriptor (mediaType `application/vnd.oci.image.index.v1+json`)
points at the real manifest list blob. Following that blob one level:

```
nested entries: 4
  - linux/amd64      sha256:a2550f102257d95…
  - linux/arm64      sha256:45989c952bc3191…
  - unknown/unknown  sha256:dc77352b39eb8c3…   ← provenance attestation
  - unknown/unknown  sha256:4a1f1705f12eab4…   ← provenance attestation
PLATFORMS: ['linux/amd64', 'linux/arm64']
```

With `--provenance=false` the same build yields `index.json` → nested list of
**2** entries, `linux/amd64` + `linux/arm64`, and nothing else. The wrapper shape
is unchanged, which is why the verification step walks one level rather than
reading `index.json` alone. A verifier that stops at `index.json` reports a false
FAIL on a correct multiarch build — that is the defect this step was written to
avoid, and it is why §5b matters.

**5b. Falsifier — one arch must not look like two.**

```
docker buildx build --builder p31builder --platform linux/amd64 … \
  --output type=oci,dest=/tmp/p31147/single.tar .
# single.tar = 216,251,392 bytes

index.json entries: 1
  - linux/amd64
PLATFORMS: ['linux/amd64']
VERDICT: FAIL missing ['linux/arm64']
```

Note the asymmetry: the single-arch export writes the platform entry **inline** in
`index.json`, while the two-arch export writes a wrapper. So "no platform in
`index.json`" means *wrapper*, not *single-arch* — and the verification step
therefore descends exactly one level and then applies the same both-platforms test.
A one-arch build cannot produce a two-platform list; this is the measurement that
makes the two-entry result meaningful.

**5c. The revision label names the commit.**

```
docker buildx build --builder p31builder --platform linux/amd64 --load -t probe:p31147-amd64 .
docker inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' probe:p31147-amd64
-> 69096fa18ad8f34b3005ca41e01ed0561e565066        (40 hex chars)
docker inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' probe:p31147-amd64
-> 1.20.10
docker run --rm --entrypoint /app/probe probe:p31147-amd64 --version
-> PROBE v1.20.10
```

The value is `${{ github.sha }}` passed as `GIT_SHA`, not a literal: the Dockerfile
line is `org.opencontainers.image.revision="${GIT_SHA}"` (Dockerfile:44), and the
workflow's `--build-arg "GIT_SHA=${GITHUB_SHA}"` is the only source for it.

**5d. The registry state this reconciles against (read back, not assumed).**

```
GET ghcr.io/v2/falke-ai-circuit/probe/manifests/v1.20.10   → OCI index, 4 entries
  linux/amd64   revision=4727552070ced3b64b4e2878cba2a5df525a6ffe version=1.20.10 created=2026-12-09T06:51:39Z
  linux/arm64   revision=4727552070ced3b64b4e2878cba2a5df525a6ffe version=1.20.10 created=2026-12-09T06:56:11Z
  unknown/unknown ×2 (attestation manifests)
index digest: sha256:46d2f05ae49b9ca1ef9f68f0e292826e20ba4e4a3fba836280f2adb9a688bc5e
```

## 6. What this unit does not prove

- No run of `image-publish.yml` has executed on GitHub. The multiarch index, the
  revision label and the single-arch falsifier in §5 were produced by the same
  buildx invocations on the same tree, locally — that is evidence about the
  pipeline's commands, not evidence that a workflow run succeeded. Nothing in this
  unit has pushed anything to ghcr.
- `docker.yml`'s depth-1/no-tags guard interaction (§2) is documented, not fixed;
  changing it is a separate decision about that workflow's gate.
- The Release (`goreleaser`) leg is covered by `.goreleaser.yaml` in the same
  commit; its schema is validated against goreleaser 2.20.6 and rejected by
  1.26.2, which is why `release.yml` now pins `version: '~> v2'` instead of
  `latest`.
