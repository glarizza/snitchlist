-- fk:off
-- 0020_bonus_other_requested.sql
-- Adds 'bonus_other_requested' (the request-grain bonus: "what else has
-- this person requested?") to the question_type CHECK constraint, per spec
-- ai-specs/20261214-request-weighting-and-bonus-ladder.md. SQLite cannot
-- ALTER a CHECK, so the table is rebuilt on the same 12-step procedure
-- 0018/0019 used: new table with the widened constraint, byte-copy of
-- every row, drop, rename, indexes re-created under their existing
-- (internal) names. Data is untouched.

CREATE TABLE questions_new (
  id              INTEGER PRIMARY KEY,
  player_id       INTEGER NOT NULL REFERENCES users(id),
  question_type   TEXT NOT NULL CHECK (question_type IN
                    ('who_watched','who_didnt_watch','which_watched','who_requested',
                     'bonus_requested','bonus_other_watcher','bonus_other_title',
                     'bonus_other_requested')),
  media_id        INTEGER REFERENCES media(id),  -- NULL for which_watched
  user_id         INTEGER REFERENCES users(id),  -- which_watched: featured player
  options         TEXT NOT NULL,                 -- JSON array of ids (players or media)
  answer_ids      TEXT NOT NULL,                 -- JSON array: any listed id scores
  bonus_of        INTEGER REFERENCES "questions"(id), -- set on bonus rows
  hint_used       INTEGER NOT NULL DEFAULT 0,
  hint_fifty      INTEGER NOT NULL DEFAULT 0,
  hint_fingerprint INTEGER NOT NULL DEFAULT 0,
  attempts        INTEGER NOT NULL DEFAULT 0,
  wrong_guesses   TEXT,                          -- JSON array of ruled-out ids
  guessed_id      INTEGER,                       -- scoring guess
  correct         INTEGER,
  points          INTEGER,
  created_at      TEXT NOT NULL,
  answered_at     TEXT,
  round_id        INTEGER REFERENCES "rounds"(id)
);

INSERT INTO questions_new (
  id, player_id, question_type, media_id, user_id, options, answer_ids,
  bonus_of, hint_used, hint_fifty, hint_fingerprint, attempts, wrong_guesses,
  guessed_id, correct, points, created_at, answered_at, round_id)
SELECT
  id, player_id, question_type, media_id, user_id, options, answer_ids,
  bonus_of, hint_used, hint_fifty, hint_fingerprint, attempts, wrong_guesses,
  guessed_id, correct, points, created_at, answered_at, round_id
FROM questions;

DROP TABLE questions;
ALTER TABLE questions_new RENAME TO questions;

CREATE INDEX rounds_player ON questions(player_id, created_at);
CREATE INDEX rounds_type ON questions(player_id, question_type);
CREATE INDEX rounds_bonus ON questions(bonus_of);
CREATE INDEX rounds_match ON questions(round_id);