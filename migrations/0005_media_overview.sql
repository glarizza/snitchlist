-- Playtest feedback (2026-12-11): "some of these movies I've never heard of"
-- → store the TMDB synopsis so the About button can show it.
ALTER TABLE media ADD COLUMN overview TEXT;