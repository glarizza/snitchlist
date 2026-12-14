package privacy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Preference backup & restore (spec ai-specs/20261214-source-flexibility-
// plex-identity-and-backup.md WS3). The document carries only what an
// operator re-types by hand after a database wipe: preferred names,
// opt-outs, leaderboard hiding, game-admin flags, access approvals, and
// hidden-media rows. Gameplay history, watch facts, requests, sessions, and
// settings (plex_client_id must stay local) are deliberately excluded.
const (
	PrefKind    = "snitchlist-preferences"
	PrefVersion = 1
)

type PreferenceDocument struct {
	Kind       string       `json:"kind"`
	Version    int          `json:"version"`
	ExportedAt string       `json:"exported_at"`
	Users      []PrefUser   `json:"users"`
	Hidden     []PrefHidden `json:"hidden_media"`
}

type PrefUser struct {
	PlexID               *int64 `json:"plex_id,omitempty"`
	PlexUsername         string `json:"plex_username,omitempty"`
	DisplayNameOverride  string `json:"display_name_override,omitempty"`
	OptedOut             bool   `json:"opted_out"`
	HideFromLeaderboards bool   `json:"hide_from_leaderboards"`
	IsGameAdmin          bool   `json:"is_game_admin"`
	AccessApproved       bool   `json:"access_approved"`
}

type PrefHidden struct {
	UserPlexID *int64 `json:"user_plex_id,omitempty"`
	MediaID    int    `json:"media_id"`
	Scope      string `json:"scope"`
}

// ExportPreferences collects the preference document for every live user.
func (s *Service) ExportPreferences(ctx context.Context) (*PreferenceDocument, error) {
	doc := &PreferenceDocument{
		Kind:       PrefKind,
		Version:    PrefVersion,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT plex_id, COALESCE(plex_username, ''), COALESCE(display_name_override, ''),
		       opted_out, hide_from_leaderboards, is_game_admin, access_approved
		FROM users WHERE deleted = 0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			u                                    PrefUser
			plexID                               sql.NullInt64
			opted, hideLB, gameAdmin, approved  int
		)
		if err := rows.Scan(&plexID, &u.PlexUsername, &u.DisplayNameOverride,
			&opted, &hideLB, &gameAdmin, &approved); err != nil {
			return nil, err
		}
		if plexID.Valid {
			v := plexID.Int64
			u.PlexID = &v
		}
		u.OptedOut, u.HideFromLeaderboards = opted == 1, hideLB == 1
		u.IsGameAdmin, u.AccessApproved = gameAdmin == 1, approved == 1
		doc.Users = append(doc.Users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	hrows, err := s.DB.QueryContext(ctx, `
		SELECT u.plex_id, h.media_id, h.scope
		FROM hidden_media h JOIN users u ON u.id = h.hidden_by
		WHERE u.deleted = 0 ORDER BY h.media_id, h.hidden_by`)
	if err != nil {
		return nil, err
	}
	defer hrows.Close()
	for hrows.Next() {
		var (
			h      PrefHidden
			plexID sql.NullInt64
		)
		if err := hrows.Scan(&plexID, &h.MediaID, &h.Scope); err != nil {
			return nil, err
		}
		if plexID.Valid {
			v := plexID.Int64
			h.UserPlexID = &v
		}
		doc.Hidden = append(doc.Hidden, h)
	}
	if err := hrows.Err(); err != nil {
		return nil, err
	}
	return doc, nil
}

// ImportPreferences merges a preference document into the live database:
// only preference columns are touched, matched by plex_id first, then
// plex_username (case-insensitive), then exact display name. Ambiguous or
// unknown rows are skipped and counted; gameplay data is never modified.
func (s *Service) ImportPreferences(ctx context.Context, actorID int, doc *PreferenceDocument) (applied, skipped int, err error) {
	if doc == nil || doc.Kind != PrefKind {
		return 0, 0, errors.New("not a snitchlist preferences document")
	}
	if doc.Version != PrefVersion {
		return 0, 0, fmt.Errorf("unsupported preferences version %d", doc.Version)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	now := time.Now().UTC().Format(time.RFC3339)
	for _, u := range doc.Users {
		var matches []int64
		switch {
		case u.PlexID != nil:
			var id int64
			err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE plex_id = ?`, *u.PlexID).Scan(&id)
			if err == nil {
				matches = append(matches, id)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return applied, skipped, err
			}
		case u.PlexUsername != "":
			rows, qerr := tx.QueryContext(ctx,
				`SELECT id FROM users WHERE plex_username = ? COLLATE NOCASE`, u.PlexUsername)
			if qerr != nil {
				return applied, skipped, qerr
			}
			for rows.Next() {
				var id int64
				if serr := rows.Scan(&id); serr != nil {
					rows.Close()
					return applied, skipped, serr
				}
				matches = append(matches, id)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return applied, skipped, err
			}
		default:
			if strings.TrimSpace(u.DisplayNameOverride) == "" {
				skipped++
				continue
			}
			rows, qerr := tx.QueryContext(ctx,
				`SELECT id FROM users WHERE display_name = ? AND deleted = 0`, u.DisplayNameOverride)
			if qerr != nil {
				return applied, skipped, qerr
			}
			for rows.Next() {
				var id int64
				if serr := rows.Scan(&id); serr != nil {
					rows.Close()
					return applied, skipped, serr
				}
				matches = append(matches, id)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return applied, skipped, err
			}
		}
		if len(matches) != 1 {
			skipped++ // unknown or ambiguous: never guess
			continue
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE users SET
				display_name_override = ?,
				opted_out = ?,
				hide_from_leaderboards = ?,
				is_game_admin = ?,
				access_approved = ?
			WHERE id = ?`,
			u.DisplayNameOverride,
			boolInt(u.OptedOut), boolInt(u.HideFromLeaderboards),
			boolInt(u.IsGameAdmin), boolInt(u.AccessApproved),
			matches[0])
		if err != nil {
			return applied, skipped, err
		}
		applied++
	}
	for _, h := range doc.Hidden {
		if h.UserPlexID == nil {
			skipped++
			continue
		}
		var userID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE plex_id = ?`, *h.UserPlexID).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			skipped++
			continue
		}
		if err != nil {
			return applied, skipped, err
		}
		var mediaExists int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM media WHERE id = ?`, h.MediaID).Scan(&mediaExists); err != nil {
			return applied, skipped, err
		}
		if mediaExists == 0 {
			skipped++
			continue
		}
		scope := h.Scope
		if scope != "admin" && scope != "requester" {
			scope = "requester"
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO hidden_media (media_id, hidden_by, scope, created_at)
			VALUES (?, ?, ?, ?)`, h.MediaID, userID, scope, now); err != nil {
			return applied, skipped, err
		}
	}
	if err := s.audit(ctx, tx, actorID, "import_preferences",
		fmt.Sprintf("%d", actorID),
		fmt.Sprintf("applied=%d skipped=%d", applied, skipped)); err != nil {
		return applied, skipped, err
	}
	if err := tx.Commit(); err != nil {
		return applied, skipped, err
	}
	return applied, skipped, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// MarshalPreferences renders the document as indented JSON.
func MarshalPreferences(doc *PreferenceDocument) ([]byte, error) {
	return json.MarshalIndent(doc, "", "  ")
}