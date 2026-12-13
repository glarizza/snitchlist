package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeaders(t *testing.T) {
	app, _, _, token := gameWorld(t)
	w := do(app, http.MethodGet, "/", token, nil)
	h := w.Header()
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("missing nosniff")
	}
	if h.Get("X-Frame-Options") != "DENY" {
		t.Error("missing frame deny")
	}
	csp := h.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "image.tmdb.org", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP missing %q: %s", want, csp)
		}
	}
}

func TestHTTPSRedirect(t *testing.T) {
	// gameWorld uses http APP_URL → no redirect behavior.
	app, _, _, token := gameWorld(t)
	w := do(app, http.MethodGet, "/", token, nil)
	if w.Code == http.StatusMovedPermanently {
		t.Error("http APP_URL must not redirect")
	}

	// Simulate https production: swap AppURL.
	app.AppURL = "https://game.example"
	req := httptest.NewRequest(http.MethodGet, "/play", nil)
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "https://game.example/play" {
		t.Errorf("plain http to https app: %d %q", w.Code, w.Header().Get("Location"))
	}

	// Proxy-marked https passes through.
	req = httptest.NewRequest(http.MethodGet, "/play", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code == http.StatusMovedPermanently {
		t.Error("X-Forwarded-Proto https should not redirect")
	}

	// /healthz is exempt (container probes over plain http).
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, req)
	if w.Code == http.StatusMovedPermanently {
		t.Error("healthz must not redirect")
	}
}

func TestInvalidGuessRejected(t *testing.T) {
	app, _, playerID, token := gameWorld(t)
	round, err := app.Game.NewRound(t.Context(), playerID)
	if err != nil {
		t.Fatal(err)
	}
	// User 12345 is not a user and not an option.
	w := do(app, http.MethodPost, "/round/"+itoa(round.ID)+"/guess", token,
		map[string][]string{"user_id": {"12345"}})
	if w.Code != http.StatusBadRequest {
		t.Errorf("crafted guess = %d, want 400", w.Code)
	}
	// The round remains playable with a real option.
	w = do(app, http.MethodPost, "/round/"+itoa(round.ID)+"/guess", token,
		map[string][]string{"user_id": {itoa(round.Options[0].UserID)}})
	if w.Code != http.StatusOK {
		t.Errorf("valid guess after rejected one = %d", w.Code)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestHardeningHeadersAndAssets(t *testing.T) {
	app, _, playerID, token := gameWorld(t)
	if _, err := app.DB.Exec(
		`UPDATE users SET notice_ack_at = '2026-12-12T00:00:00Z' WHERE id = ?`, playerID); err != nil {
		t.Fatal(err)
	}
	w := do(app, http.MethodGet, "/play", token, nil)
	h := w.Header()
	csp := h.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("CSP script-src not hardened: %s", csp)
	}
	if h.Get("Strict-Transport-Security") == "" {
		t.Error("missing HSTS")
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Errorf("authenticated page Cache-Control = %q, want no-store", h.Get("Cache-Control"))
	}
	// The external JS the CSP now requires is actually served.
	w = do(app, http.MethodGet, "/static/app.js", token, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "htmx:configRequest") {
		t.Errorf("app.js = %d", w.Code)
	}
	// No template may carry inline script or event handlers anymore.
	for _, name := range []string{"play.html", "set.html", "settings.html"} {
		data, err := templateFS.Open("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(data)
		data.Close()
		if strings.Contains(string(b), "<script>") || strings.Contains(string(b), "onsubmit=") {
			t.Errorf("%s still has inline JS", name)
		}
	}
}
