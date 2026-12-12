-- Watch data (design doc §18.2): AGGREGATE-ONLY. No per-user rows, ever.
-- distinct_viewers is a count computed in memory during sync; the Plex user
-- ids it is computed from are never persisted.
CREATE TABLE watch_stats (
  media_id        INTEGER PRIMARY KEY REFERENCES media(id),
  views           INTEGER NOT NULL DEFAULT 0,
  distinct_viewers INTEGER NOT NULL DEFAULT 0,
  last_watched_at TEXT,
  synced_at       TEXT NOT NULL
);

-- Cache of Plex rating key → media row so history mapping only calls
-- Tautulli metadata for keys we haven't seen before.
CREATE TABLE plex_key_map (
  plex_key   INTEGER PRIMARY KEY,
  media_id   INTEGER NOT NULL REFERENCES media(id),
  media_type TEXT NOT NULL,
  synced_at  TEXT NOT NULL
);