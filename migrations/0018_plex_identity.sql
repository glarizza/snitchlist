-- fk:off
-- 0018_plex_identity.sql
-- Plex-anchored identity (spec ai-specs/20261214-source-flexibility-plex-
-- identity-and-backup.md, WS1). users.id becomes a local AUTOINCREMENT
-- primary key — SQLite rowid alias; AUTOINCREMENT because identity ids must
-- never be recycled. Legacy Seerr ids are preserved as BOTH the new local
-- ids and the new seerr_id column, so requests.requested_by and every
-- other FK to users needs no rewrite: this is copy-and-rename, the
-- lowest-risk shape. The fk:off marker puts the rebuild on SQLite's
-- documented 12-step procedure; the runner verifies integrity after.

CREATE TABLE users_new (
  id                     INTEGER PRIMARY KEY AUTOINCREMENT,
  plex_id                INTEGER UNIQUE,
  plex_username          TEXT,
  seerr_id               INTEGER,
  display_name           TEXT NOT NULL,
  avatar_url             TEXT,
  email                  TEXT,
  is_admin               INTEGER NOT NULL DEFAULT 0,
  request_count          INTEGER NOT NULL DEFAULT 0,
  opted_out              INTEGER NOT NULL DEFAULT 0,
  opted_out_at           TEXT,
  hide_from_leaderboards INTEGER NOT NULL DEFAULT 0,
  notice_ack_at          TEXT,
  deleted                INTEGER NOT NULL DEFAULT 0,
  first_login_at         TEXT,
  last_login_at          TEXT,
  synced_at              TEXT NOT NULL,
  display_name_override  TEXT,
  is_game_admin          INTEGER NOT NULL DEFAULT 0,
  access_approved        INTEGER NOT NULL DEFAULT 1,
  access_approved_at     TEXT
);

INSERT INTO users_new (
  id, plex_id, seerr_id, display_name, avatar_url, email, is_admin,
  request_count, opted_out, opted_out_at, hide_from_leaderboards,
  notice_ack_at, deleted, first_login_at, last_login_at, synced_at,
  display_name_override, is_game_admin, access_approved, access_approved_at)
SELECT
  id, plex_id, id, display_name, avatar_url, email, is_admin,
  request_count, opted_out, opted_out_at, hide_from_leaderboards,
  notice_ack_at, deleted, first_login_at, last_login_at, synced_at,
  display_name_override, is_game_admin, access_approved, access_approved_at
FROM users;

-- The one view over users (eligible_media, from 0003) must go before the
-- table does and come back after the rename, or the rebuild trips over the
-- dangling definition. Definition is byte-identical to 0003.
DROP VIEW IF EXISTS eligible_media;

DROP TABLE users;
ALTER TABLE users_new RENAME TO users;

-- Seed the AUTOINCREMENT sequence above every preserved id.
INSERT OR REPLACE INTO sqlite_sequence (name, seq)
  SELECT 'users', COALESCE((SELECT MAX(id) FROM users), 0);

CREATE VIEW eligible_media AS
WITH ranked AS (
  SELECT q.id, q.media_id, q.requested_by, q.created_at,
         ROW_NUMBER() OVER (PARTITION BY q.media_id ORDER BY q.created_at, q.id) AS rn
  FROM requests q
  WHERE q.deleted = 0 AND q.status <> 3
),
first_req AS (SELECT * FROM ranked WHERE rn = 1)
SELECT f.id AS first_request_id,
       f.media_id,
       f.requested_by AS answer_user_id,
       f.created_at AS first_requested_at,
       m.tmdb_id, m.media_type, m.title, m.year, m.poster_path
FROM first_req f
JOIN media m ON m.id = f.media_id
JOIN users au ON au.id = f.requested_by AND au.deleted = 0
WHERE m.title IS NOT NULL AND m.title <> ''
  AND NOT EXISTS (
    SELECT 1 FROM requests q2
    JOIN users u2 ON u2.id = q2.requested_by
    WHERE q2.media_id = f.media_id AND q2.deleted = 0
      AND (u2.opted_out = 1 OR u2.deleted = 1)
  )
  AND NOT EXISTS (
    SELECT 1 FROM hidden_media h WHERE h.media_id = f.media_id
  );