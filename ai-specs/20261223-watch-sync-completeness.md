# Watch-sync completeness — get to ~100% match, make sync reliable & durable

- **Date:** 2026-12-23
- **Status:** DIAGNOSIS COMPLETE. Fix NOT started. Awaiting owner approval + design-doc sign-off before implementation (repo rule: design doc before big changes; data/service changes need human go-ahead).
- **Branch:** `feat/custom-game` (from `main`). **Not pushed, no PR** (owner hold).
- **Deployed:** container `snitchlist-app-1` runs `snitchlist 0.21.0 (commit 1221173, branch feat/custom-game)`. VERSION bumped to 0.21.0 this session (`1221173`).
- **This bug is orthogonal to the custom-game / seen-uniqueness work.** It lives in `internal/watchsync` (the importer), not in the game-logic commits. Do not conflate the two.

---

## §0 — Owner priority (verbatim, 2026-12-23) — THE GOAL

> "we need to focus on the match percent for the sync, we should be syncing 100% of the data,
> and anything that doesn't match would seem - to me - to indicate a bug in our code that needs
> fixed. Let's get us as close as we can to 100% sync, that's the goal. IF, for some reason, we
> find we CAN'T do that, then we treat the rows that can't be synced as one-offs and deal with
> that behavior. But let's worry less about 'What happens if we don't sync' and instead worry
> about making Sync reliable and durable."

Reading of the priority, in order:
1. **Maximize sync match rate.** Anything that fails to map is presumed a **code bug to fix**, not
   expected behavior. Graceful degradation is explicitly NOT the goal here.
2. **Only if a subset is provably unmappable** (genuinely orphaned history keys), treat those as
   one-offs and handle that behavior — after exhausting real fixes.
3. **Reliability + durability of the sync itself** is the deliverable, not fallback UX.
4. Do NOT repeat the "repeat rather than run dry" framing from the custom-game work here — that was
   about game *content* dealing. This is about *import completeness*. Different concern.

---

## §1 — Symptoms (owner screenshots, 2026-12-23)

Files:
- `/Users/glarizza/Desktop/Screenshot 2026-12-23 at 2.58.29 PM.png` — Tautulli History, search "running": **glarizza** (2026-01-03, tvOS) and **k******* (2025-12-30, Opera) both watched **The Running Man (2025)**.
- `/Users/glarizza/Desktop/Screenshot 2026-12-23 at 2.58.10 PM.png` — SnitchList **watch_count** ("How many watched?") for The Running Man answered **"It was 0."** Wrong (≥2 watchers exist).
- `/Users/glarizza/Desktop/Screenshot 2026-12-23 at 2.55.54 PM.png` — SnitchList **matchup** Junk or Jackpot? vs The Sandlot, "Watch counts: 1 vs. 0", answer Junk or Jackpot, owner picked The Sandlot. Owner watched **both**; one side reads 0. Wrong.
- `/Users/glarizza/Desktop/Screenshot 2026-12-23 at 2.56.12 PM.png` — SnitchList matchup Avicii - My Last Show, "Watch counts: 1 vs. 0" (owner flagged a related FNAF watch as also wrong; same 1-vs-0 shape).

Common shape: **some titles report 0 (or too few) watchers even though watch history exists.** Titles/posters render correctly (from `media`); only the counts are wrong.

---

## §2 — Ground truth (live DB + container logs, read-only probes)

### §2.1 `media` rows for the affected titles
| id | tmdb_id | type | title | year |
|---|---|---|---|---|
| 548 | 1275945 | movie | Avicii - I'm Tim | 2024 |
| 547 | 1397314 | movie | Avicii - My Last Show | 2024 |
| 642 | 507089 | movie | Five Nights at Freddy's | 2023 |
| 329 | 309334 | tv | Junk or Jackpot? | 2025 |
| 407 | 798645 | movie | The Running Man | 2025 |
| 601 | 11528 | movie | The Sandlot | 1993 |

### §2.2 users
- `1` glarizza (deleted=0, opted_out=0) — active.
- `21` k***** (deleted=0, opted_out=0) — active.

