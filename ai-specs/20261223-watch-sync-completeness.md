# Watch-sync completeness — get to ~100% match, make sync reliable & durable

- **Date:** 2026-12-23
- **Status:** IMPLEMENTING orphan recovery (§16 as revised by §17). Review corrections in §17 supersede parts of §15/§16; read §17 before acting on anything earlier.
- **Origin:** found while playtesting the work in `20261221-watch-count-answer-mismatch.md` and `20261221-seen-uniqueness-and-watch-count.md`. Once the watch-count answer was coupled to its own title, wrong *counts* became visible.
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
- owner screenshot (Screenshot 2026-12-23 at 2.58.29 PM.png) — Tautulli History, search "running": **player A, the owner** (2026-01-03, tvOS) and **player B** (2025-12-30, Opera) both watched **The Running Man (2025)**.
- owner screenshot (Screenshot 2026-12-23 at 2.58.10 PM.png) — SnitchList **watch_count** ("How many watched?") for The Running Man answered **"It was 0."** Wrong (≥2 watchers exist).
- owner screenshot (Screenshot 2026-12-23 at 2.55.54 PM.png) — SnitchList **matchup** Junk or Jackpot? vs The Sandlot, "Watch counts: 1 vs. 0", answer Junk or Jackpot, owner picked The Sandlot. Owner watched **both**; one side reads 0. Wrong.
- owner screenshot (Screenshot 2026-12-23 at 2.56.12 PM.png) — SnitchList matchup Avicii - My Last Show, "Watch counts: 1 vs. 0" (owner flagged a related FNAF watch as also wrong; same 1-vs-0 shape). **→ §17.1 C5: the Avicii/FNAF data is correct; My Last Show was never played.**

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
- `1` player A, the owner (deleted=0, opted_out=0) — active.
- `21` player B (deleted=0, opted_out=0) — active.

