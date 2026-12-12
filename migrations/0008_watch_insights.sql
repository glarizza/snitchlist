-- Watch-data insights (§18.4): item-level facts about the answer user and
-- per-user DERIVED aggregates. No raw watch logs, no per-user watch events.
ALTER TABLE watch_stats ADD COLUMN requester_watched INTEGER; -- NULL = unknown
ALTER TABLE watch_stats ADD COLUMN watchers_beyond_requester INTEGER NOT NULL DEFAULT 0;

CREATE TABLE user_watch_stats (
  user_id     INTEGER PRIMARY KEY REFERENCES users(id),
  requests_count INTEGER NOT NULL DEFAULT 0,  -- all synced (non-deleted) requests
  own_tracked INTEGER NOT NULL DEFAULT 0,     -- own (earliest) requests with watch data
  own_watched INTEGER NOT NULL DEFAULT 0,     -- …that the requester watched
  crowd_sum   INTEGER NOT NULL DEFAULT 0,     -- Σ distinct viewers across own tracked
  sole        INTEGER NOT NULL DEFAULT 0,     -- own requests only the requester watched
  trendsetter INTEGER NOT NULL DEFAULT 0,     -- own requests with ≥2 beyond watchers
  phantom     INTEGER NOT NULL DEFAULT 0,     -- titles watched but never requested
  synced_at   TEXT NOT NULL
);