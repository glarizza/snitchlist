PRAGMA journal_mode = WAL;

CREATE TABLE users (
  id                     INTEGER PRIMARY KEY,          -- Seerr user id
  plex_id                INTEGER UNIQUE,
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
  synced_at              TEXT NOT NULL
);

CREATE TABLE media (
  id            INTEGER PRIMARY KEY,
  tmdb_id       INTEGER NOT NULL,
  media_type    TEXT NOT NULL CHECK (media_type IN ('movie','tv')),
  title         TEXT,
  year          INTEGER,
  poster_path   TEXT,
  genres        TEXT,                                  -- JSON array of names
  meta_synced_at TEXT,
  UNIQUE (tmdb_id, media_type)
);

CREATE TABLE requests (
  id            INTEGER PRIMARY KEY,                    -- Seerr request id
  media_id      INTEGER NOT NULL REFERENCES media(id),
  requested_by  INTEGER NOT NULL REFERENCES users(id),
  status        INTEGER NOT NULL,
  is_4k         INTEGER NOT NULL DEFAULT 0,
  created_at    TEXT NOT NULL,
  deleted       INTEGER NOT NULL DEFAULT 0,
  synced_at     TEXT NOT NULL
);
CREATE INDEX requests_media ON requests(media_id);
CREATE INDEX requests_user  ON requests(requested_by);

CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);