-- The 50/50 hint's eliminated option ids are persisted here so every later
-- server re-render of the question shows the same options the player sees
-- (playtest 2026-12-14: the elimination "came back"). The options column
-- keeps the original set, which the scoring denominator depends on.
ALTER TABLE questions ADD COLUMN hint_dropped TEXT;