### §2.3 `user_watched` rows present for these titles (all player A, synced_at 2026-12-23T22:54:49Z)
- 548 (Avicii - I'm Tim) watched=1 season=0
- 601 (The Sandlot) watched=1 season=0
- 642 (Five Nights at Freddy's) watched=1 season=0

### §2.4 `user_watched` rows MISSING (despite history existing)
- **407 The Running Man: NO row for player A OR player B.** → game computes 0.
- **329 Junk or Jackpot?: NO row for player A.** → the 1-vs-0 matchup had the wrong side at 0.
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

**Not the cause:** fetch paging is NOT truncated (7763 < 50k). Privacy filters are correct (players A/B active, not opted out). `plexToUser` mapping works (the 3 present rows are player A's).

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
- **→ §17.1 C2: many of these were re-keyed (re-added under a new Plex key), not deleted.**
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
  **→ §17.1 C1: this is history *grouping* (`grouping=1`), not a filter, and
  `filter_duration` is summed watch time, not query time.**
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

- **→ §17.1 C3: 74 further unmapped keys are live-TV episodes with no show key, which this tally left out.**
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

**→ D and E are revised by §17.2 (narrower fallback eligibility, the error path, a TV year guard, season cross-check).**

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
---

## §17 — Review corrections + revised plan (2026-12-23, second-opinion pass)

A second review of §1–§16 against the code and fresh read-only probes:
Tautulli GETs, the db volume mounted read-only, and a full grouped history
dump of 7,766 rows. It found one shipping bug in increment 1, several
factual corrections, and two places where the §16 plan would write
**wrong** facts. Owner direction on the findings (verbatim intent): fix the
spec, make the proposed changes, and **defer** any of the proposed cuts
(F2/F3/F5/F6, merging increments) until the work gives a better picture.

### §17.0 Restated goal (owner, 2026-12-23)
"100%" in §0 was relative to the volume of misses at the time. The target
is **as close to complete as we can get. At minimum, no wrong information
the owner knows is in the database should surface in play.** The
unreachable remainder (content never in the catalog, live TV) is fine as
long as it is measured and explained.

### §17.1 Corrections

- **C0 — increment 1 (`c582798`) breaks history decoding (SHIPPING BUG,
  never deployed).** `HistoryRow.Year` was a plain `int`, but **1,974 of 7,766**
  live rows send `"year": ""` (1,971 episodes, 3 movies). `encoding/json`
  rejects a string for an `int` field, so *every* `get_history` page would
  fail and the whole watch sync would error. Tests passed only because the
  fixtures used numeric years. Fix: parse year with the same tolerance as
  `FlexKey`, and pin it with an `"year": ""` fixture. Lesson: fixtures must
  mirror the live shapes (`""` for absent numbers), not idealized ones.
- **C1 — §15.5: the 2,550-row gap is history grouping, not a filter.**
  `get_history&grouping=0` → `recordsFiltered 10319 = recordsTotal 10318`.
  The default `grouping=1` gives 7,766. Tautulli folds resumed or partial
  sessions of the same play into one row, so **no watches are missing**. Also,
  `filter_duration` ("26 mins") is the summed watch time of the returned
  rows, not query time. §6.1/F5 is fully closed: grouped rows are the right
  input, since the facts are distinct (user, movie/season) pairs.
- **C2 — §15.2: "orphaned" mostly means re-keyed, not deleted.** 35 show
  titles appear under more than one `grandparent_rating_key` (one show has
  three), which is Plex re-adding content under new keys. The fix is
  unchanged, and the re-keying gives a validation set: for the **8**
  title-recoverable shows that also have a live mapped key, the title match
  and the live key agree **8/8**.
- **C3 — §15.6 omitted live TV.** 74 unmapped keys are live-TV episodes
  (`live=1`) with **no** show or season key. The current code treats an
  episode with `grandparent_rating_key=""` as a **movie** (fact key =
  episode rating key), which is a latent wrong-type path. None of the 74 map
  today. The 463 unmapped keys split as 134 movie + 255 show + 74 live-TV.
- **C4 — §16.1 D would write wrong facts.** "After `mapKey` returns 0,
  title-match" also fires when metadata **succeeded** but resolved to a
  TMDB id absent from the catalog. Two live keys show the danger: a 2002
  show and a 1987 show each share a title with a *different* catalog show
  (a 2016 reboot and a 2026 show). Plex metadata gives the right TMDB id;
  a title match would attach those watches to the other show. **Title
  fallback is only valid when metadata is unavailable.**
- **C5 — §1/§15.6: the Avicii and FNAF data is correct.** Tautulli shows
  the owner watched *Avicii – I'm Tim (2024)* (key mapped, fact present,
  count 1) and *Avicii: True Stories (2017)* (not in the catalog). *Avicii –
  My Last Show* has **no** plays, so its 0 is correct. *Five Nights at
  Freddy's* is mapped with a fact present. The look-alike titles made the
  matchup read as wrong. No fix needed.
- **C6 — §16's header date reads 2026-12-24; the approval was 2026-12-23.**

### §17.2 Revised plan (supersedes §16.1 D–F where they differ)

**Increment 1b (fix C0):** `tautulli.FlexInt` for `year`, also used for
`parent_media_index`. Add `ParentMediaIndex` and `OriginallyAvailableAt`
to `HistoryRow`. The test decodes `""`, a number, and a numeric string.

**Increment 2 (key recovery):**
- **Eligibility (C4):** title fallback runs only when `mapKey` returned
  `neg_cached` or `api_error`, meaning metadata is unavailable. Never after
  `no_tmdb` or `media_unknown`: there metadata answered, and its answer wins.
- **Error path:** `RunOnce` currently `continue`s on a `mapKey` error before
  any fallback. That is the first sync after a key's 24h failure entry
  expires, which is exactly when an orphan is retried. The fallback must run
  there too.
- **TV year guard:** TV titles carry no show year, so a unique title can
  still be a different same-named show outside the catalog. Accept a TV
  match only when the earliest episode air year for that key (`year`, else
  `originally_available_at`) is **≥** the catalog show's `year`. If either
  year is unknown, **reject**: no evidence, no guess. Live evaluation: of 65
  TV matches, 61 pass, 1 fails (a 2023 episode vs a 2024 premiere, to
  review), 1 has no year.
- **Movies:** exact trim-only title + year when the row has a year (3 rows
  don't; title alone, still exactly-one).
- **Episodes with no show key (C3):** never aggregated or written. They are
  counted as `SkipNoShowKey` (distinct keys) and excluded from
  `DistinctKeys`. This is live TV in practice; zero of them map today.
- **On success:** upsert `plex_key_map`, `clearKeyFailure`, `TitleMatched++`.
  A unique title rejected by the guard → `TitleRejected++`.

**Increment 3 (seasons + accounting):**
- Season fallback when `mapSeason` yields 0: `parseSeasonTitle(parent_title)`,
  cross-checked against `parent_media_index` (`Season N` ↔ N, `Specials` ↔ 0).
  On disagreement, skip. Live: they agree on all 6,931 non-live episode rows.
- Skip `mapSeason` for seasons whose show did not resolve. That saves daily
  failing lookups for ~190 uncataloged shows.
- Log `titleMatched`, `titleRejected`, `skipNoShowKey` on "watch sync complete".

**Validation before redeploy:** run the new build against a **copy** of
the live db, with the Tautulli/Seerr GETs read-only and writes landing only in
the copy. Compare facts before and after for the §2 titles and the overall
coverage. Expected: about 113 more mapped keys. The residual is ~274 keys for
content never in the catalog, plus 74 live-TV keys.

### §17.3 Deferred (not cut) pending what the work shows
F2 (non-destructive prune), F3 (negative-cache rework), F6 (explicit
backfill: the first sync after redeploy rewrites all facts anyway), and
merging increments 2+3. Revisit after increment 3's live-copy validation.

### §17.4 Implementation log
- 2026-12-23 — §17 written; spec scrubbed of real usernames and local
  screenshot paths (repo rule AGENTS.md §3). Earlier commits on this
  unpushed branch still contain them in history.
- 2026-12-23 — **increment 1b** `c0d3ef3`: `FlexInt` for `year` /
  `parent_media_index`, plus `originally_available_at`. The test proves the old
  `int` field fails with the exact live error.
- 2026-12-23 — **increment 2** `0308d2d`: title recovery wired into PHASE A
  with the §17.2 guards (metadata-unavailable only, error path included, TV
  year guard, no-show-key episodes skipped). `matchMediaByTitle` now also
  returns the catalog year and refuses empty titles.
- 2026-12-23 — **increment 3** `eb8945c`: season from history
  (`parent_title` ⇄ `parent_media_index` must agree); no season lookups for
  unresolved shows.
- 2026-12-23 — **live-copy validation** (read-only snapshot of the db,
  one sync against the copy, Tautulli GETs only; the running instance and its
  volume untouched). Took ~5s.
  ```
  before: keysMapped 385/848  facts 835   media with watchers 380
  after:  keysMapped 495/774  facts 1048  media with watchers 476
          titleMatched 110  titleRejected 3  skipNoShowKey 74
          skipNegCached 214  skipMediaUnknown 58  skipNoTMDB 7
  ```
  - **The reported titles are fixed:** The Running Man 0 → 2 watchers, Junk or
    Jackpot? 0 → 1 (season 1, 6 episodes). Avicii/FNAF unchanged (already
    correct, §17.1 C5).
  - **0 existing facts lost**: every before-fact is present after.
  - **In-scope fact coverage is 100%:** all 1,048 (active user, movie/season)
    pairs whose key resolves were written. The 552 unwritten pairs all belong
    to unresolved keys. `DistinctKeys` dropped 848 → 774 because live TV is
    now counted separately.
  - **Unresolved remainder (279 keys):** 214 metadata-dead keys with no unique
    catalog title (uncataloged content), 58 media-unknown + 7 no-tmdb
    (metadata answered; content not in the catalog), and the 3 guard
    rejections. Two metadata-answered keys share a title with a different
    catalog show and correctly stayed out (C4).
  - **The 3 guard rejections:** one show whose episodes predate the catalog
    premiere by a year (2023 vs 2024), one with no episode year, and one whose
    catalog row has no year. Owner call whether to relax the guard for
    "unknown year" (see §17.5).
  - 12 of the 110 recovered keys are re-keys of media that already had a
    mapped key, which confirms C2.

### §17.5 Open items surfaced by validation
- **Episode counts across re-keyed seasons take the MAX, not the union.**
  When a show is re-keyed mid-season, the two keys produce two fact aggregates
  for the same (user, media, season), and the upsert keeps
  `MAX(episodes)`. Watcher counts are unaffected (they are DISTINCT users);
  only the per-fact `episodes` number can be low. Pre-existing behavior, now
  reachable more often. Fix candidate: aggregate per (user, media, season)
  after resolution, not per season key. Deferred pending owner call.
- **Guard rejections with unknown years** (2 of 3): accept on title alone, or
  keep refusing? Current: refuse (never-guess).
- Redeploy of the running instance needs owner go-ahead. After it, the first
  sync applies the same changes the copy showed; no separate backfill.

### §17.6 Owner decisions on §17.5 (2026-12-23)
- **Unknown-year TV matches: accept.** A unique TV title is accepted when
  either the episode year or the catalog year is unknown. The guard still
  rejects when both are known and the episodes predate the premiere (the
  2023-vs-2024 case stays rejected). The owner recognizes the two affected
  titles. **Accepted downside:** with no year there is no check against a
  same-named show outside the catalog, so a future mismatch would be silent.
  Mitigation: each such acceptance logs at **Info** ("orphan title match
  accepted without year check", with key and media id), and the match is
  cached in `plex_key_map`, so a wrong one can be found and deleted.
  Expected effect on the live copy: titleMatched 110 → 112, titleRejected 3 → 1.
- **Episode MAX-vs-union across re-keyed seasons:** acknowledged, stays deferred.
- Analysis data (history dump, db copies) deleted from the scratchpad.
- **Redeploy approved** for the local dev container to playtest.
- 2026-12-23 — **redeployed** the local dev container at `3e1c82e` (owner
  approved). First sync: `keysMapped 497/774 titleMatched 112 titleRejected 1
  skipNoShowKey 74 facts 1051`, 0 WARN lines. Both unknown-year acceptances
  logged at Info as designed. The reported titles read correctly on the
  live volume (The Running Man 2, Junk or Jackpot? 1). Playtest pending.
