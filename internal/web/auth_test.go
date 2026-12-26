package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/glarizza/snitchlist/internal/privacy"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/glarizza/snitchlist/internal/plexauth"
	"github.com/glarizza/snitchlist/internal/version"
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
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	app.SeerrConfigured = true // Seerr roster present: unknown accounts rejected
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	app.SeerrConfigured = true // Seerr roster present: unknown accounts rejected
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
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
	app.Routes().ServeHTTP(w, withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9))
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
	// Make the actor an admin via the Plex username env list (case-
	// insensitive), then promote user 3.
	if _, err := db.Exec(`UPDATE users SET plex_username = 'robin' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	app.AdminPlexUsernames = []string{"ROBIN"}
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
	first, second, third := do("1.2.3.4"), do("1.2.3.4"), do("1.2.3.4")
	if first != 200 || second != 200 || third != 429 {
		t.Error("per-IP limit not enforced")
	}
	if do("5.6.7.8") != 200 {
		t.Error("other IP affected")
	}
	// TrustProxyHeaders reads CF-Connecting-IP — but only from a peer the
	// operator declared a proxy (hardening design C2).
	app.TrustProxyHeaders = true
	app.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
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

// --- forensic logging & pin binding (spec 20261214-forensic-logging-and-auth-hardening.md) ---

// logLines parses JSON slog lines from buf into maps for field assertions.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func newLogApp(t *testing.T, plex plexauth.Service, buf *bytes.Buffer) (*App, *sql.DB) {
	t.Helper()
	db := openWebTestDB(t)
	app, err := NewApp(db, plex, "http://localhost:8080", slog.New(slog.NewJSONHandler(buf, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return app, db
}

func securityEventLine(t *testing.T, buf *bytes.Buffer, event string) map[string]any {
	t.Helper()
	for _, l := range logLines(t, buf) {
		if l["msg"] == "security" && l["event"] == event {
			return l
		}
	}
	t.Fatalf("security event %q not logged", event)
	return nil
}

func TestRequestLogCarriesForensicFields(t *testing.T) {
	var buf bytes.Buffer
	app, _ := newLogApp(t, &stubPlex{}, &buf)
	req := httptest.NewRequest(http.MethodGet, "/healthz?probe=1", nil)
	req.RemoteAddr = "203.0.113.9:4444"
	req.Header.Set("User-Agent", "probe/1.0")
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Header().Get("X-Request-Id") == "" {
		t.Fatal("missing X-Request-Id header")
	}
	line := logLines(t, &buf)[0]
	for _, field := range []string{"ip", "ip_peer", "ua", "req_id", "query", "method", "path", "status"} {
		if _, ok := line[field]; !ok {
			t.Errorf("log line missing %q", field)
		}
	}
	if line["ip"] != "203.0.113.9" || line["ip_peer"] != "203.0.113.9" {
		t.Errorf("ip/ip_peer = %v/%v, want peer (trust off)", line["ip"], line["ip_peer"])
	}
	if line["ua"] != "probe/1.0" || line["query"] != "probe=1" {
		t.Errorf("ua/query = %v/%v", line["ua"], line["query"])
	}
	// Anonymous lines carry no identity fields (spec 20261225).
	for _, field := range []string{"username", "session_id", "cf_country"} {
		if _, ok := line[field]; ok {
			t.Errorf("anonymous log line carries %q", field)
		}
	}
}

func TestRequestLogCarriesIdentityFields(t *testing.T) {
	var buf bytes.Buffer
	app, db := newLogApp(t, &stubPlex{}, &buf)
	insertUser(t, db, 5, "Robin")
	_, err := db.Exec(`INSERT INTO users (id, plex_username, display_name, synced_at)
		VALUES (6, 'robin_plex', 'Robin Seerr', '2026-12-11T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	probe := func(userID int, country string) map[string]any {
		sess, err := app.Sessions.Create(context.Background(), userID)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.RemoteAddr = "203.0.113.9:4444"
		req.AddCookie(&http.Cookie{Name: hostSessionCookie, Value: sess.Token})
		if country != "" {
			req.Header.Set("CF-IPCountry", country)
		}
		app.Routes().ServeHTTP(httptest.NewRecorder(), req)
		lines := logLines(t, &buf)
		return lines[len(lines)-1]
	}
	// Fallback path: no plex_username -> display_name.
	fb := probe(5, "US")
	if fb["username"] != "Robin" || fb["cf_country"] != "US" {
		t.Errorf("fallback line username/cf_country = %v/%v", fb["username"], fb["cf_country"])
	}
	if sid, _ := fb["session_id"].(string); sid == "" {
		t.Error("authenticated line missing session_id")
	}
	// Preference path: plex_username wins over display_name.
	pf := probe(6, "")
	if pf["username"] != "robin_plex" {
		t.Errorf("username = %v, want plex_username", pf["username"])
	}
	if _, ok := pf["cf_country"]; ok {
		t.Error("cf_country present without the header")
	}
}

