# SnitchList

[![ci](https://github.com/glarizza/snitchlist/actions/workflows/ci.yml/badge.svg)](https://github.com/glarizza/snitchlist/actions/workflows/ci.yml)

A self-hosted party game that turns your media server watch and request history into quizzes:
**Who watched what? And who requested it?**

SnitchList syncs with your Plex stack — [Tautulli](https://tautulli.com) for
watch history and [Seerr](https://docs.seerr.dev/) for requests — then deals
short rounds of quick questions. One concept — **questions** — in seven
types; the rare three wait their turn on roughly a one-in-eight deal. Every
round ends in a recap: round and all-time accuracy counts, your toughest
question type, a "who are you most like?" peer comparison, and a house fact.
Between rounds
there's a leaderboard, a Hall of Achievements, and spoiler-free reveals.

Your data never leaves your network. All integration is read-only.

## A look around

Here's a few screenshots showing the app integrated with your watch/request
history. Rounds deal one question at a time; each card wears its
question-type chip, and reveals carry the correct title's artwork whenever a
single title is the answer.

| | |
|---|---|
| ![](docs/screenshots/letsplay.png) | ![](docs/screenshots/leaderboard.png) |
| ![](docs/screenshots/reveal-bonus.png) | ![](docs/screenshots/bonus-other-title.png) |
| ![](docs/screenshots/settings.png) | ![](docs/screenshots/admin.png) |

## Question types

Seven questions, one concept. Each card shows one question and its answer
choices; you pick one option, and the reveal explains the fact behind it.

- **Watched** — "Who watched this title?" Pick the housemate who watched it.
  Everyday rotation.
- **Didn't Watch** — "Who has NOT watched this title?" Pick the housemate who
  hasn't. Only dealt when at least five people have watched, so the question
  stays fair. Everyday rotation.
- **Which title?** — "Which of these titles has this person watched?" The
  choices are titles; the fact is about a person. Everyday rotation.
- **Matchup** — two titles side by side, posters and all. The card asks which
  one MORE people watched — or sometimes FEWER — so you are comparing two
  titles' watch counts, never two people's. One guess only: a wrong first
  pick is the answer. Everyday rotation.
- **Requested?** — "Who requested this content in Seerr?" Pick the housemate
  who put it on the request list. Rare: dealt on about one deal in eight.
- **Also requested?** — "What else has this person requested in Seerr?" The
  choices are titles from that person's request list; the fact is what they
  asked for, not who they are. Rare: about one deal in eight.
- **How many watched?** — "How many people watched this title?" The choices
  are four fixed buckets (0, 1, 2, 3+); pick the bucket the real count falls
  in. Rare: about one deal in eight.

Everyday types rotate through the round; the rare three wait for the
one-in-eight gate. Hints are per type — 50/50 trims wrong answers, the
fingerprint shows one thing the person also watched — and each hint costs
points.

## How a round works

- A round is a handful of questions (default 5, `ROUND_QUESTIONS`). Everyday
  types rotate; the rare three deal on the one-in-eight gate.
- A wrong guess earns exactly one retry at the default settings
  (`GUESSES_PER_ROUND=2`); a correct retry scores half.
- Points shrink with each wrong guess and each hint; streaks of first-try
  answers build a best-streak stat.
- The recap shows big all-time counts first (questions asked, correct,
  missed, first-try, points, rounds) with percentages as a secondary cue,
  plus this round's own line.
- Questions prefer content you haven't been shown yet, so playtests stay
  fresh; a correct guess reveals only the option you picked, never the rest
  of the answer set.

## Deploy

Requirements: Docker with the compose plugin, plus reachable Tautulli (watch
history — the game's question source) and Seerr (requests) instances.

### From the registry (recommended)

```sh
cp .env.example .env        # fill in SEERR_API_KEY / TAUTULLI_API_KEY
echo "SNITCHLIST_VERSION=v0.19.0" >> .env   # pick a release tag
docker compose -f compose.release.yaml up -d
```

### From source

```sh
git clone https://github.com/glarizza/snitchlist && cd snitchlist
cp .env.example .env        # fill in keys
make docker-build           # builds and stamps snitchlist:local
docker compose up -d
```

Either way the SQLite database lives in a named volume (`snitchlist-data`),
never a bind mount. Check what's running at `http://host:8080/healthz`
(includes the version) or in the page footer.

## Configuration

All config is environment variables; see `.env.example` for the full list.
The important ones:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SEERR_URL` / `SEERR_API_KEY` | — | Request manager (Seerr) endpoint and API key |
| `TAUTULLI_URL` / `TAUTULLI_API_KEY` | blank = disabled | Watch history source; the game's facts come from here |
| `APP_URL` | — | Public URL of the instance |
| `LISTEN_ADDR` | `:8080` | Listen address |
| `DATA_DIR` | deployment choice | Where the SQLite database lives (the container uses `/data`) |
| `TZ` | — | Timezone for timestamps |
| `LOG_LEVEL` | `info` | Log verbosity |
| `SYNC_INTERVAL` | `15m` | Seerr + watch sync cadence |
| `DATA_START_DATE` | all history | Optional sync cutoff, `YYYY-MM-DD` |
| `OPTED_OUT_CAN_PLAY` | `0` | Let opted-out users play while their facts stay hidden |
| `MIN_DECOYS` | `1` | Minimum decoys per question |
| `ROUND_OPTIONS` | `6` | Options per question (min 4). Exceptions: Matchup is always 2; How many watched? always its four buckets |
| `GUESSES_PER_ROUND` | `2` | Attempts before the reveal (min 1): a wrong guess earns one retry by default. Matchup is always 1 |
| `ROUND_QUESTIONS` | `5` | Questions per round before the recap (3..30) |
| `REQUIRE_ADMIN_APPROVAL` | `0` | Park newly-synced users until an admin approves |
| `TRUST_PROXY_HEADERS` | `0` | Trust `CF-Connecting-IP` for rate limits (Cloudflare tunnel) |
| `ADMIN_PLEX_USERNAMES` / `ADMIN_PLEX_IDS` | — | Bootstrap game admins; see Admin |
| `SNITCHLIST_VERSION` | — | Image tag for `compose.release.yaml` (compose-only, not app config) |

`CLOUDFLARE_TUNNEL_TOKEN` is a compose-level concern (the tunnel container),
not app config.

## Privacy

- Everything runs on your network; nothing is sent anywhere except the
  read-only Tautulli/Seerr/Plex calls that sync needs.
- Per-user opt-out removes that user's facts, rounds, and stats; Settings
  offers export and delete-my-data.
- Watch facts are stored at the minimum level of detail the game needs (title/season
  level with first/last watched timestamps) — a stolen database yields game
  answers, not a diary.
- Admins can reset question history (for fresh playtests) without losing
  users, custom display names, or watch facts.
- Logs carry forensic context — client IP, user agent, request id — so an
  incident can be reconstructed; container logs are rotation-capped (10m × 3
  files). Player IPs therefore appear in logs: a trade-off the operator
  should understand before exposing the app beyond their network.

## Admin

Admins reach the admin screen: per-user opt-out, display-name overrides,
question-history resets, sync triggers, and promoting game admins.

There are three ways a user becomes an admin:

1. **Seerr admin bit** — sync marks `is_admin` for every Seerr user who has
   the administrator permission, on every sync.
2. **Plex identity env** — `ADMIN_PLEX_USERNAMES` (comma-separated Plex
   usernames, matched case-insensitively) or `ADMIN_PLEX_IDS` (exact Plex
   user ids, the stable fallback). This is the bootstrap hatch: a fresh
   install has no game admin yet and (often) no Seerr admin bit either,
   so nobody can promote anybody until one of these exists. Set it in
   `.env` before the first boot (or add it and restart), then — if you
   prefer — remove it again once a game admin has been promoted in the UI.
   (Identity is Plex-anchored because login runs through Plex: it is the
   one identity guaranteed present on every install, with or without
   Seerr.)
3. **Game admin flag** — an existing admin promotes someone from the admin
   screen (D20 delegation); that survives syncs and needs no env.

Without any of the three on a fresh database there is no admin at all, and
the admin screen stays closed to everyone — by design, but annoying enough
that the env hatch is the documented first-boot path.

On single-source installs (Tautulli only, no Seerr configured) there is no
Seerr roster to vet housemates, so an unknown Plex login is parked for
approval rather than rejected: an admin approves the new account from the
admin screen and the game opens to it.

## Releases

Releases are pressed on demand, never pushed automatically: see
[Cutting a release](#cutting-a-release) below. Tags matching `vX.Y.Z` run in
GitHub Actions: [goreleaser](https://goreleaser.com/)
publishes release binaries, and Docker build-push-action publishes the
multi-architecture container to the GitHub Container Registry as
`ghcr.io/glarizza/snitchlist:vX.Y.Z` (and `:latest`). `compose.release.yaml`
runs exactly one of those tags.

### Cutting a release

Merging to `main` never releases anything. When the work is ready, press the
button: **Actions → release dispatch → Run workflow**. Only collaborators with
write access are offered the button, and the workflow re-checks its own
guardrails before touching anything:

- `VERSION` on `main` is bare semver (`x.y.z`) and ahead of the newest tag,
  so a forgotten bump cannot ship a stale version
- no tag already exists for that version — releases are immutable; bump
  instead of re-cutting, and an existing tag is an error with instructions,
  not a silent overwrite
- the run records who pressed it in the run summary, and the annotated tag
  message carries the same, so the release always names its presser

A `dry_run` input exercises every guardrail without pushing a tag, which is
how the button itself gets tested. Pressing for real tags `main` and calls the
release pipeline directly: a tag pushed with the workflow's own token can never
trigger another workflow (GitHub anti-recursion), so the chain is an explicit
reusable-workflow call. The tag-push trigger remains for manual compatibility.

## License

MIT — see [LICENSE](LICENSE).