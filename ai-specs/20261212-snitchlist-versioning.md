# SnitchList versioning: VERSION file, build stamps, discovery

**Status:** IMPLEMENTED 2026-12-12 (rev 2 approved by owner as-is; public
landing-page version exposure explicitly approved). See §9.
**Date:** 2026-12-12.
**Rev 2 changes (owner review):** dropped the `version` subcommand (SnitchList
is a server, not a CLI — no subcommands exist); the app must **display** its
version in the UI (footer on every page + settings), showing official release
vs dev build with developer info (branch, commit); added a `GitBranch` stamp;
the stamped docker image tag is the immutable artifact, and compose can
**fetch by version** via a release override instead of building.
**Model:** follows the proven ggt pattern (`ai-specs/20260821-ggt-version.md`
as amended by `20260822-ggt-stamp-build-dev.md`), adapted to SnitchList's
shape: a long-running **server** in a distroless container, standard-library
`flag` CLI (no cobra), deployed via Komodo.

---

## 1. Problem statement

Today every snitchlist binary is anonymous. You cannot tell:

- **which version** a running container or `bin/snitchlist` is,
- **which commit / branch** it was built from, or
- **whether it is a release, a local build, or a bare `go build`**.

Nothing stamps anything: `make build`, the Dockerfile's builder stage, and
`compose.yaml` all compile with plain `-ldflags="-s -w"` and no version data.
The owner's stated needs:

1. Track the version in a **`VERSION` file** at the repo root — just the
   number (`0.1.0`); the `v` prefix is prepended when releases are tagged.
2. The version **embedded in the build args** of every build path (make,
   docker).
3. **Easy discovery**: the app itself displays the version (UI), plus ops
   surfaces (startup log, `/healthz`). It must show whether this is an
   **official release or a dev build**, with developer info (branch, commit)
   for dev builds.
4. **Local builds stamp the commit** so you can always answer "does the binary
   in `bin/` include feature X?" — the same traceability the owner demanded
   for ggt on 2026-08-22.
5. **Immutability** (the owner, rev 2): the stamp makes the built artifact —
   the docker image — carry its identity permanently. Compose should be able
   to **fetch by version** rather than necessarily stamping/building.

Phase 2 (explicitly **out of scope** here, see §5): a GitHub repo, goreleaser,
and GitHub Actions to build a docker image per version tag. This spec keeps
the ldflags targets and the `Build` mode field stable so phase 2 plugs in
without touching the version package.

## 2. Approach

```
   VERSION               (repo root, hand-edited, sole human source of truth)
   git HEAD + branch     (source of truth for "which commit, from where")
   @BUILD_TIME           (build date, injected by every build path)
        |
        v
   -ldflags -X  ------->  internal/version   (github.com/glarizza/snitchlist/internal/version)
                                 |
        +------------------------+------------------------+---------------------+
        v                        v                        v                     v
  app footer (every page)   startup log line          /healthz            image tag
  + settings page           (container logs)          "version"           snitchlist:vX.Y.Z
```

### 2.1 The human source: `VERSION`

A file `VERSION` at the repo root whose entire content is a semantic version
string, current: **`0.1.0`** (owner, rev 2: *just the number*; the `v` is
prepended at release-tag time — `v0.1.0` — never stored in the file). This is
the only place a human edits the version; every build path reads it. Trimmed
of whitespace/newlines at stamp time (`cat VERSION | tr -d '\n'`).

### 2.2 The stamp-able vars: `internal/version`

New package `internal/version/version.go`, mirroring ggt's plus a branch
field (the owner wants branch in dev-build identity):

```go
package version

// Stamp-able fields. Overwritten by -ldflags -X at build time.
var (
    Version   = "dev"     // semver (VERSION file); "dev" when source-built
    GitCommit = "unknown" // git --short hash; "unknown" when source-built
    GitBranch = "unknown" // branch HEAD was built from; "unknown" when source-built
    BuildDate = ""        // RFC3339 build time; "" when source-built
    Build     = "source"  // "source" | "dev" (make/docker via make) | "release" (phase 2)
)
```

