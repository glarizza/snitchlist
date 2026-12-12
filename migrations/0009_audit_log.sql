-- Privacy (design doc §7): every privacy action is recorded here.
CREATE TABLE audit_log (
  id         INTEGER PRIMARY KEY,
  actor_id   INTEGER,                -- NULL = system
  action     TEXT NOT NULL,          -- opt_out, opt_in, hide_media, unhide_media, export, delete_data, notice_ack, …
  target     TEXT,                   -- user id or media id as text
  detail     TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX audit_log_created ON audit_log(created_at);