// TestRequestLogCarriesVersionStamp pins the build-identity fields on every
// access line (spec 20261225-log-version-stamp.md): version and commit as
// stamped by the build, so Loki can correlate errors with the binary.
func TestRequestLogCarriesVersionStamp(t *testing.T) {
	var buf bytes.Buffer
	app, _ := newLogApp(t, &stubPlex{}, &buf)
	app.Routes().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	line := logLines(t, &buf)[0]
	if line["version"] != version.Version {
		t.Errorf("version = %v, want %v", line["version"], version.Version)
	}
	if line["commit"] != version.GitCommit {
		t.Errorf("commit = %v, want %v", line["commit"], version.GitCommit)
	}
}

func TestClientIPProxyTrustRecordsBothAddresses(t *testing.T) {
	var buf bytes.Buffer
	app, _ := newLogApp(t, &stubPlex{}, &buf)
	probe := func() {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		req.RemoteAddr = "203.0.113.9:4444"
		req.Header.Set("CF-Connecting-IP", "198.51.100.7")
		app.Routes().ServeHTTP(httptest.NewRecorder(), req)
	}
	probe()
	app.TrustProxyHeaders = true
	app.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("203.0.113.9/32")}
	probe()
	lines := logLines(t, &buf)
	if len(lines) < 2 {
		t.Fatalf("log lines = %d", len(lines))
	}
	if lines[0]["ip"] != "203.0.113.9" {
		t.Errorf("trust off: ip = %v, want the TCP peer", lines[0]["ip"])
	}
	if lines[1]["ip"] != "198.51.100.7" || lines[1]["ip_peer"] != "203.0.113.9" {
		t.Errorf("trust on: ip/ip_peer = %v/%v, want header/peer",
			lines[1]["ip"], lines[1]["ip_peer"])
	}
}

func TestPinBindingRejectsMismatchAndAcceptsMatch(t *testing.T) {
	var buf bytes.Buffer
	app, db := newLogApp(t, &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 777, Username: "robin"},
	}, &buf)
	insertUser(t, db, 5, "Robin")
	if _, err := db.Exec(`UPDATE users SET plex_id = 777 WHERE id = 5`); err != nil {
		t.Fatal(err)
	}
	// No start cookie at all: an attacker polling a guessed pin id.
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil))
	if !strings.Contains(w.Body.String(), "expired") {
		t.Error("cookie-less callback was not rejected")
	}
	// A forged cookie value.
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil)
	req.AddCookie(&http.Cookie{Name: pinCookieName, Value: "deadbeef"})
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if !strings.Contains(w.Body.String(), "expired") {
		t.Error("forged-cookie callback was not rejected")
	}
	line := securityEventLine(t, &buf, "pin_mismatch")
	if line["ip"] == nil || line["ip"] == "" {
		t.Error("pin_mismatch event carries no ip")
	}
	// The browser that actually started the flow gets its session.
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, withPinCookie(
		httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9))
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/play" {
		t.Fatalf("matched cookie: code = %d location = %q", w.Code, w.Header().Get("Location"))
	}
	var sessions int
	if err := db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 {
		t.Errorf("sessions = %d, want 1", sessions)
	}
}