The ldflags target is the real import path
`github.com/glarizza/snitchlist/internal/version.{Version,GitCommit,GitBranch,BuildDate,Build}`.
Sentinels (`dev` / `unknown` / empty date) are honest: a bare `go build`
reports itself as un-stamped instead of lying with zero values. The version
string stays **pure semver** (no `-dev` suffix); release-vs-local lives in
the separate `Build` mode field — same decision as ggt §2.2-of-stamp-build-dev.

Helpers: `Short()` one-liner (what `/healthz` and the startup log use),
`Lines(goVersion, goos, goarch)` rich report, `Stamped()`, and
`Footer()` — the UI string (see §2.4).

### 2.3 Build paths and what each stamps

| build path | Version | GitCommit | GitBranch | BuildDate | Build (mode) |
|---|---|---|---|---|---|
| bare `go build ./cmd/snitchlist` | `dev` | `unknown` | `unknown` | `""` | `source` |
| `make build` | `0.1.0` (VERSION) | `git rev-parse --short HEAD` | `git rev-parse --abbrev-ref HEAD` | now (RFC3339) | `dev` |
| `make docker-build` (docker build args) | `0.1.0` | short HEAD | current branch | now | `dev` |
| `docker compose build` (no args) | `dev` | `unknown` | `unknown` | `""` | `source` |
| phase-2 goreleaser/CI | tag version | tag sha | tag ref | tag date | `release` |

- **`make build` stamps** (reverses ggt's original "keep build un-stamped",
  adopting the 2026-08-22 amendment from day one): the day-to-day binary must
  be traceable — version baseline + exact commit answers "does `bin/` include
  the feature I just landed?"
- **Dockerfile** gains `ARG VERSION=dev`, `ARG GITCOMMIT=unknown`,
  `ARG GITBRANCH=unknown`, `ARG BUILDDATE=""`, `ARG BUILD=source`, injected
  into the same five `-X` flags of the builder stage's `go build`. Defaults
  are the honest sentinels, so an argument-less `docker build` (plain compose
  builds) still reports `source (un-stamped)` rather than faking a version.
- **`make docker-build`** passes `--build-arg VERSION=$(VERSION)
  GITCOMMIT=$(GITCOMMIT) GITBRANCH=$(GITBRANCH) BUILDDATE=$(BUILDDATE)
  BUILD=dev` **and tags the image twice**: `snitchlist:local` (dev
  convenience) and **`snitchlist:v$(VERSION)`** — the version tag is the
  immutable, stamped artifact.

Makefile shape (mirrors ggt):

```make
VERSION_FILE := VERSION
VERSION    ?= $(shell cat $(VERSION_FILE) 2>/dev/null | tr -d '\n' || echo 0.0.0)
GITCOMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
GITBRANCH   ?= $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)
BUILDDATE   ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
PKG_VERSION := github.com/glarizza/snitchlist/internal/version
BUILDMODE   ?= dev
LDFLAGS     := -trimpath -s -w \
               -X $(PKG_VERSION).Version=$(VERSION) \
               -X $(PKG_VERSION).GitCommit=$(GITCOMMIT) \
               -X $(PKG_VERSION).GitBranch=$(GITBRANCH) \
               -X $(PKG_VERSION).BuildDate=$(BUILDDATE) \
               -X $(PKG_VERSION).Build=$(BUILDMODE)
```

### 2.4 Discovery: the app shows its own version (rev 2)

SnitchList is a server, not a CLI — **no `version` subcommand, no `-version`
flag** (owner decision, rev 2). Instead the app *displays* its version where
a player or admin will actually see it, and it always says whether this is an
**official release or a dev build**:

