-- 0026_media_meta_failures.sql
-- The sync retries metadata for every title-less media row on every cycle
-- and warns each time. When the TMDB id behind a row does not exist (a bad
-- upstream match that leaked through Seerr), that row warns forever and
-- drowns out real failures. Track consecutive fetch failures per TMDB id
-- so the sync can go quiet on ids that can never resolve, probing once a
-- week in case the id becomes resolvable upstream.
--
-- Seed: title-less, never-synced rows are exactly the ghosts this exists
-- for — verified against TMDB as nonexistent ids. Capping them here means
-- deploying this migration silences their warnings immediately instead of
-- after three more failed cycles.
CREATE TABLE media_meta_failures (
  tmdb_id         INTEGER NOT NULL,
  media_type      TEXT NOT NULL,
  failures        INTEGER NOT NULL DEFAULT 0,
  last_failure_at TEXT,
  PRIMARY KEY (tmdb_id, media_type)
);

INSERT INTO media_meta_failures (tmdb_id, media_type, failures, last_failure_at)
SELECT tmdb_id, media_type, 99, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
  FROM media
 WHERE title IS NULL
   AND (meta_synced_at IS NULL OR meta_synced_at = '');