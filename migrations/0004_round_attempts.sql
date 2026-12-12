-- Playtest decisions (2026-12-11):
-- 1. Up to GUESSES_PER_ROUND (default 3) guesses per round; the answer is
--    revealed only on a correct guess or when attempts are exhausted.
-- 2. Two hint types, independently usable (both allowed in one round):
--      fifty       — strip options to ~half;  HIGH value, big discount
--      fingerprint — show another title by the answer user; LOW value,
--                    small discount (may confuse more than help)
--    Scoring discount = (1 − 2/N) for fifty, half that for fingerprint,
--    stacked and capped at 75% (both hints ≈ 25% of base points).
ALTER TABLE rounds ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rounds ADD COLUMN wrong_guesses TEXT;    -- JSON array of ruled-out user ids
ALTER TABLE rounds ADD COLUMN hint_fifty INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rounds ADD COLUMN hint_fingerprint INTEGER NOT NULL DEFAULT 0;