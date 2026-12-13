-- M5 stage 1: seasonal modes need to know WHEN a title was first and last
-- watched. Min/max watched timestamps are aggregates — no per-user events
-- stored (design doc §5.3 privacy posture preserved).
ALTER TABLE watch_stats ADD COLUMN first_watched_at TEXT;