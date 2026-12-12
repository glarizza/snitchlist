-- Playtest (2026-12-11): "can we also collect actor and director names"
-- JSON: {"cast":["A","B",...],"director":"D"} for movies,
--       {"cast":[...],"creators":["X",...]} for TV. Empty when unknown.
ALTER TABLE media ADD COLUMN credits TEXT;