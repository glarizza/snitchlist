-- M5: challenge modes. A challenge set is an ordered list of media items.
-- owner_id IS NULL marks a SHARED set (daily challenge, popular, seasonal —
-- everyone gets the same items so scores compare). Classic sets are
-- per-player (owner_id set).
CREATE TABLE challenge_sets (
  id           INTEGER PRIMARY KEY,
  owner_id     INTEGER REFERENCES users(id),
  mode         TEXT NOT NULL,  -- daily|popular_movie|popular_tv|popular_all|seasonal
  seed_key     TEXT NOT NULL,  -- 'daily:2026-12-12', 'popular_all:alltime', 'Winter 2026'
  window_start TEXT,           -- seasonal only
  window_end   TEXT,
  created_at   TEXT NOT NULL
);
-- Shared sets are unique per (mode, seed_key); ownerless rows need the
-- COALESCE trick because SQLite treats NULLs as distinct in UNIQUE.
CREATE UNIQUE INDEX uniq_set_shared ON challenge_sets(mode, seed_key)
  WHERE owner_id IS NULL;
CREATE UNIQUE INDEX uniq_set_owned ON challenge_sets(owner_id, mode, seed_key)
  WHERE owner_id IS NOT NULL;

CREATE TABLE challenge_set_items (
  set_id   INTEGER NOT NULL REFERENCES challenge_sets(id),
  idx      INTEGER NOT NULL,
  media_id INTEGER NOT NULL REFERENCES media(id),
  PRIMARY KEY (set_id, idx)
);

CREATE TABLE challenge_progress (
  set_id    INTEGER NOT NULL REFERENCES challenge_sets(id),
  player_id INTEGER NOT NULL REFERENCES users(id),
  next_idx  INTEGER NOT NULL DEFAULT 0,
  completed INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (set_id, player_id)
);

-- Rebuild rounds without the mode CHECK ('classic','daily' only) so new
-- modes can be stored. SQLite can't alter a CHECK constraint in place.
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
  hint_fingerprint INTEGER NOT NULL DEFAULT 0,
  set_id          INTEGER REFERENCES challenge_sets(id),
  set_idx         INTEGER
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
CREATE INDEX rounds_set ON rounds(set_id, player_id);