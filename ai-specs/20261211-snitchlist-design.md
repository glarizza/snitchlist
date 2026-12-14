# SnitchList Design Document

**Status:** Active (heading toward retirement — see §14)
**Owner:** the owner
**Last updated:** 2026-12-13
**Name:** SnitchList — generic name; integrates with a request manager
(Seerr), a watch tracker (Tautulli), and Plex for login. Repo/folder:
`snitchlist` (renamed 2026-12-13 from the original working name).

This document is the single source of truth for the project. Any session (human or agent) picking up the work starts here. Decisions recorded in this doc are final unless changed in this doc first.

---

## 1. Summary

A self-hosted web game for the users of a Plex server. It pulls request history from Seerr and asks players to guess **which user requested each movie or TV show**. It runs as an endless game, a shared daily challenge, and a yearly recap in the style of Spotify Wrapped ("you know Alfer's taste best").

Research (Dec 2026) found no existing app that does this. The nearest projects, Rewindarr (formerly plex-rewind), Wrapperr and EmbyWrapped, only show request statistics. None of them has a guessing game.

Impetus (the owner, Dec 2026): the year-in-review genre — Spotify Wrapped, YouTube Wrapped, and homelab spinoffs like Unwrapped — is fun because it reviews the content *we* consumed and reveals taste. Here the twist is **who asked for it**: different people are known for requesting certain things, so a guessing game over Seerr request history (show a title, pick the requester from 4–6 named options) doubles as a way for the community to learn each other's tastes.

## 2. Goals and non-goals

### Goals

- Make guessing who requested what fun and fast on a phone: one tap per round.
- Every Seerr user's requests are **in the game by default**. Any user can **opt out** at any time, and the opt-out takes effect immediately.
- Handle privacy requests properly: opting out, hiding individual titles, exporting your data and deleting your data. Users can do these themselves, and the admin can do them on someone's behalf.
- Run as one small container that fits the existing homelab setup (Proxmox, Komodo, Caddy).
- Keep the Seerr admin API key on the server only.

### Non-goals (v1)

- Jellyfin or Emby login. The Seerr API supports them, so this can come later.
- Watch-history statistics from Tautulli or Tracearr. This game is about requests only.
- Live multiplayer rooms or real-time head-to-head play.
- Generated share images. v1 shares text and emoji only.
- Public internet use beyond the people on the server.

## 3. Key decisions

| # | Decision | Rationale |
|---|---|---|
| D1 | **Go** backend, single static binary | the owner's preferred stack. Same pattern as the Seerr Signal relay. |
| D2 | **SQLite** through `modernc.org/sqlite` (pure Go, no cgo) | Simple storage, and the container can be distroless or scratch. |
| D3 | The SQLite file lives on a **local volume, never NFS** | the owner has hit SQLite-on-NFS corruption before, with the arr stack on the Synology. |
| D4 | Server-rendered `html/template` + **htmx** + a little vanilla JS for animations. Assets embedded with `embed` | No Node toolchain. One binary carries everything. |
| D5 | **Plex PIN login** (the same OAuth-style flow Tautulli, Wrapperr and Seerr use) | Players already have Plex accounts. The Plex user ID maps directly to a Seerr user. |
| D6 | Only Plex accounts that **match an active Seerr user** can log in | Keeps the game limited to people on the server. |
| D7 | The Plex token is **thrown away** after the identity lookup | Minimizes stored secrets. The app doesn't need Plex after login. |
| D8 | Include everyone by default; **opt out per user** | the owner's decision: "we are all friends," but opting out must be easy. |
| D9 | Opting out **removes the user everywhere**: their requests leave the pool, they never appear as a decoy, and past rounds whose answer was them are deleted | The only clean way to make an opt-out real. |
| D10 | The game unit is a **media item**, not a request. The answer is the **earliest requester** | Shows often get several requests (different seasons, 4K). See §6.3. |
| D11 | A media item with **any opted-out requester** is excluded completely | Prevents partial leaks through co-requests. |
| D12 | ~~Players never get rounds for **their own** requests~~ **REVISED (playtest, 2026-12-11): players MAY get rounds for their own requests, and MAY appear as decoys on others' items** | Original rationale ("free points") lost to playtest reality: with popular shared shows, people genuinely doubt whether *they* requested it — that self-doubt is the fun. the owner accepted the free-points tradeoff. |
| D13 | The correct answer **never reaches the client** before the guess | Prevents cheating through dev tools. Rounds are held on the server. |
| D14 | Background sync from Seerr every **15 minutes**, plus a manual "sync now" button for the admin | Request data changes slowly. Keeps Seerr load trivial. |
| D15 | Should work with Overseerr and Jellyseerr too (same `/api/v1` shape). Seerr is the target and gets the tests | Free compatibility. |
| D16 | The day rolls over at midnight in **America/Los_Angeles** (configurable) | The server's community is local. |
| D17 | Deployed at `snitchlist.example.com` behind Caddy, **without** the AuthCrunch Google OAuth gate | Plex login is the gate, and players may not have Google accounts. *(Hostname decision pending — see open question 6.)* |
| D18 | **Configurable data pull window**: `DATA_START_DATE` (YYYY-MM-DD, optional). Requests created before it are never pulled into the game. Default: empty = all history | the owner wants a restriction on which time period of data the game pulls; bounds the pool and the privacy surface |

## 4. Architecture

```
            ┌──────────────────────────── whorequested container ───────────────────────────┐
 Browser ──►│ HTTP (net/http, Go 1.22+ routing)                                              │
 (phone)    │  ├─ auth: Plex PIN flow ─────────────────────────────────────────► plex.tv     │
            │  ├─ game: rounds, guesses, daily, recap                                         │
            │  ├─ privacy: opt-out, hide, export, delete                                      │
            │  └─ admin: users, hidden titles, sync, audit log                                │
            │                                                                                 │
            │ Syncer (goroutine, every 15m) ── X-Api-Key ───────────────────────► Seerr API  │
            │                                                                                 │
            │ SQLite (/data/whorequested.db, WAL mode)                                        │
            └─────────────────────────────────────────────────────────────────────────────────┘
 Posters: browser loads straight from image.tmdb.org (the URL reveals nothing about the requester)
```

### 4.1 Package layout

```
cmd/whorequested/main.go      // config, wiring, graceful shutdown
internal/config               // env parsing and validation
internal/seerr                // typed Seerr API client (users, requests, movie/tv details)
internal/plexauth             // PIN creation, polling, identity lookup
internal/store                // SQLite access, migrations (embedded .sql), queries
internal/sync                 // Seerr → SQLite sync job
internal/game                 // eligibility, round generation, decoys, scoring, daily sets
internal/recap                // yearly recap stats
internal/privacy              // opt-out, hide, export, delete; applies D9/D11
internal/web                  // handlers, middleware, sessions, CSRF, templates
web/templates, web/static     // embedded
migrations/                   // 0001_init.sql, ...
```

## 5. External integrations

### 5.1 Seerr API

- Base: `${SEERR_URL}/api/v1`. Auth: the `X-Api-Key` header (admin API key from Seerr Settings → General).
- The full spec is at `${SEERR_URL}/api-docs` on the local instance. **Check field names there before coding the client.** The fields below are what we expect; confirm them against your version.

| Endpoint | Use | Fields we rely on |
|---|---|---|
| `GET /user?take=100&skip=N` | User sync | `id`, `plexId`, `plexUsername`, `displayName`, `email`, `avatar`, `permissions` (admin bit), `requestCount` |
| `GET /request?take=100&skip=N&filter=all&sort=added` | Request sync | `id`, `status`, `is4k`, `createdAt`, `type` (`movie`/`tv`), `media.tmdbId`, `media.mediaType`, `requestedBy.id` |
| `GET /movie/{tmdbId}` | Metadata | `title`, `releaseDate`, `posterPath`, `genres[]`, `overview` |
| `GET /tv/{tmdbId}` | Metadata | `name`, `firstAirDate`, `posterPath`, `genres[]`, `overview` |