1. **Footer on every page** — a shared `footer.html` partial included before
   `</body>` in all 20 templates (they are standalone HTML files today; the
   footer is one small muted line). Content by mode:

   - release: `SnitchList v0.1.0 · release`
   - dev build: `SnitchList v0.1.0 · dev build · branch main @ ede14e2 · 2026-12-12T18:03:11Z`
   - source build: `SnitchList · dev (un-stamped)`

   Max discoverability: whatever page someone is on — including the landing
   page and the login gate — carries the answer. (Exposure risk is the same
   class as the `/healthz` field: a version string and nothing else.)

2. **Settings page** — an "About this server" card repeating the same line;
   settings is where the owner expects to look.

3. **Startup log line** — first line of the slog JSON output at boot:
   `{"msg":"snitchlist 0.1.0 (commit ede14e2, branch main, built ..., build: release)"}`.
   The everyday ops path: `docker logs` / Komodo log view tells you what's
   deployed the moment it boots.

4. **`/healthz` version field** — `/healthz` is unauthenticated and is the
   remote-visible interrogation point of a distroless container (no shell to
   run anything in): add `"version"` (the `Short()` string, including branch
   for dev builds). No env data, no counts change — the existing no-env-leak
   test keeps guarding this.

### 2.5 The image as immutable artifact; compose fetches by version (rev 2)

The purpose of stamping (the owner, from the ggt work) is **immutability**:
the built artifact carries its identity, and whatever runs reports exactly
what was built.

- **`make docker-build`** produces the stamped, immutable image tagged
  `snitchlist:v$(VERSION)` (plus `snitchlist:local`).
- **`compose.yaml` (dev path)** is unchanged: local `build:` for convenience.
  Builds without Makefile args stay honestly un-stamped sentinels.
- **New `compose.release.yaml` (fetch path)** — an override with an `image:`
  reference and **no `build:` section**: it never builds or stamps, it only
  *runs a version you name*:

  ```yaml
  services:
    app:
      image: snitchlist:v${SNITCHLIST_VERSION:?set SNITCHLIST_VERSION (e.g. v0.1.0)}
  ```

  With `SNITCHLIST_VERSION=v0.1.0` in `.env`:
  `docker compose -f compose.yaml -f compose.release.yaml up -d` fetches by
  version instead of building. The version appears in exactly one new place
  (`.env`, per-deployment), never duplicated into tracked config.
- **Phase 2** changes only the image reference to
  `ghcr.io/glarizza/snitchlist:${SNITCHLIST_VERSION}` once CI publishes;
  nothing else moves.

### 2.6 Semver discipline

- Declare **`0.1.0`** now; commit the VERSION file in the same commit as this
  change lands.
- **New feature → minor** (`make version-minor`), **bug fix → patch**
  (`make version-patch`); `make version-major` exists for the day the
  contract breaks. Bump **in the same commit** as the code, so the stamp
  always points at what you ran. (Same discipline ggt adopted 2026-08-22.)
- The three bump targets rewrite `VERSION` in place; the developer commits it
  (reviewable change), and the next `make build` / `make docker-build`
  stamps it.
- Phase 2 tags releases `v$(VERSION)`; goreleaser reads the VERSION file.

## 3. Files to touch

| Path | Change |
|---|---|
| `VERSION` (new, repo root) | `0.1.0` — sole human-edited version source |
| `internal/version/version.go` (new) | stamp-able vars (incl. `GitBranch`) + `Short()` / `Lines()` / `Stamped()` / `Footer()` |
| `internal/version/version_test.go` (new) | formatting for source / dev / release modes; footer strings |
| `cmd/snitchlist/main.go` | startup log line includes `version.Short()`; pass version info to the web layer |
| `internal/web/` (healthz handler) | add `version` field to `/healthz` JSON |
| `internal/web/templates/footer.html` (new) + all 20 templates | shared footer partial, included before `</body>` |
| `internal/web/templates/settings.html` | "About this server" card with the version line |
| web tests | footer renders on rendered pages (login gate included); `/healthz` contains version; still no env leak |
| `Makefile` | version vars + `LDFLAGS` (five `-X` flags); stamped `build`; `docker-build` passes build args + tags `snitchlist:v$(VERSION)`; `version-patch/minor/major` bump targets; help text |
| `Dockerfile` | five `ARG`s + `-X` flags in the builder stage |
| `compose.release.yaml` (new) | fetch-by-version override (no `build:`), `snitchlist:v${SNITCHLIST_VERSION:?…}` |
| `.env.example` | document `SNITCHLIST_VERSION` for the release override |
| `ai-specs/20261212-snitchlist-versioning.md` | this doc |
| design doc §17 progress log | one-line entry when implemented |

