-- Watch question engine (ai-specs/20261212-watch-engine-plan.md, plan 2).
--
-- rounds rebuilt around the question engine: question_type, an options JSON
-- of player OR media ids, and an answer_ids JSON SET ("any listed id scores").
-- Old rounds are DROPPED, not migrated (approved Q3 — scores restart at
-- 0.3.0; request-era rounds would not be valid watch questions anyway).
CREATE TABLE rounds_new (
  id              INTEGER PRIMARY KEY,
  player_id       INTEGER NOT NULL REFERENCES users(id),
  question_type   TEXT NOT NULL CHECK (question_type IN
                    ('who_watched','who_didnt_watch','which_watched',
                     'bonus_requested','bonus_other_watcher','bonus_other_title')),
  media_id        INTEGER REFERENCES media(id),  -- NULL for which_watched
  user_id         INTEGER REFERENCES users(id),  -- which_watched: featured player
  options         TEXT NOT NULL,                 -- JSON array of ids (players or media)
  answer_ids      TEXT NOT NULL,                 -- JSON array: any listed id scores
  bonus_of        INTEGER REFERENCES rounds(id), -- set on bonus rows
  hint_used       INTEGER NOT NULL DEFAULT 0,
  hint_fifty      INTEGER NOT NULL DEFAULT 0,
  hint_fingerprint INTEGER NOT NULL DEFAULT 0,
  attempts        INTEGER NOT NULL DEFAULT 0,
  wrong_guesses   TEXT,                          -- JSON array of ruled-out ids
  guessed_id      INTEGER,                       -- scoring guess
  correct         INTEGER,
  points          INTEGER,
  created_at      TEXT NOT NULL,
  answered_at     TEXT
);
DROP TABLE rounds;
ALTER TABLE rounds_new RENAME TO rounds;

CREATE INDEX rounds_player ON rounds(player_id, created_at);
CREATE INDEX rounds_type ON rounds(player_id, question_type);
CREATE INDEX rounds_bonus ON rounds(bonus_of);