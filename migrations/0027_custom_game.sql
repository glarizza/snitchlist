-- 0027_custom_game.sql
-- Custom Game (spec 20261218-custom-game, CG8): tag each match with its mode
-- and, for Custom Games, persist the chosen question types and round length
-- so a match resumes with its own rules across sessions (StartRound reopens
-- the latest match, which can outlive a browser session). Plain additive
-- ALTERs — no table rebuild, so no "-- fk:off" marker is needed.
-- Existing rounds are backfilled mode='classic' with NULL config (SQLite
-- fills existing rows with the ADD COLUMN default): history stays honest.
ALTER TABLE rounds ADD COLUMN mode TEXT NOT NULL DEFAULT 'classic';
ALTER TABLE rounds ADD COLUMN custom_types TEXT;    -- JSON array of type slugs; NULL for classic
ALTER TABLE rounds ADD COLUMN round_length INTEGER; -- per-match question count; NULL for classic