func TestLoginRejectedCarriesIPInLogAndAudit(t *testing.T) {
	var buf bytes.Buffer
	app, db := newLogApp(t, &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 31337, Username: "stranger"},
	}, &buf)
	app.Privacy = &privacy.Service{DB: db}
	app.SeerrConfigured = true // Seerr roster present: unknown accounts rejected
	req := withPinCookie(httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9)
	req.RemoteAddr = "203.0.113.66:5555"
	req.Header.Set("User-Agent", "probe/1.0")
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	line := securityEventLine(t, &buf, "login_rejected")
	if line["ip"] != "203.0.113.66" || line["ua"] != "probe/1.0" {
		t.Errorf("event ip/ua = %v/%v", line["ip"], line["ua"])
	}
	var detail string
	if err := db.QueryRow(
		`SELECT detail FROM audit_log WHERE action='login_rejected'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "ip=203.0.113.66") || !strings.Contains(detail, "ua=probe/1.0") {
		t.Errorf("audit detail = %q", detail)
	}
}

func TestCSRFRejectionLogsSecurityEvent(t *testing.T) {
	var buf bytes.Buffer
	app, db := newLogApp(t, &stubPlex{}, &buf)
	insertUser(t, db, 1, "Alice")
	sess, err := app.Sessions.Create(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/round/start", nil)
	req.AddCookie(sessionCookie(sess, "http://localhost:8080"))
	req.RemoteAddr = "203.0.113.77:1"
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403", w.Code)
	}
	line := securityEventLine(t, &buf, "csrf_rejected")
	if line["ip"] != "203.0.113.77" {
		t.Errorf("event ip = %v", line["ip"])
	}
}

func TestRateLimitLogsSecurityEvent(t *testing.T) {
	var buf bytes.Buffer
	app, _ := newLogApp(t, &stubPlex{}, &buf)
	app.AuthLimiter = NewIPLimit(1, time.Minute)
	codes := []int{}
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/auth/plex/start", nil)
		req.RemoteAddr = "203.0.113.88:1"
		w := httptest.NewRecorder()
		app.Routes().ServeHTTP(w, req)
		codes = append(codes, w.Code)
	}
	if codes[1] != http.StatusTooManyRequests {
		t.Errorf("second request code = %d, want 429", codes[1])
	}
	line := securityEventLine(t, &buf, "rate_limited")
	if line["ip"] != "203.0.113.88" {
		t.Errorf("event ip = %v", line["ip"])
	}
}

func TestSingleSourceLoginParksNewAccount(t *testing.T) {
	var buf bytes.Buffer
	app, db := newLogApp(t, &stubPlex{
		token: "tok", pinStatus: plexauth.PinAuthorized,
		user: plexauth.User{ID: 4242, Username: "newface"},
	}, &buf) // SeerrConfigured stays false: single-source install
	app.Privacy = &privacy.Service{DB: db}
	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, withPinCookie(
		httptest.NewRequest(http.MethodGet, "/auth/callback?pin=9", nil), app, 9))
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d", w.Code)
	}
	var id, approved int
	if err := db.QueryRow(
		`SELECT id, access_approved FROM users WHERE plex_id = 4242`).Scan(&id, &approved); err != nil {
		t.Fatalf("user not created: %v", err)
	}
	if approved != 0 {
		t.Error("new single-source account not parked for approval")
	}
	var sessions int
	if err := db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Error("session created before approval")
	}
	securityEventLine(t, &buf, "login_parked")
}
