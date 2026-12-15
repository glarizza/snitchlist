-- fk:off
-- 0024_consolidate_question_types.sql
-- Consolidation (spec 20261214-question-type-consolidation): the three
-- absorbed slugs fold onto their shape-identical survivors, the count type
-- takes its literal name, and the retired bonus_requested folds onto the
-- type that kept its shape. The question_type CHECK constraint cannot be
-- edited in place, so this is the same 12-step rebuild shape as 0019-0022,
-- carrying every current column forward (bonus_of went away in 0023).
CREATE TABLE questions_new (
  id              INTEGER PRIMARY KEY,
  player_id       INTEGER NOT NULL REFERENCES users(id),
  question_type   TEXT NOT NULL CHECK (question_type IN
                    ('who_watched','who_didnt_watch','which_watched','who_requested',
                     'head_to_head','watch_count','what_requested')),
  media_id        INTEGER REFERENCES media(id),  -- NULL for which_watched
  user_id         INTEGER REFERENCES users(id),  -- which_watched: featured player
  options         TEXT NOT NULL,                 -- JSON array of ids (players or media)
  answer_ids      TEXT NOT NULL,                 -- JSON array: any listed id scores
  hint_used       INTEGER NOT NULL DEFAULT 0,
  hint_fifty      INTEGER NOT NULL DEFAULT 0,
  hint_fingerprint INTEGER NOT NULL DEFAULT 0,
  hint_dropped     TEXT,                          -- 50/50 elimination (0021)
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
  hint_used, hint_fifty, hint_fingerprint, hint_dropped, attempts,
  wrong_guesses, guessed_id, correct, points, created_at, answered_at, round_id)
SELECT
  id, player_id,
  CASE question_type
    WHEN 'bonus_other_watcher'  THEN 'who_watched'
    WHEN 'bonus_other_title'    THEN 'which_watched'
    WHEN 'bonus_other_requested' THEN 'what_requested'
    WHEN 'bonus_count'          THEN 'watch_count'
    WHEN 'bonus_requested'      THEN 'who_requested'
    ELSE question_type
  END,
  media_id, user_id, options, answer_ids,
  hint_used, hint_fifty, hint_fingerprint, hint_dropped, attempts,
  wrong_guesses, guessed_id, correct, points, created_at, answered_at, round_id
FROM questions;

DROP TABLE questions;
ALTER TABLE questions_new RENAME TO questions;

CREATE INDEX rounds_player ON questions(player_id, created_at);
CREATE INDEX rounds_type ON questions(player_id, question_type);
CREATE INDEX rounds_match ON questions(round_id);