Not touched: `compose.yaml` (dev path unchanged), `.goreleaser.yml`
(phase 2), CI workflows (phase 2), `internal/config` (no new env var —
`SNITCHLIST_VERSION` is compose interpolation only, never app config).

## 4. Decisions captured

- **VERSION file is the single human source**, holds the bare number
  (`0.1.0`); `v` is prepended at release-tag time only. *(owner, rev 2)*
- **Every make/docker build path stamps** version + commit + branch + date +
  mode; only the bare `go build` stays honestly anonymous.
- **Pure semver string**; release-vs-local is the `Build` mode field, never a
  version suffix.
- **No CLI version surface** — SnitchList has no subcommands; discovery is
  the app's own UI (footer everywhere + settings card), the startup log, and
  `/healthz`. *(owner, rev 2)*
- **The stamped image tag `snitchlist:vX.Y.Z` is the immutable artifact**;
  compose fetches by version via `compose.release.yaml` rather than
  stamping at fetch time. *(owner, rev 2)*
- **Commit hash** = `git rev-parse --short HEAD`; **branch** =
  `git rev-parse --abbrev-ref HEAD`; `unknown` fallbacks when git is
  unavailable (shallow/no-.git docker context).
- **Phase boundary:** no goreleaser/Actions/GitHub remote in this change;
  the ldflags target paths and `Build=release` mode are declared now so
  phase 2 adds config only, no code changes.

## 5. Out of scope (phase 2, after this ships)

- GitHub repo creation + push (with the harness SSH-key conventions).
- `.goreleaser.yml` (release stamps) and the **docker image per version tag**
  pipeline via GitHub Actions, pushing `ghcr.io/glarizza/snitchlist:vX.Y.Z`.
- `.github/workflows/` CI (test + release wiring).
- OCI image labels (`org.opencontainers.image.version` etc.) — natural fit
  for the phase-2 docker pipeline; noted, not done here.

## 6. Risks

- **Footer touches 20 templates:** mechanical `{{template "footer" .}}`
  insert; a rendering test pins that at least the landing page and one
  authenticated page carry the footer, guarding against a template that
  silently drops it. CSP is unaffected (no inline script/style).
- **Version string on public pages** (landing page, login gate): same
  exposure class as `/healthz` — a version + branch/commit for dev builds.
  Phase-2 releases show a clean `vX.Y.Z · release`, so dev branch/commit
  info never ships to players on a release build.
- **`/healthz` is unauthenticated** — exposing only the one-liner version
  string; no counts change, no env data (existing no-env-leak test guards).
- **VERSION trailing newline / BOM:** trimmed in the Makefile (`tr -d '\n'`)
  and in goreleaser later; tested.
- **git unavailable at build time:** `|| echo unknown` fallbacks, as ggt.
- **Two compose files can drift:** `compose.release.yaml` is a thin override
  (image only); the dev file remains the full definition.
- **Stale local binary/image:** after a bump, `bin/snitchlist` and
  `snitchlist:local` lie until the next make — the stamp + startup log make
  this visible, not silent.
- **Docker build cache:** the dependency layer (`go mod download`) sits above
  the new ARGs, so stamping changes don't force re-downloading modules.

## 7. Tests / acceptance

1. `go build ./cmd/snitchlist` → running it, the startup log reports honest
   `dev / unknown / source (un-stamped)`; footer shows
   `SnitchList · dev (un-stamped)`.
