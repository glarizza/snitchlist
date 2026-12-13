-- M6 (D19/D20): user identity & access.
-- display_name_override: admin-curated real name shown everywhere in place
-- of the ingested display_name. Never touched by re-syncs.
ALTER TABLE users ADD COLUMN display_name_override TEXT;
-- is_game_admin: game-level admin delegation. Effective admin = Seerr admin
-- bit OR ADMIN_SEERR_IDS OR this flag.
ALTER TABLE users ADD COLUMN is_game_admin INTEGER NOT NULL DEFAULT 0;
-- access_approved: gate for optional REQUIRE_ADMIN_APPROVAL mode. Existing
-- users are approved (DEFAULT 1); the sync marks NEW users 0 so an admin can
-- park them until approved when the mode is on.
ALTER TABLE users ADD COLUMN access_approved INTEGER NOT NULL DEFAULT 1;
ALTER TABLE users ADD COLUMN access_approved_at TEXT;