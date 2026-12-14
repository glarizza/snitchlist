-- 0017_round_rename.sql
-- Vocabulary alignment (owner decision, pre-1.0): the five-question unit is
-- a ROUND externally and internally; the rows that used to be called rounds
-- (single questions) become QUESTIONS. Renames keep all data:
--   rounds  -> questions   (question rows, incl. bonus rows)
--   matches -> rounds      (the five-question unit)
--   questions.match_id -> questions.round_id
-- SQLite rewrites FK references in dependent tables during RENAME, so
-- questions.bonus_of -> questions(id) and questions.round_id -> rounds(id)
-- stay consistent. Index names are internal and intentionally unchanged.

ALTER TABLE rounds RENAME TO questions;
ALTER TABLE matches RENAME TO rounds;
ALTER TABLE questions RENAME COLUMN match_id TO round_id;