# AGENTS.md — direction for AI agents working in this repo

Ground rules for any AI assistant (or human) working on SnitchList.

## 1. What this project is

**SnitchList** is a self-hosted party game: it pulls request history (and
optionally watch data) from a media server stack — a Seerr request manager,
Tautulli watch tracker, and Plex for login — and asks players to guess
**which user requested** (and later, optionally: *who watched*) a given
title. Go backend, single static binary, pure-Go SQLite, embedded
templates, htmx frontend. The name is deliberately generic: it references
no upstream project.

## 2. `ai-specs/` — the intent record (READ THIS FIRST)

All design docs, implementation plans, and significant decision records
live in **`ai-specs/`** at the repo root:

- **Naming:** `YYYYMMDD-<slug>.md`, date prefix = the day the spec was
  written, so `ls` sorts chronologically (newest last).
- **Start every session by reading the specs**, oldest first. They are the
  memory of this project.
- **Preserve INTENT.** A spec records *why* a change was made — the problem,
  the reasoning, the tradeoffs accepted — not just what shipped. Intent is
  the first thing lost to time; every spec exists to prevent that loss.
  When you change behavior, write (or append to) a spec explaining the
  intent behind it.
- Specs are **append-only history**: never delete or rewrite an old spec to
  hide a mistake. Supersede it with a new one and cross-reference.
- The original design doc (`20261211-snitchlist-design.md`) is spec #1 and
  remains the architectural source of truth until it is explicitly
  retired; milestones and decisions are numbered there (D1, D2, … M0…M8).

## 3. Language & inclusivity

- **Non-gendered pronouns everywhere: they/them.** Never assume gender,
  never default to masculine. This applies to code comments, commit
  messages, specs, UI copy, test fixtures, and docs.
- Fixtures and examples use **made-up names**; never commit real names,
  usernames, emails, account ids, API keys, tokens, or real domains. Use
  `example.com` for domains and `*.invalid` for synthetic emails.
- Tone principle for anything user-facing: **kind, never mean.** Metrics
  celebrate; they don't shame.

## 4. Engineering rules

- **TDD is mandatory.** Every behavior is pinned by a test before (or as)
  it ships. New behavior without a test is not done.
- **Before every commit:** `make test` (go vet + `go test -race ./...`) and
  `make vuln` (govulncheck) must pass.
- **Migrations are additive and numbered** (`migrations/000N_*.sql`);
  never edit a migration that has shipped.
- **Privacy is the product's spine.** Watch data is aggregate-only (counts
  and min/max timestamps; never per-user watch events). Opt-out removes a
  user from the pool and deletes their rounds; the §13-style no-leak test
  suite must keep passing. Security: keep the hardened CSP (no inline
  scripts), rate limits, and the container hardening in `compose.yaml`
  intact; treat any change that weakens them as needing explicit human
  approval.
- **No secrets in the repo.** `.env` is gitignored; examples go in
  `.env.example` with placeholder values only.
- Single-node, 2–5 player scale is the design target; don't add
  infrastructure the design doc doesn't call for without a spec.

## 5. Quick map

```
cmd/snitchlist/        main: config, sync loops, wiring
internal/config/       env parsing + validation
internal/store/        SQLite open + embedded migrations
internal/seerr/        request-manager API client
internal/tautulli/     watch-tracker API client
internal/plexauth/     Plex PIN login (swappable interface)
internal/sync/         request/media/user sync
internal/watchsync/    aggregate-only watch sync
internal/game/         rounds, hints, scoring, challenge sets, seasons
internal/privacy/      opt-out, hide, export, delete, audit log
internal/web/          HTTP layer, templates, middleware, security
migrations/            0001..00NN schema history
ai-specs/              the intent record (see §2)
```

## 6. Workflow

1. Read the relevant specs in `ai-specs/`.
2. Write/extend the test that pins the intended behavior.
3. Implement; keep the diff tight and the commit messages meaningful.
4. `make test && make vuln`, then commit.
5. If the change alters intent (behavior, privacy, security, naming),
   add or update an `ai-specs/YYYYMMDD-*.md` describing the *why*.

### Branches, PRs, and the playtest rhythm

- Work in branches and open a PR for review. No direct commits to main.
- **The local container is the playtest rig.** Workflow rule added
  20261225, after a PR was opened before anyone had run the code. The
  rhythm, in order: make the change on the local branch → rebuild the
  local dev container from that branch (`docker compose up -d --build`
  against the repo-root `compose.yaml`, which publishes localhost:8080
  only) → the owner playtests and verifies against the local instance →
  **only then** push the branch and open the PR. Tests are necessary but
  not sufficient: visual and feel changes, and anything a human must
  exercise by hand, are invisible to CI.
- Push to the PR once local playtest has borne out the change. CI (required
  `test` check on main) then guards the merge.
- **Merges are human-only.** The agent never merges a pull request — not to
  land a fix, not to "wrap up" a release — unless the owner explicitly asks
  for that specific merge in writing. Opening the PR, pushing, and reporting
  status is the agent's lane; clicking merge is the owner's.
- Releases are pressed on demand via the `release-dispatch` workflow (the
  button, or `gh workflow run release-dispatch.yml`), never by pushing tags
  by hand. Its guardrails (VERSION ahead of tags, no existing tag, actor
  recorded) are the release policy; `dry_run` tests them safely.
- Repo content never describes deployment topology: which machine or
  instance runs what is an implementation detail of the operator. Refer to
  deployments neutrally ("a deployment", "an instance", "the running
  instance") or not at all, in docs, copy, and comments alike.

### Voice: commits, PRs, and player-facing copy

- Write commits and PRs in the present imperative, like an engineer working
  on this project — because that is what they are.
- Attribute feedback to its source, not to a person: "playtest feedback
  20261214", or just "feedback". Design calls that did not come from
  playtest read as "design decision <date>". No "owner reported", no
  "owner 20261214".
- Player-facing copy speaks the player's language: question *types*, not
  internal vocabulary ("chips", slugs, grains). Implementation terms stay
  in code and specs, never in UI strings.