- Paginated responses look like `{ pageInfo: { pages, pageSize, results, page }, results: [...] }`.
- Request `status`: 1 pending, 2 approved, 3 declined (newer builds may add failed or completed). **Declined requests are excluded from the game.** Pending, approved and available are all included, since the request still happened.
- Metadata calls are rate-limited to about 5/s and cached forever (refreshed every 30 days).

### 5.2 Plex PIN login

1. Server: `POST https://plex.tv/api/v2/pins?strong=true` with headers `Accept: application/json`, `X-Plex-Product: Who Requested It`, `X-Plex-Client-Identifier: <stable UUID stored in settings>`. The response includes `id` and `code`.
2. Browser: open `https://app.plex.tv/auth#?clientID=<id>&code=<code>&context[device][product]=Who%20Requested%20It&forwardUrl=<APP_URL>/auth/callback?pin=<id>`.
3. Server: poll or check `GET https://plex.tv/api/v2/pins/{id}` until `authToken` is non-null (time out after 5 minutes).
4. Server: `GET https://plex.tv/api/v2/user` with `X-Plex-Token`. This returns `id`, `username`, `thumb`.
5. Match `id` to `users.plex_id`. If there's no match, or the Seerr user is missing, show "Ask the owner to add you on Seerr" and reject the login.
6. Discard the token (D7), create a session, and redirect to the game.

**Watch item:** Plex now recommends a newer **JWT/Ed25519 PIN flow** for new apps. The legacy flow above still works and is what other self-hosted apps use. Keep `internal/plexauth` behind a small interface so it can be swapped later.

### 5.3 TMDB images

Poster URL: `https://image.tmdb.org/t/p/w500{posterPath}`. No API key is needed for images. If an item has no poster, show a styled title card instead. The TMDB `overview` (synopsis) is stored at sync time and powers the in-game "ℹ️ What is this?" button (playtest, 2026-12-11); missing synopses are fetched live on demand and the button always falls back to a link to the title's TMDB page.

## 6. Game design

### 6.1 Classic mode (endless)

1. The server picks an eligible media item the player hasn't seen yet (see §6.2).
2. It shows the poster, title, year and Movie/TV badge, plus **4–8 avatars with names** to choose from (`ROUND_OPTIONS`, default 6 — playtest decision 2026-12-11).
3. The player taps a name. The server scores the guess and shows the answer **on the same media card** (poster/title stay visible — playtest fix 2026-12-11: "what WAS the movie?"): the correct avatar, the request date ("requested March 2026"), and how many other players got it right.
4. "Next" loads the next round with htmx.
5. An "ℹ️ What is this?" button on the round (and reveal) shows the stored TMDB synopsis with a spinner while a live fetch runs, plus a TMDB link fallback (playtest, 2026-12-11: "some of these movies I've never heard of").

Once a player has seen every eligible item, the pool resets for them, but rounds they got wrong come back first.

### 6.2 Eligibility (one SQL view, `eligible_media`)

A media item is eligible when **all** of these are true:

- It has at least one request that isn't deleted and isn't declined.
- **None** of its requesters are opted out (D11).
- It isn't hidden by the admin or by its requester (§7.2).
- Its earliest requester is a known, synced user.

For a given player: **no per-player exclusions** — D12 was revised after the 2026-12-11 playtest, so the player's own requests stay in their pool and the player may be a decoy (except as a co-requester of the same item, §6.3). Recap and daily modes add a date filter on the earliest request's `created_at`.

**All privacy enforcement goes through this view.** Nothing else queries `requests` directly to build rounds.

### 6.3 Multiple requests for the same item

- The answer is the requester of the **earliest** request.
- Other requesters of the same item are **never used as decoys**, so no option is "kind of right."
- The reveal can say "Also requested by Truong (Season 3)." This only uses co-requesters who haven't opted out, which is guaranteed by D11.

### 6.4 Choosing decoys

- Candidates are eligible users (not opted out, at least 1 eligible request) who aren't the answer, aren't co-requesters, and aren't the player.
- v1 weighting: pick decoys at random, weighted by request count, so prolific requesters show up as decoys about as often as they show up as answers. Otherwise "it's always the person with the most requests" becomes a winning strategy. Option count (answer + decoys) is configurable via `ROUND_OPTIONS`, **default 6** (the owner, Dec 11 2026: "at least 4 — let's do like 6 or 8 by default"); floor of 4 enforced at config load.
- v2 (optional): weight by genre overlap with the answer's requests, which makes rounds harder.
- If fewer than 3 decoys are available, show fewer options. If fewer than 2 options total are possible, the item is skipped.
- The order of options is shuffled on the server.

### 6.5 Scoring and hints (revised by playtest, 2026-12-11)

**Guesses:** each round allows up to `GUESSES_PER_ROUND` guesses (default **3**).
A wrong guess with attempts left does **not** reveal the answer — the player
gets the remaining options (the wrong pick is ruled out) and can try again.
The answer is revealed only on a correct guess or when attempts are exhausted.

**Hints** (both usable in one round, each once):

| Hint | Effect | Point discount |
|---|---|---|
| ✂️ **50/50** (high value) | keeps ~half the options (6→3, 8→4), answer always kept | `2/N` — the free-win probability it grants |
| 🎬 **Fingerprint** (low value) | shows another eligible title requested by the answer user; may confuse more than help; not consumed if the answer user has no other title | `1/N` (half of 50/50) |

Discounts stack and are **capped at 75%** (N = round option count).

| Event | Points |
|---|---|
| Correct, 1st guess | 100 |
| Correct, 2nd guess | 60 |
| Correct, 3rd guess | 30 |
| …times the hint discount (e.g. 50/50 on 4 options: 100 → 50; both hints on 4: → 25) | |
| Streak bonus | +10 per consecutive **first-try** correct answer, capped at +100. Wrong rounds and retry-correct rounds break the streak. |
| Wrong (all attempts) | 0 (streak resets) |

Totals are computed from the `rounds` table, not stored separately. That way, deleting rounds for privacy (D9) fixes scores automatically.

### 6.6 Challenge modes (revised by the owner, 2026-12-12)

Classic mode has **no daily cap** — play whenever you want (as built). The
old "one play per day" framing is replaced by **10-round sets** that stand
on their own, plus filter-based themed modes:

| Mode | Set | Shared? | Notes |
|---|---|---|---|
| **Daily Challenge** | 10 items chosen at the day boundary (D16) | **Yes — identical for everyone**; the point is comparing scores | Share text unchanged; daily leaderboard unchanged |
| **Most Popular Movies** | 10 highest-viewed movies (watch_stats) | Per-player draw | Popularity = Tautulli views |
| **Most Popular TV / Seasons** | 10 highest-viewed shows | Per-player draw | |
| **Most Popular (all)** | 10 highest-viewed, any type | Per-player draw | |
| **Seasonal <Season> <Year>** | 10 items whose **watching falls in that season/year** (e.g. "Winter 2026") | Shared per season (compare across the season) | Uses last_watched/first-watched windows from watch data; shows likely aired around then |

Filter-based sets draw from the eligible pool intersected with the mode's
filter (watch stats, media type, watch window). Sets are 10 rounds, stored
like daily_sets with a mode key; per-player substitution of own-request
items is NOT applied for shared modes (the shared set is the point) — a
player whose own request is in a shared set simply gets that round like
everyone else (D12 revision applies).

### 6.7 Yearly recap

Available from Dec 1 for the current year, and at any time for past years. It uses rounds played and requests made that year. It's presented as animated cards that you tap through:

