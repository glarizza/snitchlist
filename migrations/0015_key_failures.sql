-- Negative cache for Plex keys whose metadata lookup FAILED (the live
-- Tracearr permanently 400s ~475 orphaned history keys; re-fetching them
-- every sync wasted ~95s of throttled requests). Failed keys are skipped
-- for KEY_FAILURE_TTL (24h), then retried once — transient failures
-- recover, permanent ones cost one call a day. "Lookup succeeded but the
-- media is unknown to us" is NOT cached here (a later Seerr sync may add
-- the media; existing behavior, pinned by tests).
CREATE TABLE key_failures (
  plex_key  INTEGER PRIMARY KEY,
  failed_at TEXT NOT NULL
);