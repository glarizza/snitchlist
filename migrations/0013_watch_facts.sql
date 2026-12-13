-- Watch game phase 1 (ai-specs/20261212-watch-facts-foundation-plan.md).
--
-- user_watched stores the MINIMUM fact that answers the game:
-- (user, season/movie) -> watched. No watch events, no per-episode rows,
-- no per-user view counts — "a stolen DB yields game answers, not a diary".
-- ≥1 episode watched = watched the season; season 0 is the movie sentinel
-- (NULL cannot live in the primary key).
CREATE TABLE user_watched (
  user_id          INTEGER NOT NULL REFERENCES users(id),
  media_id         INTEGER NOT NULL REFERENCES media(id),
  season           INTEGER NOT NULL DEFAULT 0,
  watched          INTEGER NOT NULL DEFAULT 1,
  episodes         INTEGER,
  first_watched_at TEXT,
  last_watched_at  TEXT,
  synced_at        TEXT NOT NULL,
  PRIMARY KEY (user_id, media_id, season)
);

-- Cache of season rating key -> season number. Tautulli season metadata
-- titles read "Season N"; same cache pattern as plex_key_map. The show is
-- resolved separately via the grandparent (show) key + plex_key_map.
CREATE TABLE season_key_map (
  plex_key   INTEGER PRIMARY KEY,
  season     INTEGER NOT NULL,
  synced_at  TEXT NOT NULL
);

-- Challenge-mode machinery retired by the approved complete replacement
-- (ai-specs/20261212-snitchlist-watch-game.md): daily/popular/seasonal
-- sets are gone; the watch game replaces them.
--
-- rounds must be rebuilt FIRST: its set_id/set_idx columns carry FKs to
-- challenge_sets, and a dangling FK parent breaks every insert. The rebuild
-- is otherwise identical to 0011's schema (the question-engine rebuild of
-- rounds lands with watch-game plan 2).
CREATE TABLE rounds_new (
  id              INTEGER PRIMARY KEY,
  player_id       INTEGER NOT NULL REFERENCES users(id),
  media_id        INTEGER NOT NULL REFERENCES media(id),
  answer_user_id  INTEGER NOT NULL REFERENCES users(id),
  options         TEXT NOT NULL,
  mode            TEXT NOT NULL,
  daily_date      TEXT,
  hint_used       INTEGER NOT NULL DEFAULT 0,
  guessed_user_id INTEGER,
  correct         INTEGER,
  points          INTEGER,
  created_at      TEXT NOT NULL,
  answered_at     TEXT,
  attempts        INTEGER NOT NULL DEFAULT 0,
  wrong_guesses   TEXT,
  hint_fifty      INTEGER NOT NULL DEFAULT 0,
  hint_fingerprint INTEGER NOT NULL DEFAULT 0
);
INSERT INTO rounds_new (id, player_id, media_id, answer_user_id, options, mode,
  daily_date, hint_used, guessed_user_id, correct, points, created_at, answered_at,
  attempts, wrong_guesses, hint_fifty, hint_fingerprint)
SELECT id, player_id, media_id, answer_user_id, options, mode,
  daily_date, hint_used, guessed_user_id, correct, points, created_at, answered_at,
  attempts, wrong_guesses, hint_fifty, hint_fingerprint
FROM rounds;
DROP TABLE rounds;
ALTER TABLE rounds_new RENAME TO rounds;
CREATE INDEX rounds_player ON rounds(player_id, created_at);
CREATE INDEX rounds_answer ON rounds(answer_user_id);
CREATE UNIQUE INDEX rounds_daily_once ON rounds(player_id, daily_date, media_id) WHERE mode = 'daily';

DROP TABLE IF EXISTS challenge_progress;
DROP TABLE IF EXISTS challenge_set_items;
DROP TABLE IF EXISTS challenge_sets;

-- user_watch_stats was written by watchsync but read by nothing (the
-- §18.4-B/C surfaces never landed). Vestigial; drop.
DROP TABLE IF EXISTS user_watch_stats;