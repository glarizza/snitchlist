package web

import (
	"context"
	"database/sql"
	"errors"
	"github.com/glarizza/seerr-guess-who/internal/privacy"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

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
	insertUser(t, db, 5, "Owner")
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
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "No Seerr account found") {
		t.Errorf("rejection page = %d", w.Code)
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
	insertUser(t, db, 5, "Owner")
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

func TestRejectedLoginCreatesNoSessionAndIsAudited(t *testing.T) {
	plex := &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 31337, Username: "stranger"},
	}
	app, _ := newTestApp(t, plex)
	app.Privacy = &privacy.Service{DB: app.DB}
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	var sessions, audits int
	app.DB.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions)
	app.DB.QueryRow(`SELECT count(*) FROM audit_log WHERE action='login_rejected' AND target='31337'`).Scan(&audits)
	if sessions != 0 {
		t.Error("session created for rejected login")
	}
	if audits != 1 {
		t.Error("rejected login not audited")
	}
}

func TestCallbackDeletedUserRejected(t *testing.T) {
	// A user synced from Seerr but later removed must not get in.
	db := openWebTestDB(t)
	insertUser(t, db, 11, "Gone")
	if _, err := db.Exec(`UPDATE users SET plex_id = 11, deleted = 1 WHERE id = 11`); err != nil {
		t.Fatal(err)
	}
	plex := &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 11, Username: "gone"},
	}
	app, err := NewApp(db, plex, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), "Waiting") ||
		strings.Contains(strings.ToLower(w.Body.String()), "welcome") {
		t.Error("deleted user got past the gate")
	}
	var sessions int
	db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions)
	if sessions != 0 {
		t.Error("session created for deleted user")
	}
}

func TestCallbackApprovalGate(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 11, "Newbie")
	if _, err := db.Exec(`UPDATE users SET plex_id = 11, access_approved = 0 WHERE id = 11`); err != nil {
		t.Fatal(err)
	}
	plex := &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 11, Username: "newbie"},
	}
	app, err := NewApp(db, plex, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Privacy = &privacy.Service{DB: db}
	app.RequireApproval = true
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "Hang tight") {
		t.Errorf("unapproved user not parked: %d", w.Code)
	}
	var sessions int
	db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions)
	if sessions != 0 {
		t.Error("session created before approval")
	}
	// Approve, then the same login proceeds.
	if _, err := db.Exec(`UPDATE users SET access_approved = 1 WHERE id = 11`); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil))
	var got bool
	for _, c := range w.Result().Cookies() {
		if (c.Name == "session" || c.Name == "__Host-session") && c.Value != "" {
			got = true
		}
	}
	if !got {
		t.Error("approved user got no session")
	}
}

func TestGameAdminDelegation(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 1, "AdminOne")
	insertUser(t, db, 3, "AdminThree")
	app, err := NewApp(db, &stubPlex{}, "http://localhost:8080", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Privacy = &privacy.Service{DB: db}
	// Make the actor an admin via the env list, then promote user 3.
	app.AdminSeerrIDs = []int{1}
	adminToken := newSession(t, app, 1)
	rec := do(app, http.MethodPost, "/admin", adminToken, url.Values{
		"action": {"promote_admin"}, "user_id": {"3"},
	})
	if rec.Code != http.StatusFound {
		t.Fatalf("promote = %d %s", rec.Code, rec.Body.String())
	}
	var isGA int
	db.QueryRow(`SELECT is_game_admin FROM users WHERE id = 3`).Scan(&isGA)
	if isGA != 1 {
		t.Error("promote did not set is_game_admin")
	}
	var audits int
	db.QueryRow(`SELECT count(*) FROM audit_log WHERE action='promote_admin'`).Scan(&audits)
	if audits != 1 {
		t.Error("promote not audited")
	}
}

func TestIPLimiter(t *testing.T) {
	app, _ := newTestApp(t, &stubPlex{})
	l := NewIPLimit(2, time.Minute)
	h := app.limitIP(l, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	do := func(ip string) int {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = ip + ":1234"
		w := httptest.NewRecorder()
		h(w, req)
		return w.Code
	}
	if do("1.2.3.4") != 200 || do("1.2.3.4") != 200 || do("1.2.3.4") != 429 {
		t.Error("per-IP limit not enforced")
	}
	if do("5.6.7.8") != 200 {
		t.Error("other IP affected")
	}
	// TrustProxyHeaders reads CF-Connecting-IP.
	app.TrustProxyHeaders = true
	l2 := NewIPLimit(1, time.Minute)
	h2 := app.limitIP(l2, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Header.Set("CF-Connecting-IP", "9.9.9.9")
	w1 := httptest.NewRecorder()
	h2(w1, req)
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "127.0.0.1:1" // same tunnel IP, different real client
	req2.Header.Set("CF-Connecting-IP", "8.8.8.8")
	w2 := httptest.NewRecorder()
	h2(w2, req2)
	if w1.Code != 200 || w2.Code != 200 {
		t.Error("CF-Connecting-IP not used as limit key")
	}
}
