package web

import (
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
