CREATE TABLE sessions (
  token_hash  TEXT PRIMARY KEY,                         -- sha256 of cookie value
  user_id     INTEGER NOT NULL REFERENCES users(id),
  csrf_token  TEXT NOT NULL,
  created_at  TEXT NOT NULL,
  expires_at  TEXT NOT NULL
);
CREATE INDEX sessions_user ON sessions(user_id);