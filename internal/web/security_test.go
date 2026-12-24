package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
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

	// Proxy-marked https passes through — from a declared proxy peer only
	// (hardening design C2).
	app.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("203.0.113.10/32")}
	req = httptest.NewRequest(http.MethodGet, "/play", nil)
	req.RemoteAddr = "203.0.113.10:1"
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
	app, db, playerID, token := gameWorld(t)
	do(app, http.MethodPost, "/round", token, nil)
	roundID, _, optionIDs, _ := currentRound(t, db, playerID)
	// 12345 is not an option.
	w := do(app, http.MethodPost, "/round/"+itoa(roundID)+"/guess", token,
		map[string][]string{"guess_id": {"12345"}})
	if w.Code != http.StatusBadRequest {
		t.Errorf("crafted guess = %d, want 400", w.Code)
	}
	// The round remains playable with a real option.
	w = do(app, http.MethodPost, "/round/"+itoa(roundID)+"/guess", token,
		map[string][]string{"guess_id": {itoa(optionIDs[0])}})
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

// --- hardening design C2: proxy headers only from declared peers ---

func testProxyApp(trust bool) *App {
	return &App{TrustProxyHeaders: trust, TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32")}}
}

func TestClientIPTrustedProxyMatrix(t *testing.T) {
	// Trusted peer: LAST XFF entry wins (real client at chain end), even
	// when the first entries are client-spoofed.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 9.9.9.9")
	if got := testProxyApp(true).clientIP(req); got != "9.9.9.9" {
		t.Errorf("trusted peer XFF = %s, want 9.9.9.9", got)
	}
	// Trusted peer, no XFF: CF-Connecting-IP fallback.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"
	req.Header.Set("CF-Connecting-IP", "8.8.8.8")
	if got := testProxyApp(true).clientIP(req); got != "8.8.8.8" {
		t.Errorf("trusted peer CF = %s, want 8.8.8.8", got)
	}
	// Untrusted peer: every proxy header ignored, socket peer wins.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:5555"
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	req.Header.Set("CF-Connecting-IP", "8.8.8.8")
	if got := testProxyApp(true).clientIP(req); got != "203.0.113.5" {
		t.Errorf("untrusted peer = %s, want 203.0.113.5", got)
	}
	// Trust flag off: ignored even from a trusted peer.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"
	req.Header.Set("CF-Connecting-IP", "8.8.8.8")
	if got := testProxyApp(false).clientIP(req); got != "10.0.0.1" {
		t.Errorf("trust off = %s, want 10.0.0.1", got)
	}
	// Empty trusted list: ignored even with the trust flag on.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"
	req.Header.Set("CF-Connecting-IP", "8.8.8.8")
	if got := (&App{TrustProxyHeaders: true}).clientIP(req); got != "10.0.0.1" {
		t.Errorf("empty list = %s, want 10.0.0.1", got)
	}
}

func TestHTTPSRedirectTrustedProto(t *testing.T) {
	app := &App{AppURL: "https://example.test",
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32")}}
	h := app.httpsRedirect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	// Untrusted peer cannot opt out of the redirect via X-Forwarded-Proto.
	req := httptest.NewRequest(http.MethodGet, "/play", nil)
	req.RemoteAddr = "203.0.113.5:1"
	req.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusMovedPermanently {
		t.Errorf("untrusted XFP = %d, want 301", w.Code)
	}
	// Trusted peer: X-Forwarded-Proto honored.
	req = httptest.NewRequest(http.MethodGet, "/play", nil)
	req.RemoteAddr = "10.0.0.1:1"
	req.Header.Set("X-Forwarded-Proto", "https")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("trusted XFP = %d, want 200", w.Code)
	}
	// /healthz stays exempt for plain-http probes.
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.RemoteAddr = "203.0.113.5:1"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("healthz = %d, want 200", w.Code)
	}
}