- **You:** rounds played, accuracy, longest streak, best daily score.
- **Who you know best:** your highest accuracy against one requester (minimum 5 rounds).
- **Who fools you:** the requester you're most often wrong about, and who you mistake them for most often.
- **How predictable you are:** how often other players correctly guessed your requests.
- **Hardest request:** the item with the lowest global accuracy (minimum 5 guesses).
- **Server-wide:** total requests that year, most active requester, the movie/TV split, and the most-guessed person.

Opted-out users appear nowhere in any recap, including other people's.

### 6.8 Leaderboards

All-time, this year, and today's daily. Players can hide themselves from leaderboards with a separate toggle (`hide_from_leaderboards`) and still play.

## 7. Privacy

### 7.1 Defaults and notice

- Every synced Seerr user is included by default (D8), including users who have never logged in to the game.
- The first time someone logs in, they see a short notice: "This game shows other players which requests are yours. You can opt out at any time in Settings." The buttons are **Got it** and **Opt me out**.
- A permanent Privacy page explains what's stored and what each control does.

### 7.2 Controls

| Control | Who | Effect |
|---|---|---|
| **Opt out** | User (Settings) or admin (on behalf) | `users.opted_out = 1`. Immediately: their requests leave the pool, they stop appearing as decoys, past rounds whose answer was them are deleted, and they're removed from today's daily set and from every recap. They can still play guessing other people unless the admin turns that off (`OPTED_OUT_CAN_PLAY`, default `true`). |
| **Opt back in** | User or admin | Clears the flag. Their requests return from the next round onward (deleted rounds don't come back). |
| **Hide a title** | The requester (from "My requests"), or the admin for any title | Adds a row to `hidden_media`. The item leaves the pool, and its past rounds are deleted. |
| **Hide from leaderboards** | User | Their name is omitted from boards. They still play. |
| **Export my data** | User | JSON download: profile, settings, their rounds, and their requests as the game sees them. |
| **Delete my game data** | User or admin | Deletes their rounds, sessions and daily results, and resets their notice flag. Their opt-out status is **kept**, so deleting data doesn't quietly opt them back in. |

Every privacy action is written to `audit_log` (actor, action, target, timestamp). The admin page shows the log, so requests made by text ("hey, take me out") can be handled and recorded.

### 7.3 Data stored

Seerr user ID, Plex ID, display name, avatar URL, request metadata (title, poster path, date, requester), game rounds, sessions (hashed tokens) and settings. **No Plex tokens. No emails displayed** (email is used only as a fallback match, if needed). No watch history.

### 7.4 Users removed from Seerr

If a user disappears from Seerr during sync, they're marked `deleted`. Their requests leave the pool and their rounds are kept for 30 days, then purged.

## 8. Data model (SQLite)

```sql
PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;

CREATE TABLE users (
  id                     INTEGER PRIMARY KEY,          -- Seerr user id
  plex_id                INTEGER UNIQUE,
  display_name           TEXT NOT NULL,
  avatar_url             TEXT,
  is_admin               INTEGER NOT NULL DEFAULT 0,
  opted_out              INTEGER NOT NULL DEFAULT 0,
  opted_out_at           TEXT,
  hide_from_leaderboards INTEGER NOT NULL DEFAULT 0,
  notice_ack_at          TEXT,
  deleted                INTEGER NOT NULL DEFAULT 0,
  first_login_at         TEXT,
  last_login_at          TEXT,
  synced_at              TEXT NOT NULL
);

CREATE TABLE media (
  id           INTEGER PRIMARY KEY,
  tmdb_id      INTEGER NOT NULL,
  media_type   TEXT NOT NULL CHECK (media_type IN ('movie','tv')),
  title        TEXT,
  year         INTEGER,
  poster_path  TEXT,
  genres       TEXT,                                    -- JSON array of names
  meta_synced_at TEXT,
  UNIQUE (tmdb_id, media_type)
);

CREATE TABLE requests (
  id            INTEGER PRIMARY KEY,                    -- Seerr request id
  media_id      INTEGER NOT NULL REFERENCES media(id),
  requested_by  INTEGER NOT NULL REFERENCES users(id),
  status        INTEGER NOT NULL,
  is_4k         INTEGER NOT NULL DEFAULT 0,
  created_at    TEXT NOT NULL,
  deleted       INTEGER NOT NULL DEFAULT 0,
  synced_at     TEXT NOT NULL
);
CREATE INDEX requests_media ON requests(media_id);
CREATE INDEX requests_user  ON requests(requested_by);

CREATE TABLE hidden_media (
  media_id    INTEGER NOT NULL REFERENCES media(id),
  hidden_by   INTEGER NOT NULL REFERENCES users(id),
  scope       TEXT NOT NULL CHECK (scope IN ('admin','requester')),
  created_at  TEXT NOT NULL,
  PRIMARY KEY (media_id, hidden_by)
);

CREATE TABLE rounds (
  id              INTEGER PRIMARY KEY,
  player_id       INTEGER NOT NULL REFERENCES users(id),
  media_id        INTEGER NOT NULL REFERENCES media(id),
  answer_user_id  INTEGER NOT NULL REFERENCES users(id),
  options         TEXT NOT NULL,                        -- JSON array of user ids, display order
  mode            TEXT NOT NULL CHECK (mode IN ('classic','daily')),
  daily_date      TEXT,
  hint_used       INTEGER NOT NULL DEFAULT 0,
  guessed_user_id INTEGER,
  correct         INTEGER,
  points          INTEGER,
  created_at      TEXT NOT NULL,
  answered_at     TEXT
);
CREATE INDEX rounds_player ON rounds(player_id, created_at);
CREATE INDEX rounds_answer ON rounds(answer_user_id);
CREATE UNIQUE INDEX rounds_daily_once ON rounds(player_id, daily_date, media_id) WHERE mode = 'daily';

CREATE TABLE daily_sets (date TEXT PRIMARY KEY, media_ids TEXT NOT NULL, created_at TEXT NOT NULL);

CREATE TABLE sessions (
  token_hash  TEXT PRIMARY KEY,                         -- sha256 of cookie value
  user_id     INTEGER NOT NULL REFERENCES users(id),
  csrf_token  TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  expires_at  TEXT NOT NULL
);

CREATE TABLE audit_log (
  id INTEGER PRIMARY KEY, actor_id INTEGER, action TEXT NOT NULL,
  target TEXT, detail TEXT, created_at TEXT NOT NULL
);

CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);  -- plex client id, sync cursor, etc.
```

Opting out runs in **one transaction**: set the flag, `DELETE FROM rounds WHERE answer_user_id = ?`, delete today's unanswered daily rounds for affected items, and write to `audit_log`.

## 9. HTTP surface

Pages are server-rendered. `hx-*` endpoints return fragments.

| Method | Path | Notes |
|---|---|---|
| GET | `/` | Landing page with login button, or the game home if logged in |
| POST | `/auth/plex/start` | Creates a PIN and returns the Plex auth URL |
| GET | `/auth/callback?pin=` | Checks the PIN, matches the user, creates a session |
| POST | `/auth/logout` | |
| GET | `/play` | Classic mode |
| POST | `/round` | Creates the next classic round and returns the round fragment (no answer included) |
| POST | `/round/{id}/hint` | 50/50: returns the reduced options (once per round) |
| POST | `/round/{id}/hint/same` | Fingerprint hint: shows another title by the answer user (once per round) |
| POST | `/round/{id}/about` | Synopsis fragment: stored `overview`, live Seerr fetch if missing, TMDB link fallback |
| POST | `/round/{id}/guess` | Body: `user_id`. Up to `GUESSES_PER_ROUND` attempts; wrong guesses return remaining options without revealing the answer; reveal only when final |
| GET | `/daily` | Today's daily (or the result, if already played) |
| GET | `/recap/{year}` | Recap cards |
| GET | `/leaderboard?scope=all\|year\|daily` | |
| GET | `/me/requests` | My requests, with hide/unhide toggles |
| GET/POST | `/settings` | Opt out/in, leaderboard visibility, export, delete |
| GET | `/me/export` | JSON download |
| GET | `/privacy` | Explainer |
| GET | `/admin` | Users (opt out on behalf), hidden titles, sync status, audit log |
| POST | `/admin/sync` | Starts a sync immediately |
| GET | `/healthz` | Liveness: checks the DB and the last sync time |

**Middleware:** request logging (slog, JSON), recover from panics, session lookup, CSRF check on every POST (`X-CSRF-Token` header that htmx sends from a meta tag), admin gate, and a basic per-session rate limit on `/round` and `/guess`.

**Cookies:** `__Host-session`, `HttpOnly`, `Secure`, `SameSite=Lax`, 30-day sliding expiry.

## 10. Sync job

Every `SYNC_INTERVAL` (15 minutes), and once at startup:

1. Page through all users and upsert them. Users missing from Seerr are marked `deleted`.
2. Page through all requests (newest first) and upsert them. Requests created before `DATA_START_DATE` (D18, if set) are never imported. Any request not seen in this full pass is marked `deleted`. A full pass is cheap at home-server scale (thousands of requests).
3. Create a `media` row for each new `(tmdbId, mediaType)`. Fetch metadata for rows where it's missing or older than 30 days, rate-limited.
4. Record `last_sync_ok_at`, counts and errors in `settings`, and show them on `/admin`.

Seerr being unreachable doesn't break the game. It keeps running on cached data, and `/admin` shows a warning.

## 11. Configuration (env)

| Var | Required | Default | Notes |
|---|---|---|---|
| `SEERR_URL` | yes | | e.g. `http://seerr:5055` (internal Docker network) |
| `SEERR_API_KEY` | yes | | Admin key. Treat as a secret (Komodo secret) |
| `APP_URL` | yes | | `https://whorequested.example.com`, used for the Plex `forwardUrl` |
| `DATA_DIR` | no | `/data` | Local volume (D3) |
| `LISTEN_ADDR` | no | `:8080` | |
| `TZ` | no | `America/Los_Angeles` | Day boundary (D16) |
| `SYNC_INTERVAL` | no | `15m` | |
| `DATA_START_DATE` | no | (empty = all history) | YYYY-MM-DD; requests created before this are never pulled (D18) |
| `ADMIN_SEERR_IDS` | no | | Comma-separated. Seerr users with the admin permission are always admins |
| `OPTED_OUT_CAN_PLAY` | no | `true` | |
| `MIN_DECOYS` | no | `1` | Minimum number of decoys for a round to be generated |
| `ROUND_OPTIONS` | no | `6` | Options per round (answer + decoys), minimum 4 |
| `GUESSES_PER_ROUND` | no | `3` | Guess attempts before the answer is revealed, minimum 1 |
| `TAUTULLI_URL` | no | (empty = disabled) | Tautulli base URL, e.g. `https://tautulli.example.com` |
| `TAUTULLI_API_KEY` | no | (empty = disabled) | Tautulli API key (secret) |
| `ROUND_FILTER` | no | `any` | `any` \| `watched` \| `unwatched` — restrict the round pool by watch data (§18.2) |
| `LOG_LEVEL` | no | `info` | |

## 12. Deployment

- **Image:** multi-stage build. `golang` builder, then `gcr.io/distroless/static:nonroot`. The binary has all assets embedded.
- **Komodo stack** on an existing Docker VM, on the same Docker network as Seerr, so `SEERR_URL` is internal.
- **Volume:** `./data:/data` on local VM disk (**not** NFS, D3). Back it up with the VM's existing backups.
- **Caddy:**

  ```
  whorequested.example.com {
      reverse_proxy whorequested:8080
  }
  ```

  No `authorize` directive (D17).
- **Healthcheck:** `/healthz`.
- **Announcing it:** optionally, post the link and the opt-out explanation in the Seerr Signal group before launch.

## 13. Testing

- **Unit tests:** the eligibility view (opt-out, hidden titles, own requests, declined requests, co-requester exclusion), decoy selection (no co-requesters, no opted-out users, weighting), scoring and streaks, daily set substitution, recap math.
- **Privacy tests (must pass before launch):** after an opt-out, no endpoint, fragment, recap, leaderboard or export for *another* user contains the opted-out user's ID, name or avatar. Write this as a table-driven test that renders every page for a second user and searches the output.
- **Integration tests:** a fake Seerr server (`httptest`) serving recorded JSON fixtures, captured once from the real instance with personal data removed. Also a fake plex.tv for the auth flow.
- **Anti-cheat test:** the round fragment HTML and JSON never contain `answer_user_id`.
- CI: `go vet`, `staticcheck`, `go test -race ./...` (Gitea Actions if available, otherwise a Makefile).

## 14. Milestones

| # | Milestone | Done when |
|---|---|---|
| M0 | Repo skeleton | Module, Makefile, Dockerfile, config loading, `/healthz`, migrations runner, CI |
| M1 | Seerr client + sync | Users, requests and media synced into SQLite against the fake server and the real Seerr; admin sync status visible |
| M2 | Plex login | PIN flow end to end; non-Seerr Plex accounts rejected; sessions + CSRF |
| M3 | Classic game | Eligibility view, rounds, decoys, guess/reveal, hint, scoring; works on a phone |
| M4 | Privacy | First-login notice, opt-out/in, hide titles, leaderboard hiding, export, delete, admin on-behalf actions, audit log, privacy test suite passing |
| M5 | Challenge modes + leaderboards | §6.6 modes (daily, popular, seasonal), share text, all leaderboards |
| M6 | Users & access | User ingest + admin-editable real names (D19), admin delegation (D20), login restricted to the server's Plex users (test-pinned), open-internet hardening pass (§18.6) |
| M7 | Recap | Yearly recap cards with animations |
| M8 | Deploy | Komodo stack, Caddy route, launch announcement |

M4 must be complete before anyone other than the owner is invited (privacy before launch).
**M6 must be complete before the app is exposed to the open internet** (the owner, 2026-12-13).
After M6–M8: rename pass (scope changed), sanitize the design doc + README
(domain `example.com`, real names, tokens) for the public repo, then RETIRE
this design doc in favor of individual issues.

## 15. Open questions (defaults assumed until changed)

1. **Name and subdomain:** "Who Requested It?" at `whorequested.example.com`?
2. **Recap timing:** available from Dec 1, or only after the year ends? Default: Dec 1.
3. **Opted-out users playing:** default is allowed (`OPTED_OUT_CAN_PLAY=true`). Is that fair to everyone else?
4. **Requests the owner made on someone's behalf:** Seerr attributes these to the person they were requested for, so they count as that person's. Confirm that's the desired behavior.
5. **Pending requests:** included by default (the request happened). Should only approved or available requests count?
6. **Subdomain:** the game is now "SnitchList" — is the Caddy route `snitchlist.example.com`? Affects D17 and the Plex `forwardUrl`. (Default assumed: yes.)

## 16. Glossary

- **Seerr:** the merged successor to Overseerr and Jellyseerr. A media request manager.
- **Requester:** the Seerr user recorded as `requestedBy` on a request.
- **Eligible:** passes every filter in §6.2. The only pool rounds are drawn from.
- **Decoy:** a wrong answer option.

## 17. Progress log

- **2026-12-11 — M0+M1 complete.** Repo at `~/src/snitchlist` (local git only;
  remote deferred). Shipped: config validation, SQLite store + embedded migrations
  (users/media/requests/settings), typed Seerr client (tolerant `createdAt`
  parsing — live Seerr sends RFC3339-millis), 15-minute sync job with
  `DATA_START_DATE` cutoff, deletion marking, 30-day metadata cache rate-limited
  to ~5/s, `/healthz`, self-probing Docker healthcheck, multi-stage Dockerfile
  (distroless runtime, 12.9 MB), compose + Makefile. TDD throughout; all tests
  pass with `go test -race`, in-container and on host.
  Live verification against a Seerr instance (`https://overseerr.example.com`):
  26 users, 788 requests, 725 media synced; container reports `healthy`.
  Scrubbed fixture capture committed to `testdata/seerr/` (26 users, 8 request
  pages, metadata samples). One fix found by dogfooding: metadata throttle was
  disabled by its zero value (ran ~12/s); now defaults to 200ms.
  Next: M2 (Plex PIN login, sessions, CSRF), then M3 (classic game).
- **2026-12-11 — M2+M3 complete.** M2: Plex PIN login behind a swappable
  `plexauth.Service` interface (JWT-flow-ready); hashed sessions with 30-day
  sliding expiry and `__Host-session` cookie; CSRF on unsafe methods (header
  or `_csrf` form field); unmatched Plex accounts get the "ask the owner" page;
  tokens discarded after identity lookup (D7). M3: `eligible_media` view
  enforcing §6.2 (deviation noted: items without fetched metadata are excluded
  so rounds always have a title); round generation with unseen-first ordering
  and wrong-first pool reset; D12 own-request exclusion; weighted decoys
  (Efraimidis–Spirakis) excluding co-requesters/opted-out/player; 50/50 hint;
  scoring 100/40 + streak bonus capped at 100; reveal with co-requesters and
  others-correct; htmx UI vendored and embedded; per-user rate limits;
  anti-cheat test asserts no answer marker in fragments (D13). All tests pass
  with `-race` on host and in-container; live container re-synced (788
  requests) and serves the landing page. Not yet exercised end-to-end:
  a real Plex login by the owner (needs his browser + Plex account).
  Next: M4 (privacy) before any invites; then M5/M6, M7 deploy.
- **2026-12-11 — Playtest fixes + tunable options.** the owner's first live session
  found: (1) htmx fragments dropped the `#game` anchor → Next/post-hint guesses
  silently dead (fixed + regression test); (2) the `__Host-session` cookie was
  browser-rejected on plain http (login never persisted) → cookie name now
  follows the deployment scheme; (3) request + debug logging added
  (`LOG_LEVEL=debug`). Option count is now `ROUND_OPTIONS` (default 6, min 4).
  Sessions persist 30 days (sliding).
- **2026-12-11 — Playtest round 2 (the owner, on the running build).** Decisions
  recorded in this doc:
  1. **D12 revised** — own requests are no longer excluded from a player's
     pool, and the player can appear as a decoy. the owner: "sometimes I even
     thought *I* was the person... I know that I'm not in the list" — the
     self-doubt on shared popular shows is the fun; free points accepted.
  2. **Hint is proportional** — leaves ~half the options (6→3, 8→4), not
     always 2. Still worth 40 pts.
  3. **Reveal keeps the media card** (poster/title/year/type) so players know
     what they were guessing about.
  4. **`ROUND_OPTIONS`** env: options per round, default 6, minimum 4
     ("at least 4 — let's do like 6 or 8 by default").
  Also confirmed working: Plex login persists via cookie (30-day sliding);
  request/debug logging live (`LOG_LEVEL=debug`).
- **2026-12-11 — Playtest round 3: multi-guess + two-tier hints.** the owner:
  "let's give everyone 3 total guesses… don't reveal the answer if they're
  incorrect" and "hints… 50/50 is a high value hint with a high factor" plus
  a new mechanic: "a hint that can suggest ANOTHER piece of content from the
  same user." Implemented (migration `0004_round_attempts`):
  1. Up to 3 guesses (`GUESSES_PER_ROUND`, min 1). Wrong guesses rule that
     option out and return the rest — no reveal until correct or exhausted.
     Scoring by attempt: 100 / 60 / 30.
  2. **Two hint types, both allowed per round, each once:**
     - ✂️ 50/50 — keeps ~half the options (proportional: 6→3, 8→4).
     - 🎬 Fingerprint — shows another eligible title by the answer user;
       may confuse more than help; not consumed if none exists.
  3. **Point discounts model the free-win probability a hint grants:**
     50/50 = `2/N`, fingerprint = `1/N` (N = option count); stacked, capped
     at 75%. Examples: 50/50 on 4 options → 50 pts; both on 4 → 25; 50/50 on
     8 → 75; fingerprint on 8 → 87; both on 8 → 62.
  4. Streak bonus only for **first-try** correct answers; wrong and
     retry-correct rounds break the streak.
  Note: an earlier discount formula (`1−2/N`) was caught inverted by the new
  scaling tests at N=8 and corrected to `2/N`.
- **2026-12-11 — Work order agreed (the owner):** easy wins first (credits ✅),
  then security hardening (§18.3) and the no-watch-data-at-rest model, then
  watch-data development. SQLite confirmed adequate for 2–5 concurrent
  players (WAL, trivial write volume) and is the *safer* store for the
  threat model: no network listener vs Postgres. Plex-token disposal (D7) is
  unrelated to session persistence — sessions are the 30-day cookie.
- **2026-12-11 — Security hardening pass (§18.3) implemented.** Security
  headers (CSP/nosniff/frame-deny), HTTPS enforcement (301 when APP_URL is
  https; /healthz exempt; startup warning otherwise), guess validation
  against stored options (400 on crafted guesses), `make vuln` →
  govulncheck found 3 stdlib net/http vulns in go1.26.3 → toolchain pinned
  to go1.26.12 in go.mod → clean. Cloudflare Access remains an open option
  (the owner: tunnel is for reachability only, no VPN).
- **2026-12-11 — Watch data (Tautulli) implemented.** See §18.2. the owner's
  rule confirmed: Tautulli first over Tracearr absent concrete reasons;
  their instance is real Tautulli v2.19.2. Fixed a live-only parse bug the
  same day: Tautulli sends `grandparent_rating_key` as `""` for movies —
  `FlexKey` now accepts number-or-string.
- **2026-12-12 — M4 privacy: core implemented.** First-login notice
  ("Got it" / "Opt me out"), settings page (opt out/in, leaderboard
  visibility), my-requests with hide/unhide (hiding deletes the title's
  rounds), JSON export (audited), delete-my-data (keeps opt-out, logs
  out), admin page (on-behalf opt out/in, unhide any, sync now, audit
  log, sync status), audit_log migration (0009), OPTED_OUT_CAN_PLAY
  enforcement, and the §13 no-leak suite (after opt-out, no page/fragment
  for another player contains the opted-out user's name or id). Tests
  caught a real bug en route: every privacy transaction was missing
  tx.Commit() and silently rolling back. Deferred: §7.4 30-day purge of
  Seerr-removed users' rounds (needs a deleted_at timestamp — small,
  later). M4 gate for invites: considered met once the deferred purge
  lands or is consciously accepted.
- **2026-12-13 — Repo governance in place**: repo AGENTS.md + `ai-specs/`
  directory (YYYYMMDD-prefixed specs preserving intent); this doc copied
  in as spec #1 (`ai-specs/20261211-snitchlist-design.md`), sanitized
  (they/them, no personal info). New work gets new specs; future sessions
  read ai-specs first.
- **2026-12-13 — RENAMED: SnitchList** (was "Guess Who"/"seerr-guess-who").
  Repo/folder/module/binary/image all renamed; fixtures scrubbed (usernames →
  playerNN, plex ids → fake range, domain → example.com); this doc sanitized
  for potential repo inclusion. Remaining pre-retirement work: M7 recap,
  M8 deploy, README, then retire this doc into per-issue tracking. Watchers-
  as-targets game mode is a noted post-retirement idea (one-off task).
- **2026-12-13 — Security hardening pass + two ops incidents fixed.**
  App: CSP `script-src 'self'` (no unsafe-inline; all JS in /static/app.js,
  confirms via data-confirm), HSTS, `Cache-Control: no-store` on
  authenticated responses, /healthz live counts; tests pin all of it and
  guard against inline-JS regressions. Container: 127.0.0.1-only port
  bind (tunnel-only reach), read-only rootfs + /tmp tmpfs, cap_drop ALL,
  no-new-privileges, pids/mem limits, init. Incidents: (1) `.env`
  `DATA_DIR=./data` overrode the image's `/data`, so the DB lived inside
  the container and every rebuild wiped it — fixed to `/data`, DB rescued
  to the host; (2) the hot rescue copy corrupted the DB (torn WAL) —
  recovered with `sqlite3 .recover` (renames/rounds/audit survived;
  requests re-synced from Seerr). Owner's Seerr account carries no admin
  bit (permissions=2), so `ADMIN_SEERR_IDS=1` bootstraps admin.
- **2026-12-13 — M6 core implemented (users & access).** Migration 0012:
  `display_name_override` (D19 real names), `is_game_admin` (delegable
  admins), `access_approved`/`access_approved_at` (approval gate). Display
  rule `COALESCE(NULLIF(override,''), display_name)` applied everywhere a
  name renders (options, decoys, reveals, co-requesters, standings,
  leaderboards, exports, admin). Sync never touches override/approval;
  NEW synced users land `access_approved=0` for the optional
  REQUIRE_ADMIN_APPROVAL gate (default off; existing users approved via
  the ALTER default). Admin page: inline rename (audited old → new),
  promote/demote game admins (audited), approve button. Rejected and
  blocked logins are audited + logged. Per-IP rate limits: tight on
  /auth/* (20/min), generous global cap (600/min); CF-Connecting-IP
  honored only with TRUST_PROXY_HEADERS=1. Tests pin: unknown/deleted
  Plex accounts get no session, approval parks then releases, overrides
  survive re-sync, override renders in options, limiter isolation,
  config parsing. Literal-name sanitization pass done for tests/comments
  (fixture JSON + domain sanitization stays in the retirement plan).
- **2026-12-12 — the owner scopes the endgame**: M6 (users & access) and M7 (recap)/M8
  (deploy) become standalone work; design doc retires after M6–M8 + a rename
  and sanitization pass (domain, names, tokens) so the repo README can be public.
  New decisions D19 (admin-curated real names) and D20 (Plex-user-only access,
  delegable admins) added; addenda §18.5/§18.6 detail the work.
- **2026-12-12 — M5 implemented: challenge modes + leaderboards.** Classic
  stays uncapped and one-round-at-a-time (no cap was ever enforced in
  code; the doc said "daily" — the code was always more generous). New:
  shared 10-item challenge sets (migration 0011 rebuilds `rounds` to drop
  the classic/daily CHECK; `challenge_sets`/`challenge_set_items`/
  `challenge_progress`). Daily Challenge is shared per calendar day
  (tz-aware), popular modes rotate daily over Tautulli watch data
  (most-watched movies / TV / everything, topped up from the eligible
  pool), seasonal challenges use a title's watch window
  (migration 0010 adds `first_watched_at`) and are NOT topped up — a
  short set beats diluting the season theme. Per-player progress: the
  pointer only advances when a round is answered, ineligible items are
  skipped, re-serving an unanswered round is idempotent. Set-complete
  page shows score + shared-set standings. All-time leaderboard
  (points/rounds/accuracy; hide-from-leaderboards respected). Approximation
  logged: "watched in season X" keys off last_watched_at, not per-season
  counts (aggregate-only posture).
- **2026-12-12 — M5 revised (the owner): modes over a daily cap.** Classic is
  uncapped (as built); 10-round sets become modes — shared Daily Challenge
  for comparison, popular-content modes, and seasonal (season+year by watch
  window) challenges. See §6.6. M4 (privacy) proceeds next, then M5.
- **2026-12-12 — Watch-data insights v1 (§18.4).** Requester-watched
  facts + per-user derived aggregates stored at sync; reveal lines for
  every situation; "Bless your heart" named as the kind archetype for
  unwatched-requesters (tone principle: celebrate, never shame).
- **2026-12-11 — Own-answer rounds throttled (playtest, D12 refinement).**
  the owner: players DO remember their own requests, so own-answer rounds should
  be rare — "at LEAST every 10 but maybe up to every 19", via a dice roll,
  not a strict interval. Implemented: each round draws denom ∈ [10..19];
  own items go first with probability 1/denom (≈ once per 10–19 rounds).
  Statistical test pins the rate (~7.4% expected).
- **2026-12-11 — Playtest round 5:** retry (wrong-guess) fragments were
  losing the media card and expanded synopsis. Fixed: the retry fragment
  now carries the full content header and renders the synopsis/credits
  expanded when stored; the about button only appears (above the question)
  when there's nothing stored to show. Test pins it.
- **2026-12-11 — Playtest round 4: "What is this?" synopses.** the owner hit
  obscure titles they couldn't identify. Seerr/TMDB metadata already includes
  `overview`, so: migration `0005_media_overview` stores it at sync (rows
  with empty overview are refetched), an ℹ️ button on round/reveal/wrong-guess
  fragments shows it via `POST /round/{id}/about` — stored text first, live
  Seerr fetch with a spinner when missing, TMDB page link as the last
  fallback. No requester data in the fragment (tests pin it).
- **2026-12-12 — Versioning shipped (v0.1.0).** See
  `ai-specs/20261212-snitchlist-versioning.md`. `VERSION` file (bare semver)
  is the human source; `internal/version` holds five ldflags-stampable vars
  (Version/GitCommit/GitBranch/BuildDate/Build-mode). `make build` and
  `make docker-build` stamp (mode `dev`); bare `go build` stays honestly
  un-stamped. Discovery: footer partial on every full page + Settings
  "About this server" card (release shows clean `vX.Y.Z · release`, dev
  builds show branch @ commit + date), startup log line, and a `version`
  field in `/healthz`. `make docker-build` tags the immutable artifact
  `snitchlist:v$(VERSION)` (plus `:local`); `compose.release.yaml` fetches by
  version (`SNITCHLIST_VERSION` in `.env`) and never builds. Semver
  discipline: minor per feature, patch per fix, bumped in the same commit
  (`make version-minor|patch|major`). No CLI version surface (server, not a
  CLI). Phase 2 (next): GitHub repo + goreleaser + GitHub Actions publishing
  a docker image per tag.
- **2026-12-13 — Watch game phase 1 (v0.2.0): watch facts + mode trim.** See
  `ai-specs/20261212-watch-facts-foundation-plan.md` (implemented) and
  `20261212-snitchlist-watch-game.md` (approved spec). Migration 0013: new
  `user_watched` facts at the minimum grain (user × season/movie → watched,
  first/last, episode count; season 0 = movie), `season_key_map` cache,
  rounds rebuilt without `set_id`, challenge tables + `user_watch_stats`
  dropped. **Privacy posture amended** (spec §2, owner-approved): per-user
  watch facts are now stored at minimum grain; opt-out deletes them and
  syncs never re-insert; hide removes the actor's fact; export/delete/audit
  cover them. Watch sync persists facts (episode→season rollup verified
  against live Tracearr: history rows carry parent=season, grandparent=show).
  Challenge modes fully removed (sets/seasons/modes code, routes, templates,
  `ROUND_FILTER`); classic request game keeps running until phase 2 swaps in
  the question engine. TDD throughout; race + vuln green.
- **2026-12-13 — Watch game phase 2 (v0.3.0): the question engine.** See
  `ai-specs/20261212-watch-engine-plan.md` (implemented). The classic
  who-requested round flow is replaced by the watch question engine:
  structures who_watched / who_didnt_watch / which_watched chosen per round
  by watch-data density (least-recently-used first, graceful degradation),
  answer-SET scoring ("any listed id scores"), 2 guesses (100/50), watch-
  native fingerprint hint ("they also watched…"), and a flat-25 bonus
  question after every reveal (other watcher / other title / who requested
  it). Migration 0014 rebuilt rounds (question_type, options, answer_ids,
  bonus_of); old rounds dropped (scores restart). Privacy deletions are now
  answer-set-aware (json_each over answer_ids/options — decoy membership
  deletes too). Round/reveal templates replaced; leaderboard/export/healthz
  unaffected. TDD throughout; race + vuln green. Themes remain future work.

## 18. Addendum (2026-12-11, DRAFT — pending the owner approval)

Three workstreams the owner requested after playtest round 4. Ordered by
dependency; **privacy gate (M4) still applies before any community invite.**

### 18.1 Credits: actors & directors — ✅ IMPLEMENTED 2026-12-11

Seerr's `/movie/{id}` and `/tv/{id}` responses already include TMDB `credits`
(verified against the live instance, 2026-12-11). At sync, store on `media`:
top ~5 cast names and the director (movie: `credits.crew` job=Director; TV:
`createdBy`). Display on the About card. Migration `0006_media_credits`.
No privacy surface (public metadata).
**Implemented:** sync extracts top-5 cast (by TMDB order) + director (movie,
`credits.crew` job=Director) or creators (TV, `createdBy`) into
`media.credits` JSON; the About card shows ⭐ Starring / 🎬 Directed by /
📺 Created by. Refetch semantics: `NULL` = unprocessed, `''`/`{}` = processed
but empty (avoids endless refetch of titles with legitimately-missing data).

### 18.2 Watch data via Tautulli — ✅ IMPLEMENTED 2026-12-11

the owner runs **Tracearr** (`ghcr.io/connorgallopo/tracearr:supervised`, port
3000) — a Tautulli-API-compatible stats service. **the owner's decision
(2026-12-11): target Tautulli** — their instance is at
`https://tautulli.example.com`. The client speaks the Tautulli API, so it
works against Tracearr unchanged if preferred. This **revises the §2
non-goal** ("no watch-history statistics"). Design:

- Config: `TAUTULLI_URL`, `TAUTULLI_API_KEY` (optional — game works without).
- Sync (same 15-min loop): pull per-media watch aggregates and store
  **aggregate-only**: `views`, `distinct_viewers`, `last_watched_at`.
  **No per-user watch rows are ever stored.** This is the privacy line:
  "watched by N people" yes; "Alice watched it" no. Revisit only if M4
  privacy is complete and the owner explicitly wants per-user.
- Round filter: `ROUND_FILTER=any|watched|unwatched` (default `any`).
  `watched` = at least one view; `unwatched` = never watched ("some of these
  requests were never watched").
- Reveal: "📺 Watched by N player(s)" from the aggregate — curiosity fuel,
  no names.
- Decision engine (the owner's musing): v1 is just the filter env. A smarter
  mix (e.g. 70% watched / 30% unwatched) is a v2 knob if the filter feels
  binary in practice.
- **Implemented:** `internal/tautulli` client (verified against the live
  instance — genuine Tautulli v2.19.2 at `tautulli.example.com`; the
  bridge is `get_history` paged + `get_metadata` `guids[]` for the
  Plex-key→TMDB mapping, cached in `plex_key_map`). Episodes roll up to
  shows via `grandparent_rating_key`; SD/4K duplicate keys merge per media.
  Migration `0007_watch_stats` + `plex_key_map`. `ROUND_FILTER` gates the
  round pool; reveals show "📺 Watched by N people" / "Never watched — a
  true hidden gem". Privacy tests pin that no user identity column or value
  is ever stored; `distinct_viewers` is counted in memory and discarded.

### 18.3 Security model for Cloudflare-tunnel exposure

Goal (the owner): friends reach the game over HTTPS; an attacker who compromises
the app gets **no user data**. Current defenses: Plex login gate (D6),
hashed session tokens, 30-day sliding `__Host-session`/`Secure` on https,
CSRF on every authenticated POST, per-user rate limits, secrets env-only
(never logged or served; a test pins `/healthz` against env leaks),
distroless nonroot image, pure-Go stack (small dependency surface), no
watch history (§18.2 keeps it aggregate-only).

Hardening to do **before** opening the tunnel:

1. **HTTPS enforcement**: when `APP_URL` is https, redirect http→https and
   require `Secure` cookies (name logic exists; add the redirect + a startup
   warning if `APP_URL` is not https while `LISTEN_ADDR` is exposed).
2. **Validate guesses** against the round's stored option list (cheap,
   correct-by-construction).
3. **govulncheck** in the Makefile/CI.
4. **Internal Seerr URL at deploy** (`SEERR_URL` on the Docker network, not
   the public tunnel) so a compromised game box can't be steered at Seerr
   over the internet path.
5. **Cloudflare Access option** (zero-trust email OTP in front of the
   tunnel hostname) — discuss with D17's "no Google gate" decision; Access
   is not Google OAuth and can be friends-only allowlist.
6. Dependency/lockfile review; pin base images by digest at M7.

On the owner's "fetch per round, serialize nothing, discard after the turn" idea:
**partially adopted, partially not.** What we can honor: watch data stays
aggregate-only and could even be fetched live per reveal instead of stored
(v2 option); Plex tokens are already discarded after identity (D7); no
emails are displayed. What can't be ephemeral: **rounds and sessions must
persist** (scoring, streaks, privacy deletions reference them), and the
Seerr sync cache exists by design (D2/§4) so the game survives Seerr
outages. The real protection against "attacker gets user data" is: the DB
lives on local VM disk only (D3), the app exposes no data beyond what a
logged-in player may see, and §18.2 keeps the most sensitive category
(watch history) out of the DB entirely. Volume-level encryption is the VM's
job, not the app's.

### 18.4 Watch-data insights — ✅ APPROVED & IMPLEMENTING (the owner, 2026-12-11)

the owner (2026-12-11): "let's actually do something interesting with this watch
data… inferences that tell you more about these people." Ideas grouped by
where they show up. **Privacy note:** everything below is derived aggregate
or item-level fact — no raw watch logs, no "who watched what" listings, ever.

#### A. Reveal-line wrinkles (per round, immediate)

The reveal already knows: views, distinct viewers, and (new) whether the
**answer user** watched it. Proposed lines, combined:

| Situation | Line |
|---|---|
| Requester watched, only viewer | "It was Robin. …and they watched it too." |
| Requester never watched | "It was Robin. …and they never watched it. 👀" |
| Requester watched + others did | "Watched by 5 people — Robin was one of them." |
| Requester didn't watch + others did | "Watched by 5 people. Robin was not among them." |
| Never watched at all | "Never watched — a true hidden gem." |

Storage needed: per media item, `requester_watched` (bool) and
`watchers_beyond_requester` (count) — item-level facts about the *answer
user*, same disclosure class as the request itself (everyone already knows
who requested it). Computed in memory at sync from the Plex-id→Seerr-user
map; only the bool/count is stored.

#### B. Per-player metrics (leaderboard/profile material, M5)

All derived aggregates — one small stats row per user, no logs:

1. **Fulfillment rate** — % of your requests you actually watched.
   High = you follow through. Low = Backlog Dragon.
2. **Crowd-Pleaser index** — average watcher count of your requests.
   High = mainstream taste.
3. **Eclectic index** — % of your requests that ≤2 people ever watched.
   High = "you're just DIFFERENT" (the owner's word). The fun framing: low
   Crowd-Pleaser + high fulfillment = *cultist*; high Crowd-Pleaser =
   *trendsetter*; both low = *chaotic* (requests things nobody watches).
4. **Sole-watcher rate** — % of your requests that ONLY you ever watched.
5. **Phantom ratio** — things you watched that you never requested ÷
   things you requested. High = you live for other people's taste.
6. **Trendsetter count** — your requests that ≥2 OTHER people watched.
   "You surfaced 12 hits this year."

#### C. Server-wide trends (recap/M6 material, pure aggregates)

- **Fulfillment rate** server-wide: are people watching what they request?
- **Regret board**: most-requested items nobody ever watched.
- **Blind spots**: items requested but never watched by anyone.
- **Time-to-watch**: median days from request → first watch.
- **Most-watched request** and **least-watched request** of the year.
- **Player archetypes**: assign everyone a fun label from B's metrics
  (Trendsetter / Cultist / Backlog Dragon / Phantom / Chaotic Neutral).

#### D. v1 slice — ✅ IMPLEMENTED 2026-12-12

1. Migration `0008_watch_insights`: `watch_stats.requester_watched`
   (nullable) + `watchers_beyond_requester`; `user_watch_stats` per-user
   derived row (requests_count, own_tracked, own_watched, crowd_sum, sole,
   trendsetter, phantom). All computed in memory at sync from Plex ids;
   only derived counts persist. "Beyond requester" counts ALL viewers
   minus the requester (unknown Plex users still count as people).
2. Reveal lines from table A, rendered per situation (watched-too /
   never-watched-it 👀 / was-one-of-them / was-not-among-them / plain
   count / hidden gem).
3. B/C surfaces (leaderboards, archetypes incl. "Bless your heart",
   fulfillment %, phantom ratio) land with M5/M6 where they belong.

#### Privacy questions — RESOLVED (the owner: "love all of those")

1. Item-level `requester_watched` + beyond-requester count: **yes**.
2. Per-user derived stats (no names attached to watch events): **yes**.
3. "…was not among them" social info: **yes**.

#### Tone principle (the owner): kind, never mean

Metrics celebrate, they don't shame. The archetype for "requests lots but
nobody watches" is officially **"Bless your heart"** (the owner, 2026-12-11) —
warm Southern affection, never "Space Waster" or anything implying wasted
effort/disc space.
Archetype names and reveal copy must pass the "would this make someone
feel bad about their taste?" test. When in doubt, funny-warm, not
judgy. (This governs B/C labels everywhere they surface.)

### 18.5 Users & names (M6, the owner 2026-12-13)

**Ingest.** Seerr `/api/v1/users` is already synced (26 users: Plex id,
username, displayName, avatar, admin bit). The sync stays the single
ingest path; the admin page's "Sync now" makes it explicitly
admin-triggerable.

**Real names (D19).** New column `users.display_name_override`. Display
rule everywhere (options, decoys, reveals, leaderboards, exports):
`COALESCE(NULLIF(display_name_override,''), display_name)`. Re-sync updates
`display_name` only — overrides are never touched. Admin UI: the /admin user
table gets an inline rename form; every rename writes an audit entry
(`rename_user`, detail "old → new", actor = admin).

**Admin delegation (D20).** New column `users.is_game_admin`. Effective
admin = Seerr admin bit OR `ADMIN_SEERR_IDS` OR `is_game_admin`. Any
effective admin can promote/demote `is_game_admin` for others (audited,
self-demotion allowed; the owner can always recover via Seerr bit or env var).

### 18.6 Access control & open-internet hardening (M6, D20)

**The gate (test-pinned).**
1. Plex PIN → identity resolved once, token discarded (D7).
2. `matchUser` must find an ACTIVE (`deleted = 0`) user whose `plex_id`
   matches. No match → rejection page, NO session row, no user data.
3. Tests to pin: unknown Plex id rejected; deleted user rejected;
   opted-out user CAN log in (privacy §7 governs play, not access);
   rejected login creates no session and writes no user-visible trace.

**Optional approval mode.** `REQUIRE_ADMIN_APPROVAL=1` (default off):
users synced without `access_approved` land on a waiting page; an admin
approves from /admin (audited). the owner decides at launch whether the Seerr
sync itself is the approval.

**Hardening checklist (what exists / what M6 adds):**

| Control | Status |
|---|---|
| Session token: 128-bit random hex, hashed at rest, 30-day sliding | exists |
| `__Host-`/`__Secure-` cookies on HTTPS, HttpOnly, SameSite=Lax | exists |
| CSRF token on every state-changing route | exists |
| Security headers (CSP, nosniff, frame-deny, referrer-policy) | exists |
| HTTPS enforcement in prod (+ `/healthz` exemption) | exists |
| Per-user rate limits on round creation + guesses | exists |
| Secret redaction in logs (Seerr/Tautulli keys) | exists |
| Dependency scanning (`make vuln`), pinned toolchain | exists |
| **Per-IP rate limit on `/auth/*` (login start/poll/callback)** | M6 adds |
| **Global per-IP limiter (all routes, generous)** | M6 adds |
| **Login-rejection audit + log line (who tried)** | M6 adds |
| **Approval gate for new users (optional)** | M6 adds |
| **Failed-login/unknown-account tests (§18.6 gate above)** | M6 adds |

**Threat model notes (honest):**
- An attacker with a *random* Plex account: rejected at the gate (not in
  Seerr's user table).
- An attacker with a *compromised Plex account belonging to the home
  server*: gets in — same trust boundary as Seerr/Tautulli/Jellyfin
  themselves. Approval mode narrows this window.
- Session-token brute force: infeasible (128-bit, hashed at rest).
- Credential stuffing: n/a — no local passwords exist.
- DoS: rate limits + Cloudflare in front (deploy milestone); single-node
  SQLite is a availability tradeoff already accepted (2–5 players).
- Data exfiltration of opted-out users: §13 no-leak suite pins it.

**Retirement plan (after M6–M8):** rename pass (game outgrew "Seerr
Guess Who" — decide the public name), sanitize repo + README + tests
(`example.com` domain, real names, tokens, Seerr/Tautulli URLs →
placeholders), then close this doc and switch to per-issue work.
- **2026-12-13 — Playtest bugfix batch + DB moved to a named volume
  (v0.3.1).** Playtest findings fixed: (1) blank clickable option — the
  engine's pool queries now exclude media without fetched metadata
  (`meta_synced_at IS NOT NULL`), the rule the old eligible_media view had;
  (2) "Double or nothing" renamed to "Bonus —" (the flat-25 single shot is
  not a wager); (3) the start-menu Play card is retired by app.js once a
  round lands in #game; (4) the SnitchList logo links to the landing page;
  (5) multi-answer reveals use readable English ("A and B", "A, B, and C").
  **Infrastructure:** `data/` moves from a host bind mount to the named
  volume `snitchlist-data`. Root cause of BOTH DB-corruption incidents
  (zeroed file; "malformed" while the app was healthy) is the VirtioFS
  bind-mount sharing layer showing the host and container different bytes
  for the same file — an unsupported SQLite topology. The named volume
  lives on the VM disk with real POSIX semantics; D3 (local, never NFS)
  still holds. Backup snapshots deferred until an official deployment
  exists (owner: local dev DBs "are made to be trashed").
- **2026-12-13 — Playtest fix batch #2 (v0.3.3).** (1) **Guesses hung
  during sync**: the store is single-connection and watch sync held it
  inside one long write transaction (~minutes), starving every gameplay
  write (playtest: frozen choice buttons, `context canceled` in logs).
  watchsync restructured per the owner's direction — "a single atomic
  change at the end of a sync, and the sync act shouldn't block the game":
  phase A resolves keys/seasons via autocommit (network-bound, no lock),
  phase B applies everything in ONE short pure-SQL transaction (atomicity
  preserved, lock held for milliseconds). Migration 0015: `key_failures`
  negative cache (24h TTL) — the ~475 permanently-400ing orphaned keys
  cost one lookup/day instead of one per sync (~95s saved per pass).
  (2) **Admin opt-out 500'd** ("action failed"): bonus rows' self-FK
  (`bonus_of`) orphaned when their main round was deleted by opt-out/hide
  (the bonus itself never mentioned the user). Both privacy paths now
  delete children first; reproduction tests added. (3) **Audit log
  legibility**: actor/target NAMES instead of ids and Go struct dumps
  (`sql.NullString` was printing as `{7 true}`), action-aware id
  resolution (user vs media namespaces), second-precision timestamps,
  Details column (rename shows old → new).
