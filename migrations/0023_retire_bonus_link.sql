-- Retire the nested-bonus link (spec 20261214-uniform-question-types U9):
-- bonus-origin grains are ordinary questions now; nothing points a question
-- at another question anymore.
-- The index built for the nested-bonus lookup goes first: SQLite refuses
-- to drop a column an index still references.
DROP INDEX IF EXISTS rounds_bonus;

ALTER TABLE questions DROP COLUMN bonus_of;
