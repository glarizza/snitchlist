CREATE TABLE hidden_media (
  media_id    INTEGER NOT NULL REFERENCES media(id),
  hidden_by   INTEGER NOT NULL REFERENCES users(id),
  scope       TEXT NOT NULL CHECK (scope IN ('admin','requester')),
  created_at  TEXT NOT NULL,
  PRIMARY KEY (media_id, hidden_by)
);

CREATE TABLE rounds (
  id              INTEGER PRIMARY KEY,
  player_id       INTEGER NOT NULL REFERENCES users(id),
  media_id        INTEGER NOT NULL REFERENCES media(id),
  answer_user_id  INTEGER NOT NULL REFERENCES users(id),
  options         TEXT NOT NULL,                        -- JSON array of user ids, display order
  mode            TEXT NOT NULL CHECK (mode IN ('classic','daily')),
  daily_date      TEXT,
  hint_used       INTEGER NOT NULL DEFAULT 0,
  guessed_user_id INTEGER,
  correct         INTEGER,
  points          INTEGER,
  created_at      TEXT NOT NULL,
  answered_at     TEXT
);
CREATE INDEX rounds_player ON rounds(player_id, created_at);
CREATE INDEX rounds_answer ON rounds(answer_user_id);
CREATE UNIQUE INDEX rounds_daily_once ON rounds(player_id, daily_date, media_id) WHERE mode = 'daily';

-- Eligibility (design doc §6.2). The ONLY pool rounds are drawn from.
-- An item is eligible when:
--  - it has at least one non-deleted, non-declined request;
--  - none of its requesters is opted out or deleted (D11);
--  - it is not hidden by anyone (hidden_media);
--  - its earliest requester is a known, active user;
--  - metadata (title) has been fetched, so a round can be displayed.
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