2. `make build` → startup log and footer show `0.1.0`, live short commit,
   branch, real RFC3339 date, dev-build marker.
3. `make docker-build` → image tagged `snitchlist:v0.1.0` **and**
   `snitchlist:local`; container `/healthz` reports `0.1.0` + commit;
   startup log carries the same line.
4. `docker compose -f compose.yaml -f compose.release.yaml config` with
   `SNITCHLIST_VERSION=v0.1.0` resolves to the versioned image and performs
   **no build**; without the var it fails loudly (`:?` guard).
5. `go test ./internal/version/...` covers source / dev / release formats and
   footer strings.
6. Footer test: rendered landing page and an authenticated page contain the
   version line; settings page contains the About card.
7. `/healthz` test updated and passing (version present; still no env leak).
8. Bump targets verified in sequence (`0.1.0 → 0.1.1 → 0.2.0 → 1.0.0`,
   restored), each followed by `make build` showing the new version.
9. Grep gate: literal `0.1.0` appears only in `VERSION` (and specs), not in
   tracked `.go` sources.
10. `make test && make vuln` green; no CSP/security-headers regression.

## 8. Questions — RESOLVED (owner review, 2026-12-12)

- **Q1 — `v` prefix:** RESOLVED. VERSION file is just the number (`0.1.0`);
  `v` is prepended with releases.
- **Q2 — `/healthz` version exposure:** RESOLVED. Yes, ship it.
- **Q3 — `version` subcommand / `-version` flag:** RESOLVED. **No** — not a
  CLI tool, no subcommands. Instead the app must display the version
  somewhere discoverable (footer and/or settings), reflecting official
  release vs dev build with developer info (branch, commit). Implemented as
  footer-on-every-page + settings card + startup log + `/healthz` (§2.4).
- **Q4 — compose:** RESOLVED. Compose fetches **by version** (immutable
  stamped image tag), not by stamping at fetch time; `compose.release.yaml`
  provides the fetch path, `compose.yaml` remains the dev build path (§2.5).

## 9. Implementation notes (2026-12-12)

Implemented, tested, and exercised end to end. Deviations/refinements over
the rev-2 draft, for the record:

1. **`vv` fix:** `compose.release.yaml` interpolates
   `snitchlist:${SNITCHLIST_VERSION}` — the env value includes the `v`
   prefix (matching the image tag). The draft's `snitchlist:v${…}` produced
   `snitchlist:vv0.1.0` (the same cosmetic bug ggt's release pipeline hit);
   caught by `docker compose config` during acceptance.
2. **`-trimpath` is a build flag, not a linker flag:** it lives on the
   `go build` command line, not inside `LDFLAGS` (first `make build` caught
   this).
3. **Footer scope:** the partial is included in the 12 full-page templates;
   htmx fragments (round/reveal/options/…) are swapped into pages and carry
   no footer of their own. A test pins "every `</body>`-bearing template
   includes the footer".
4. **Grep gate tightened:** the literal `0.1.0` appears only in `VERSION`,
   specs, and test fixtures — the doc-comment example in `version.go` uses
   a placeholder instead.

Verification log:

- `make test` (vet + race) and `make vuln` green.
- Bare `go build`: no version literal in the binary (honest un-stamped).
- `make build`: stamps `0.1.0` + `ede14e2` + `main` + date; startup log:
  `snitchlist 0.1.0 (commit ede14e2, branch main, built …, local build)`.
- `make docker-build`: tags `snitchlist:local` **and** `snitchlist:v0.1.0`;
  the image's own startup log carries the same stamped line.
- `SNITCHLIST_VERSION=v0.1.0 docker compose -f compose.yaml
  -f compose.release.yaml config` → `image: snitchlist:v0.1.0`, no build;
  missing var fails loudly via `:?`.
- Bump targets: `0.1.0 → 0.1.1 → 0.2.0 → 1.0.0`, restored to `0.1.0`.
- Footer/healthz/startup-log tests pin all three surfaces (incl. release
  mode exposing no commit hash; CSP-safe footer).