-- 0016_match_recap.sql — matches (fixed question counts) and the end-of-match
-- recap. A match gives the infinite question scroll a beginning and an end;
-- the recap screen turns the sitting into reviewable progress (v0.6.0 spec:
-- ai-specs/20261212-match-recap-plan.md).
--
-- Pre-existing rounds keep match_id = NULL: they stay in all-time analytics
-- but never count toward (or belong to) a match.

CREATE TABLE matches (
  id         INTEGER PRIMARY KEY,
  player_id  INTEGER NOT NULL REFERENCES users(id),
  started_at TEXT NOT NULL,
  ended_at   TEXT
);
CREATE INDEX matches_player ON matches(player_id, started_at);

ALTER TABLE rounds ADD COLUMN match_id INTEGER REFERENCES matches(id);
CREATE INDEX rounds_match ON rounds(match_id);