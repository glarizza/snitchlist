package web

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/glarizza/seerr-guess-who/internal/plexauth"
)

// stubPlex is a configurable plexauth.Service for tests.
type stubPlex struct {
	pin        plexauth.Pin
	pinErr     error
	token      string
	pinStatus  plexauth.PinStatus
	pinErr2    error
	user       plexauth.User
	userErr    error
	createdPin bool
}

func (s *stubPlex) CreatePin(context.Context) (plexauth.Pin, error) {
	s.createdPin = true
	return s.pin, s.pinErr
}
func (s *stubPlex) PinToken(context.Context, int64) (string, plexauth.PinStatus, error) {
	return s.token, s.pinStatus, s.pinErr2
}
func (s *stubPlex) User(context.Context, string) (plexauth.User, error) {
	return s.user, s.userErr
}

func newTestApp(t *testing.T, plex plexauth.Service) (*App, *sql.DB) {
	t.Helper()
	db := openWebTestDB(t)
	app, err := NewApp(db, plex, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return app, db
}

func TestIndexLanding(t *testing.T) {
	app, _ := newTestApp(t, &stubPlex{})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Sign in with Plex") {
		t.Errorf("landing = %d %s", w.Code, w.Body.String())
	}
}

func TestPlexStartRedirectsToPlex(t *testing.T) {
	plex := &stubPlex{pin: plexauth.Pin{ID: 9, Code: "WXYZ"}}
	app, _ := newTestApp(t, plex)
	req := httptest.NewRequest(http.MethodGet, "/auth/plex/start", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("code = %d", w.Code)
	}
	loc := w.Header().Get("Location")
	for _, want := range []string{"app.plex.tv/auth", "code=WXYZ", "pin%3D9"} {
		if !strings.Contains(loc, want) {
			t.Errorf("location missing %q: %s", want, loc)
		}
	}
	if !plex.createdPin {
		t.Error("CreatePin not called")
	}
}

func TestCallbackAuthorizedKnownUser(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 5, "the owner")
	if _, err := db.Exec(`UPDATE users SET plex_id = 777 WHERE id = 5`); err != nil {
		t.Fatal(err)
	}
	plex := &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 777, Username: "glarizza"},
	}
	app, err := NewApp(db, plex, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/play" {
		t.Fatalf("code=%d loc=%q body=%s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	// Session cookie must be set.
	var found *http.Cookie
	for _, c := range w.Result().Cookies() {
		if (c.Name == "__Host-session" || c.Name == "session") && c.Value != "" {
			found = c
		}
	}
	if found == nil {
		t.Fatal("session cookie not set")
	}
	if !found.HttpOnly || found.Path != "/" || found.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie attrs = %+v", found)
	}
	// last_login_at set.
	var last sql.NullString
	if err := db.QueryRow(`SELECT last_login_at FROM users WHERE id=5`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if !last.Valid || last.String == "" {
		t.Error("last_login_at not set")
	}
}

func TestCallbackUnknownPlexUserRejected(t *testing.T) {
	plex := &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 31337, Username: "stranger"},
	}
	app, _ := newTestApp(t, plex)
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "the owner") {
		t.Errorf("rejection page = %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if (c.Name == "__Host-session" || c.Name == "session") && c.Value != "" {
			t.Error("session created for unmatched user")
		}
	}
}

func TestCallbackPendingShowsWaiting(t *testing.T) {
	plex := &stubPlex{pinStatus: plexauth.PinPending}
	app, _ := newTestApp(t, plex)
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Waiting") {
		t.Errorf("waiting = %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Refresh") != "3" {
		t.Errorf("Refresh header = %q", w.Header().Get("Refresh"))
	}
}

func TestCallbackExpiredPin(t *testing.T) {
	plex := &stubPlex{pinStatus: plexauth.PinExpired}
	app, _ := newTestApp(t, plex)
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "expired") {
		t.Errorf("expired page = %s", w.Body.String())
	}
}

func TestLogoutClearsSession(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 5, "the owner")
	plex := &stubPlex{token: "tok", pinStatus: plexauth.PinAuthorized, user: plexauth.User{ID: 777}}
	if _, err := db.Exec(`UPDATE users SET plex_id = 777 WHERE id = 5`); err != nil {
		t.Fatal(err)
	}
	app, err := NewApp(db, plex, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	// Log in first.
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	var token string
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Host-session" || c.Name == "session" {
			token = c.Value
		}
	}
	if token == "" {
		t.Fatal("no session after login")
	}

	// Logout (CSRF token from the session).
	sess, err := app.Sessions.Lookup(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-session", Value: token})
	req.Header.Set("X-CSRF-Token", sess.CSRFToken)
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/" {
		t.Errorf("logout = %d %q", w.Code, w.Header().Get("Location"))
	}
	if _, err := app.Sessions.Lookup(context.Background(), token); !errors.Is(err, ErrNoSession) {
		t.Error("session still valid after logout")
	}
}

func TestClientIDStableAcrossApps(t *testing.T) {
	db := openWebTestDB(t)
	app1, err := NewApp(db, &stubPlex{}, "http://x", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app2, err := NewApp(db, &stubPlex{}, "http://x", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if app1.clientID == "" || app1.clientID != app2.clientID {
		t.Errorf("clientID unstable: %q vs %q", app1.clientID, app2.clientID)
	}
}
