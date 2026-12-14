package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/glarizza/snitchlist/internal/store"
)

var _ = store.SetSetting

func TestSessionCreateLookupDelete(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 42, "Alice")
	s := &Sessions{DB: db}

	sess, err := s.Create(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.Token) != 64 || len(sess.CSRFToken) != 32 {
		t.Errorf("token/csrf lengths = %d/%d", len(sess.Token), len(sess.CSRFToken))
	}

	got, err := s.Lookup(context.Background(), sess.Token)
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID != 42 || got.CSRFToken != sess.CSRFToken {
		t.Errorf("session = %+v", got)
	}

	// Plaintext token must not appear in the DB.
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE token_hash = ?`, sess.Token).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Error("plaintext token stored in DB")
	}

	if err := s.Delete(context.Background(), sess.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup(context.Background(), sess.Token); err != ErrNoSession {
		t.Errorf("after delete = %v, want ErrNoSession", err)
	}
}

func TestSessionExpirySlidesAndPurges(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 1, "Alice")
	now := time.Date(2026, 12, 11, 21, 0, 0, 0, time.UTC)
	s := &Sessions{DB: db, Now: func() time.Time { return now }}

	sess, err := s.Create(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	// 29 days later: still valid, expiry slides.
	now = now.Add(29 * 24 * time.Hour)
	if _, err := s.Lookup(context.Background(), sess.Token); err != nil {
		t.Fatalf("valid at 29d: %v", err)
	}
	// 29 more days (58 total from creation, 29 from last use): still valid.
	now = now.Add(29 * 24 * time.Hour)
	if _, err := s.Lookup(context.Background(), sess.Token); err != nil {
		t.Fatalf("sliding failed: %v", err)
	}
	// Another 31 days past last use: expired and purged on lookup.
	now = now.Add(31 * 24 * time.Hour)
	if _, err := s.Lookup(context.Background(), sess.Token); err != ErrNoSession {
		t.Errorf("expired lookup = %v, want ErrNoSession", err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Error("expired session not removed")
	}
}

func TestSessionCookieAttributes(t *testing.T) {
	https := sessionCookie(Session{Token: "x", ExpiresAt: time.Now().Add(time.Hour)}, "https://game.example")
	if !https.Secure || !https.HttpOnly || https.SameSite != http.SameSiteLaxMode || https.Path != "/" {
		t.Errorf("https cookie = %+v", https)
	}
	if https.Name != "__Host-session" {
		t.Errorf("cookie name = %q", https.Name)
	}
	httpC := sessionCookie(Session{Token: "x"}, "http://localhost:8080")
	if httpC.Secure {
		t.Error("Secure must be off for non-https APP_URL (localhost dev)")
	}
}

func TestCSRFMiddleware(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 1, "Alice")
	s := &Sessions{DB: db}
	sess, err := s.Create(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}

	var called bool
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	app, err := NewApp(db, nil, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	handler := app.withSession(inner)

	// No session cookie → no session in context, POST allowed through to
	// inner handler? No: anonymous POSTs are allowed (PIN start), but
	// authenticated POSTs need a valid CSRF token.
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if !called {
		t.Error("anonymous POST should pass through (no session to protect)")
	}

	// Authenticated POST without CSRF token → 403.
	called = false
	req = httptest.NewRequest(http.MethodPost, "/x", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: sess.Token})
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || called {
		t.Errorf("missing CSRF: code=%d called=%v", w.Code, called)
	}

	// Authenticated POST with CSRF token (header) → passes.
	req = httptest.NewRequest(http.MethodPost, "/x", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: sess.Token})
	req.Header.Set("X-CSRF-Token", sess.CSRFToken)
	called = false
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !called {
		t.Errorf("valid CSRF: code=%d called=%v", w.Code, called)
	}

	// Wrong token → 403.
	req = httptest.NewRequest(http.MethodPost, "/x", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: sess.Token})
	req.Header.Set("X-CSRF-Token", "wrong")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("wrong CSRF: code=%d", w.Code)
	}

	// Safe methods never CSRF-checked.
	req = httptest.NewRequest(http.MethodGet, "/x", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: sess.Token})
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("GET with session: code=%d", w.Code)
	}
}
