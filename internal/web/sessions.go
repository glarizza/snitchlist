package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
)

const sessionLifetime = 30 * 24 * time.Hour

// ErrNoSession is returned when a token is unknown or expired.
var ErrNoSession = errors.New("no session")

// Session is an authenticated session row.
type Session struct {
	Token     string // plaintext cookie value (only known at creation)
	TokenHash string
	UserID    int
	CSRFToken string
	ExpiresAt time.Time
}

// Sessions manages session rows in SQLite. Tokens are stored hashed;
// the plaintext exists only in the cookie. Expiry slides on every use.
type Sessions struct {
	DB  *sql.DB
	Now func() time.Time // injectable for tests
}

func (s *Sessions) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Create makes a new session for a user and returns it.
func (s *Sessions) Create(ctx context.Context, userID int) (Session, error) {
	token, err := randomHex(32)
	if err != nil {
		return Session{}, err
	}
	csrf, err := randomHex(16)
	if err != nil {
		return Session{}, err
	}
	now := s.now()
	expires := now.Add(sessionLifetime)
	sess := Session{
		Token:     token,
		TokenHash: hashToken(token),
		UserID:    userID,
		CSRFToken: csrf,
		ExpiresAt: expires,
	}
	_, err = s.DB.ExecContext(ctx, `
		INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`,
		sess.TokenHash, userID, csrf,
		now.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano))
	if err != nil {
		return Session{}, err
	}
	return sess, nil
}

// Lookup resolves a token, rejecting expired sessions and sliding expiry
// forward on success.
func (s *Sessions) Lookup(ctx context.Context, token string) (Session, error) {
	if token == "" {
		return Session{}, ErrNoSession
	}
	var userID int
	var csrf, expiresStr string
	err := s.DB.QueryRowContext(ctx, `
		SELECT user_id, csrf_token, expires_at FROM sessions WHERE token_hash = ?`,
		hashToken(token)).Scan(&userID, &csrf, &expiresStr)
	if err != nil {
		return Session{}, ErrNoSession
	}
	expires, err := time.Parse(time.RFC3339Nano, expiresStr)
	if err != nil || s.now().After(expires) {
		_, _ = s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
		return Session{}, ErrNoSession
	}
	newExpiry := s.now().Add(sessionLifetime)
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE sessions SET expires_at = ? WHERE token_hash = ?`,
		newExpiry.Format(time.RFC3339Nano), hashToken(token)); err != nil {
		return Session{}, err
	}
	return Session{
		Token: token, TokenHash: hashToken(token), UserID: userID,
		CSRFToken: csrf, ExpiresAt: newExpiry,
	}, nil
}

// Delete removes a session (logout).
func (s *Sessions) Delete(ctx context.Context, token string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}

// PurgeExpired removes expired sessions (housekeeping).
func (s *Sessions) PurgeExpired(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`,
		s.now().Format(time.RFC3339Nano))
	return err
}

const (
	hostSessionCookie  = "__Host-session" // https deployments (production)
	plainSessionCookie = "session"        // http://localhost dev only
)

func sessionCookieName(appURL string) string {
	if strings.HasPrefix(appURL, "https://") {
		return hostSessionCookie
	}
	return plainSessionCookie
}

func sessionCookie(sess Session, appURL string) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieName(appURL),
		Value:    sess.Token,
		Path:     "/",
		HttpOnly: true,
		Secure:   strings.HasPrefix(appURL, "https://"),
		SameSite: http.SameSiteLaxMode,
		Expires:  sess.ExpiresAt,
	}
}

func clearedSessionCookie(appURL string) *http.Cookie {
	c := sessionCookie(Session{}, appURL)
	c.Value = ""
	c.MaxAge = -1
	c.Expires = time.Unix(0, 0)
	return c
}