### §2.3 `user_watched` rows present for these titles (all glarizza, synced_at 2026-12-23T22:54:49Z)
- 548 (Avicii - I'm Tim) watched=1 season=0
- 601 (The Sandlot) watched=1 season=0
- 642 (Five Nights at Freddy's) watched=1 season=0

### §2.4 `user_watched` rows MISSING (despite history existing)
- **407 The Running Man: NO row for glarizza OR k*****.** → game computes 0.
- **329 Junk or Jackpot?: NO row for glarizza.** → the 1-vs-0 matchup had the wrong side at 0.
- **547 Avicii - My Last Show: NO row.**

### §2.5 game-view watcher counts (the exact query the game uses)
`SELECT uw.media_id, COUNT(DISTINCT uw.user_id) FROM user_watched uw JOIN users u ON u.id=uw.user_id WHERE uw.watched=1 AND u.deleted=0 AND u.opted_out=0 AND uw.media_id=? GROUP BY uw.media_id`
- 548→1, 642→1, 601→1. **407, 329, 547 absent (→0).**

### §2.6 overall stats
- `user_watched`: 834 rows, all watched=1, 16 distinct users.
- `media`: 728 rows, 719 meta_synced.
- `plex_key_map`: **384** entries. For the six titles above, ONLY 548/601/642 present (plex_key 13837/8764/7093, synced_at **2026-12-13** — an old cached run). **407/329/547 have NO plex_key_map entry (never mapped).**
- `key_failures`: **722** entries; newest `failed_at` = 2026-12-23T22:44:24Z (all within the 24h TTL at sync time).
- `season_key_map`: 281 entries.

### §2.7 container logs (startup sync)
```
INFO "watch sync enabled"
INFO "sync complete" users:26 requests:791 mediaAdded:0 metadataUpdated:0
INFO "watch sync complete" historyRows:7763 keysMapped:384 media:384 facts:834
```
- **No WARN / ERROR / FATAL lines at all.** All skips are silent.
- `historyRows:7763` but Tautulli UI reports **10,314 total entries** → possible **fetch-level** gap on top of the mapping gap. OPEN ITEM (see §6.1).

---

## §3 — Root cause (code trace, `internal/watchsync/watchsync.go`)

`Syncer.RunOnce` flow:
1. **Fetch:** page Tautulli history (`historyWithRetry`, `pageSize=1000`, `maxHistoryPages=50` → ≤50k). Aggregate per rating key (`perKey`) and per (plex user, fact key) (`perUser`). Movies: fact key = `rating_key` (grandparent==0). Episodes: fact key = `parent_rating_key` (season), show = `grandparent_rating_key`.
2. **PHASE A (network, autocommit, OUTSIDE the tx):** resolve keys→media.
   - `mapKey(key)`: check `plex_key_map` cache → else `Client.MetadataGUIDs(key)` → `tautulli.TMDBID(guids)` → look up `media` by (tmdb_id, type) → cache in `plex_key_map`. Returns 0 = unknown/failed.
   - `mapSeason(key)` + `parseSeasonTitle` for show fact keys (only "Season N"/"Specials" parse; anything else → 0 → skip).
   - **Silent-skip paths in `mapKey` (no log line):**
     a. `keyRecentlyFailed(key)` → 24h **negative cache** (`key_failures`, `keyFailureTTL=24h`) → returns (0,nil), skips WITHOUT calling the API.
     b. `TMDBID(guids)==0` (metadata has no `tmdb://` guid) → returns (0,nil).
     c. media-not-found for the resolved (tmdb_id,type) → returns (0,nil), not cached.
     (Only a hard API *error* logs `Warn "key mapping failed"` — and none appeared, so (a)/(b)/(c) fired.)
   - `resolved[key]=mediaID` (0 = skip). `KeysMapped` counts only mediaID!=0.
3. **PHASE B (one short tx):** upsert `watch_stats`; `writeFacts` upserts `user_watched`; then **PRUNE**:
   - `DELETE FROM watch_stats WHERE synced_at <> ts`
   - `DELETE FROM user_watched WHERE synced_at <> ts`
   - **The prune is destructive:** any fact NOT re-written this pass is deleted. A key merely *skipped* this pass (paths a/b/c) doesn't leave its old row intact — it erases it. This is how previously-good facts vanish.

`writeFacts` skip conditions: plex user not in `plexToUser`, opted-out, movie `resolved[factKey]==0`, show `seasonNums[factKey]==0` or `resolved[fa.show]==0`.

`tautulli.TMDBID` (client.go:170): scans GUIDs for `tmdb://` prefix, `strconv.Atoi`; returns 0 if none.

**Compound failure:** silent skip (negative cache / no-tmdb / not-found) + destructive prune ⇒ missing `user_watched` rows ⇒ watcher count 0 ⇒ wrong watch_count / matchup answers. Titles still render because `media` is intact.

**Not the cause:** fetch paging is NOT truncated (7763 < 50k). Privacy filters are correct (glarizza/k***** active, not opted out). `plexToUser` mapping works (the 3 present rows are glarizza's).

---

## §4 — Answering the owner's "how does it decouple?" question

The watch count is **not stored on the title**. `media` holds the title; the count is a live
`COUNT(DISTINCT user_id)` over `user_watched` joined to active users, per `media_id`. Nothing
decouples count-from-title in code — the **fact rows are simply absent**, so the join honestly
returns 0. A per-content Go aggregate object would NOT fix this: the loss is at **import**
(key→media mapping + the prune), not at storage layout. The schema already links everything by
`media_id`, and a per-content aggregate already exists (`watch_stats`). Fix is upstream of storage.

---

## §5 — The target: define "match percent"

Two complementary metrics to instrument and drive toward ~100% (for mappable rows):
- **Key match rate** = (distinct Plex rating keys in history that resolve to a media row) /
  (distinct rating keys in history). Movies by `rating_key`; shows by `grandparent_rating_key`.
- **Fact coverage** = (`user_watched` rows written) / (expected (user, movie-or-season) pairs
  derivable from history for active, non-opted-out users).

Residual after real fixes = **genuinely orphaned keys** (history entries whose media is not in our
`media` table at all). Those are the only legitimate "one-offs." Everything else is a bug.

**Success criterion (owner):** key match rate and fact coverage ≈100% for mappable rows; the
unmapped remainder is provably orphaned and documented as one-offs.

---

## §6 — Investigation next steps (read-only, no approval needed)

### §6.1 Reconcile fetch completeness (NEW, important)
Sync read `historyRows:7763`; Tautulli UI says **10,314**. Determine whether `tautulli.Client.History`
filters/excludes rows (params, type, time window, user scope) or whether the UI total counts
differently. If the sync is only fetching ~75% of history, that is a **fetch-level** completeness bug
and must be fixed before/alongside mapping. Inspect `internal/tautulli` History call + params.

### §6.2 Per-title skip-path determination
For Running Man (407), Junk or Jackpot (329), Avicii - My Last Show (547): find their Plex rating
keys (via Tautulli history/metadata, read-only) and determine which silent-skip path fired:
- in `key_failures` (negative cache) → path (a);
- not in `key_failures` but no `plex_key_map` entry → path (b) no-tmdb or (c) not-found;
- call `MetadataGUIDs(key)` for the key to see whether a `tmdb://` guid exists and whether it matches
  the `media.tmdb_id`.
This distinguishes the fixes (retry/negative-cache vs resolution fallbacks).

### §6.3 Add sync accounting (instrumentation — the enabler for "match percent")
Extend `Result` / the "watch sync complete" log to break down where rows are lost:
`historyRows → distinctKeys → mappedKeys → factsWritten`, plus counts per silent-skip path
(negatively-cached / no-tmdb / not-found / season-unparsable) and a list (or count) of unmapped keys
with reasons. Without this you cannot measure or verify the match percent. This is the first code
change and is low-risk (log/metric only).

---

## §7 — Fix plan (to be approved; design-doc level)

Priority order per owner: reliability + durability + ~100% match. Degrade-to-repeat is NOT in scope.

- **F1. Instrument (see §6.3).** Measure the match percent and the per-path loss counts first.
- **F2. Non-destructive prune.** Stop `DELETE ... WHERE synced_at <> ts` from erasing facts for keys
  that merely failed to map this pass. Keep a fact unless history definitively says unwatched (or the
  media row is gone). This alone stops good data vanishing.
- **F3. Negative-cache correctness.** Distinguish "orphaned key (genuinely unmappable)" from
  "transient network/Tautulli failure." Do not let a transient failure lock a key out for 24h and
  (with F2 absent) delete its fact. Retry expired/failed keys that correspond to known media.
- **F4. Resolution fallbacks.** When GUIDs lack a `tmdb://` guid, add safe fallbacks (imdb→tmdb, or
  title+year match) — but NEVER guess a season number or a wrong media match (a wrong season = a
  wrong fact; existing code deliberately refuses to guess, keep that discipline for season, be
  careful for title/year).
- **F5. Fetch completeness.** Resolve §6.1; if History filters rows, make the sync fetch the full set.
- **F6. Backfill / re-sync** after fixes so missing watches land (a data mutation — needs approval).
- **F7. One-offs.** Only after F1–F6: document the provably-orphaned residual as one-offs with a
  defined behavior.

---

## §8 — Open questions / decisions for the owner

1. Approve F1 (instrumentation) first so the match percent is measurable? (Recommended: yes.)
2. For F2 (non-destructive prune): agree that a fact should persist until history says unwatched,
   rather than being deleted on a mapping miss?
3. For F4: are title+year fallback matches acceptable, or tmdb/imdb only? (Wrong matches are worse
   than missing, per the existing "never guess a season" discipline.)
4. Backfill (F6) is a write to the live volume — explicit go-ahead required when ready.
5. Confirm the one-off policy for provably-orphaned keys once the measurable residual is known.

---

## §9 — Testing plan (TDD, repo rule)

- Unit: `mapKey` skip paths (negative-cache hit, no-tmdb, not-found) each produce the documented
  Result accounting; `writeFacts` skips only for the documented reasons.
- Unit: prune is non-destructive for unmapped-but-previously-good keys (F2 regression test).
- Unit: `parseSeasonTitle` unchanged (still refuses to guess).
- Reconciliation test: given a fixture history + media set, assert key match rate and fact coverage
  equal the expected (mappable) value; assert the residual equals the orphan set.
- Live (read-only): the §2/§6 probes re-run post-fix to show 407/329/547 now map and their counts
  are non-zero; match percent reported from the new accounting.
- `make test` (incl. `-race`) + `make vuln` green before any commit.

---

## §10 — Risks & data-safety constraints

- **Do not mutate live data without explicit approval.** All probes so far were `mode=ro`. The volume
  is intact; rows are MISSING (incomplete), not corrupted.
- Wrong media/season matches are worse than missing facts (wrong answers). Keep the "never guess"
  discipline for season; be conservative for title/year fallbacks.
- Privacy amendment (§2 of ai-specs/20261212-snitchlist-watch-game.md): per-user storage stays at
  the minimum grain (user, season/movie) → watched + timestamps + episode count. Do NOT expand
  storage while fixing (no per-episode rows, no view counts per user, ever). Opted-out/deleted users
  never written.
- The sync's PHASE A runs outside the tx deliberately (network); keep write locks short (playtest
  incident 2026-12-12: guesses hung during sync).
- Key constants to respect: `pageSize=1000`, `maxHistoryPages=50`, `keyFailureTTL=24h`,
  `MetaThrottle=200ms`.

---

## §11 — Repro / probe commands (copy-paste)

DB (read-only):
```
docker run --rm -v snitchlist_snitchlist-data:/data:ro -v /tmp/probe.sql:/probe.sql:ro alpine \
  sh -c 'apk add --no-cache sqlite >/dev/null 2>&1; sqlite3 "file:/data/snitchlist.db?mode=ro" < /probe.sql'
```
(useful selects: media by title LIKE; user_watched by media_id; the game-view watcher-count query;
`SELECT COUNT(*) FROM key_failures / plex_key_map / season_key_map`; plex_key_map rows for media_id
IN (407,329,547,601,642,548)).

Logs:
```
docker logs snitchlist-app-1 2>&1 | grep -E '"level":"(WARN|ERROR|FATAL)"'
docker logs snitchlist-app-1 2>&1 | grep -iE 'watch|sync' | grep -viE '"level":"DEBUG"'
```

---

## §12 — Repo / branch / deploy state (as of 2026-12-23)

- Branch `feat/custom-game`, from `main`. Commits this session (oldest→newest): `3549355` test
  (mustQuestion round-restart) · `09d4ec1` feat seen-uniqueness stages 1–3 · `914d812` docs ·
  `df442da` feat stage 4 namevar + dead-code cleanup · `85fcbc5` docs · `1221173` chore(release)
  VERSION 0.21.0. (Earlier: `a98792b` watch-count answer fix, `308c0ac` repeat-rather-than-run-dry.)
- **Not pushed, no PR** (owner hold until playtest verdict).
- Deployed container: `snitchlist 0.21.0 (commit 1221173, branch feat/custom-game)`, healthy.
- `internal/watchsync/watchsync.go` is **UNCHANGED** by this session's work — the bug predates and is
  orthogonal to the custom-game / seen-uniqueness commits.

---

## §13 — Repo conventions that govern this fix

- Spec lives in `ai-specs/` as `YYYYMMDD-<slug>.md`; append-only (supersede, never rewrite).
- Design doc approved BEFORE implementation for changes this size.
- TDD mandatory; `make test` + `make vuln` green before commit.
- No direct commits to `main`; merges human-only.
- Non-gendered pronouns (they/them); made-up names in fixtures; attribute feedback to its source
  (e.g. "owner priority 20261223", "owner screenshots 2026-12-23"), never to a person.
- Commits signed via `GIT_CONFIG_GLOBAL=/Users/glarizza/.gitconfig-harness`.
- Human approval required for service/data changes (redeploy, backfill, volume writes).

---

## §14 — Implementation log

- **2026-12-23 — F1 (sync accounting) landed** as `dbde2af` on `feat/custom-game`.
  `internal/watchsync`: `Result` gains RecordsTotal / DistinctKeys / KeysUnmapped /
  FactsAttempted plus SkipNegCached / SkipNoTMDB / SkipMediaUnknown / SkipAPIError;
  `mapKey` now returns a `keySkip` reason; `writeFacts` reports attempted-vs-written;
  the "watch sync complete" log line reports the full breakdown. **Instrumentation
  only** — no change to mapping, caching, or pruning. New test
  `TestWatchSyncAccountsEveryLossPath` pins the counters; `make test` + `make vuln`
  green. Next: run the instrumented sync against the live instance (needs a redeploy,
  owner go-ahead) to capture the match-percent baseline and settle §6.1 (does
  Tautulli report recordsTotal 10,314 or 7,763?).
- **2026-12-23 — baseline captured** after redeploy (image rebuilt at `ef8112b`, owner
  approved). Live "watch sync complete": `historyRows:7763 recordsTotal:10314
  distinctKeys:847 keysMapped:384 keysUnmapped:463 skipNegCached:398 skipNoTMDB:7
  skipMediaUnknown:58 skipAPIError:0 media:384 factsAttempted:1673 facts:834`. Findings:
  - **§6.1 ANSWERED — there IS a real fetch gap.** Tautulli reports `recordsTotal`
    **10,314** but the sync paged only **7,763** rows: **2,551 (24.7%) never fetched.**
    Paging stops early (a short page or an offset cap), so a quarter of history is lost
    before mapping even starts.
  - **Key match rate 384/847 = 45%.** Of the 463 unmapped keys: **398 negatively cached**
    (matches the old "~475 orphaned" note), **58 media-unknown** (tmdb resolved but no
    media row), **7 no-tmdb**, **0 API errors**.
  - **Fact coverage 834/1673 = 50%.** Half of active-user watch facts are dropped because
    their key never resolved — the direct cause of the wrong watch counts the owner saw.
  - Open: (1) why paging stops at 7,763; (2) whether the 398 neg-cached / 58 media-unknown
    are genuinely orphaned (one-offs) or recoverable; (3) why the complained-about titles
    (Running Man / Junk or Jackpot / Avicii-My-Last-Show — all present in `media`) don't map.

---

## §15 — Live investigation findings (read-only probes vs Tautulli + db volume)

After the F1 baseline, ran read-only probes to locate the real loss causes. All
probes were GETs / `mode=ro`; nothing was mutated.

### §15.1 The fetch "gap" is a Tautulli artifact, not our bug (§6.1 CLOSED)
- `get_history` returns **7,763 rows max** (offset 7763+ → empty), spanning
  2023-02-08 → 2026-12-23. `recordsTotal` claims **10,314** — 2,551 counted but
  never returned at *any* offset.
- Our sync already fetches **100% of retrievable history**; the paging loop
  correctly stops when the data runs out. The 2,551 are a Tautulli count-vs-data
  inconsistency we cannot page around. **Not a sync-code bug.**

### §15.2 The dominant real loss is ORPHANED content — and it is RECOVERABLE
- The 398 neg-cached keys are **orphaned**: their Plex items were deleted, so
  `get_metadata` consistently fails. Verified: Running-Man candidate key **43925**
  fails 3/3 (empty body) while a good key returns 6,965 bytes; these keys sit in
  `key_failures` from prior syncs; matches the "~475 orphaned" note.
- **The owner's specific titles are orphaned.** Running Man = rating key **43925**:
  its history row reads `The Running Man | 2025 | movie`, but `get_metadata` is
  dead for it and `plex_key_map` has **zero** rows for media 407. Junk or Jackpot
  / Avicii-My-Last-Show are likewise absent from the resolving keys.
- **KEY DISCOVERY: the history row itself carries `title` / `year` / `media_type`**
  (denormalized at play time), plus a Plex-internal `guid` (not TMDB). An orphaned
  watch is still identifiable — by title+year+type — even when metadata is gone.
- Title matching is **unambiguous** for these: "The Running Man"→media 407,
  "Junk or Jackpot?"→329, "Avicii - My Last Show"→547 — each a single media row.

### §15.3 Smaller channels
- **58 media-unknown:** TMDB resolved but no media row (watched-but-not-cataloged).
- **7 no-tmdb:** metadata lacks a tmdb guid.

### §15.4 Revised fix direction (PROPOSED — pending owner sign-off)
The original F2/F6 (prune / negative-cache) are **not** the main lever. The
high-value fix is **orphaned-content recovery**: when `mapKey` fails, fall back to
matching the history row's `(title, year, media_type)` against `media`, requiring
an **unambiguous** match (exactly one row) and skipping ambiguous/none — never
guess (repo discipline). This needs title/year/type captured during paging
(currently discarded) and threaded to mapping. F2 (non-destructive prune) remains
a worthwhile safety net. The 2,551 fetch-artifact rows and truly-unmatched titles
are documented one-offs.

### §15.5 CORRECTION — the "fetch gap" is recordsFiltered vs recordsTotal, not missing data
Deeper probing of the `get_history` pagination metadata resolved §15.1 precisely:
- The response carries **`recordsFiltered: 7766`** and **`recordsTotal: 10316`**.
  `get_history` returns the *filtered* set; our sync already fetches **100% of it**.
  The "~2,550 gap" was comparing against `recordsTotal` (the unfiltered count),
  **not a real fetch shortfall. There is no fetch bug.**
- Tautulli applies a **default filter** excluding ~2,550 rows (10316−7766).
  Profile of the 7,766 that survive: `watched_status` ∈ {0, .25, .5, .75, 1}
  (partial AND complete plays), no archived libraries/users, 7043 episodes +
  723 movies, oldest 2023-02-08, newest = today. The filter is expensive
  (`filter_duration: 22m46s`), so it is not a trivial SQL WHERE.
- **The ~2,550 filtered-out rows cannot be inspected via get_history** — they are
  not returned. Their commonality is undetermined from the API alone; it would
  take Tautulli-side investigation (its db / settings / version) to characterize.
  They are **not** the orphaned content of §15.2 (orphaned items like Running Man
  *are* returned by get_history).
- Implication: the fetch channel is **not** a loss source for our sync. The real
  fixable loss remains §15.2 (orphaned content, recoverable via title match).
  Whether the ~2,550 *should* be synced is a separate Tautulli-filter question.

### §15.6 — HYPOTHESIS PROVEN: exact title-match recovers orphaned watches
Proved the §15.4 recovery approach at scale: dumped the full history (7,765
rows), the media catalog (728), and the mapped-key set (385), then matched each
unmapped watch key's history-row title/year/type against the catalog (exact,
no normalization).

- **MOVIE keys:** 134 unmapped → **50 recoverable** (exactly 1 media match),
  84 not in catalog, **0 ambiguous**. 75 watch events recovered.
- **TV SHOW keys:** 255 unmapped → **65 recoverable**, 190 not in catalog,
  **0 ambiguous**. **562 watch events** recovered.
- Total **115 keys / 637 watch events recoverable, ZERO ambiguous matches** —
  the exactly-one-match rule guarantees we never guess (§15.4 discipline holds).
- **Owner-flagged titles confirmed:** Running Man key 43925 → media 407 (exact,
  unique); Junk or Jackpot? show key 45563 → media 329 (exact, unique), with
  `parent_title="Season 1"` supplying the season number. (Avicii-My-Last-Show has
  no watch row — it was a matchup subject, not necessarily watched.)
- TV season numbers are recoverable from the history row's `parent_title`
  ("Season N"), so TV facts are writable without Plex metadata.
- The 274 no-match keys (84 movies + 190 shows) are genuinely absent from the
  Seerr catalog (year-agnostic matching also finds nothing); tracking those needs
  catalog expansion — a separate question.

**Conclusion:** orphaned-but-cataloged watches ARE recoverable via exact
title/year/type match. This is the fix to implement (§15.4).

---

## §16 — Orphan-Recovery Implementation Plan (owner-approved 2026-12-24)

**Owner decisions:** (1) **reuse `plex_key_map`** to cache title-matched keys
(no new migration — its schema `plex_key, media_id, media_type, synced_at` fits).
(2) **Normalization = minimal**: `TRIM` whitespace on both sides only; NO
case-folding, NO punctuation-stripping, NO fuzzy. Exact match proved clean
(§15.6, 0 ambiguous); fuzzy risks wrong matches vs the never-guess rule.

**Goal:** recover orphaned-but-cataloged watches by matching the history row's
own `title`/`year`/`media_type` (denormalized by Tautulli at play time) to our
`media` catalog when `get_metadata` is dead. Proven viable: 115 keys / 637
events, 0 ambiguous (§15.6).

### §16.1 Required code changes

**A. `internal/tautulli/client.go` — extend `HistoryRow`.** It currently parses
only `rating_key, parent_rating_key, grandparent_rating_key, media_type, date,
user_id`. ADD: `Title string \`json:"title"\``, `Year int \`json:"year"\``,
`GrandparentTitle string \`json:"grandparent_title"\``, `ParentTitle string
\`json:"parent_title"\``. (API sends these; year is a number, titles strings,
empty for movies' parent/grandparent.)

**B. `internal/watchsync/watchsync.go` — capture metadata during paging.** In
`RunOnce`'s paging loop (which builds `perKey`/`perUser`), also build a
`keyMeta map[int]rowMeta{title string; year int; mediaType string; seasonTitle
string}` keyed by the relevant rating key: movies → `rating_key` gets
`(title, year, "movie")`; episodes → `grandparent_rating_key` gets
`(grandparent_title, 0, "tv")` and `parent_rating_key` gets the season title
(`parent_title`).

**C. `internal/watchsync/watchsync.go` — add `matchMediaByTitle`.**
```go
// Returns the media id ONLY when exactly one row matches (never guess).
func (s *Syncer) matchMediaByTitle(ctx context.Context, title string, year int,
    mediaType string) (int, bool)
```
Query `SELECT id FROM media WHERE TRIM(title)=TRIM(?) AND media_type=?` (plus
`AND year=?` when `mediaType=="movie"` and `year!=0`). Return `(id,true)` iff
exactly one row; else `(0,false)`.

**D. Wire into PHASE A (`RunOnce` key loop).** After `mapKey` returns
`mediaID==0`, look up `keyMeta[key]`; call `matchMediaByTitle`. On success:
set `resolved[key]=mediaID`, **`clearKeyFailure(key)`** (a resolvable key must
not stay negatively cached — else the 24h TTL shadows the new cache), and
**INSERT/UPSERT into `plex_key_map`** (owner's reuse choice). Increment a new
`Result.TitleMatched` counter. On failure, behave as today (skip).

**E. TV seasons.** In the `seasonNums` pre-resolve loop, when `mapSeason` yields
0/error, fall back to `parseSeasonTitle(keyMeta[fk].seasonTitle)` so an
orphaned season still gets its number from `parent_title` ("Season N" → N;
"Specials" → seasonSpecials). `parseSeasonTitle` already exists (watchsync.go
~L478).

**F. Accounting.** Add `TitleMatched int` to `Result`; include it in the
"watch sync complete" log line (consistent with F1 observability).

### §16.2 Test plan (TDD — repo rule; write tests first)
- Extend `fakeTautulli` + `row`/`rowEp` helpers (watchsync_test.go) to emit
  `title`/`year`/`grandparent_title`/`parent_title`.
- `matchMediaByTitle`: unique→id; zero→false; **two rows same title→false**
  (ambiguous must skip).
- RunOnce integration: orphaned key (metadata 400s via `errorKeys`) whose title
  matches a seeded media row uniquely → `user_watched` fact written, key cached
  in `plex_key_map`, `Result.TitleMatched==1`. Ambiguous title → no fact.
  Not-in-catalog → no fact.
- TV: episode whose show key is orphaned + `parent_title="Season 2"` → fact at
  the right season.
- Caching: a second `RunOnce` hits `plex_key_map` (no re-match; assert via
  `metaHits` / that `matchMediaByTitle` is not re-invoked).
- All existing watchsync tests must stay green.

### §16.3 Constraints & current state
- Gates before commit: `make test` (vet + `-race ./...`) AND `make vuln`.
- Signed commits via `GIT_CONFIG_GLOBAL=/Users/glarizza/.gitconfig-harness`.
- **No push / no PR** (owner hold). Redeploy + any live-db backfill need explicit
  owner approval (service/data change rule).
- Privacy: `user_watched` grain unchanged (user, season/movie → watched);
  title-matching stores no new user-identifying data.
- Never-guess: only an exactly-one title match is accepted.
- State: branch `feat/custom-game`, HEAD `0fdd2db`, tree clean, VERSION 0.21.0,
  not pushed. Deployed container is `0.21.0/ef8112b` (PRE-fix). Suggested commit
  sequence: (1) HistoryRow fields + matchMediaByTitle + unit tests; (2) paging
  capture + PHASE A wiring + integration tests; (3) TV season fallback +
  caching + accounting. Commit each increment green.

### §16.4 Out of scope (deliberately deferred)
- The **274 no-match keys** (watched but never in the Seerr catalog) — would
  need catalog auto-expansion from watch rows; separate feature.
- The **~2,550 Tautulli-filtered rows** (§15.5) — a Tautulli-side filter
  question, not sync code.
- Analysis dumps lived in `/tmp/snitchdump/` (ephemeral, personal data);
  conclusions are captured here — they are NOT needed to implement.