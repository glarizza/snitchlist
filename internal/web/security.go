package web

import (
	"net/http"
	"strings"
)

// securityHeaders sets baseline hardening headers on every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self' 'unsafe-inline'; "+
				"style-src 'self' 'unsafe-inline'; img-src 'self' https://image.tmdb.org data:; "+
				"connect-src 'self'; frame-ancestors 'none'; base-uri 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
		next.ServeHTTP(w, r)
	})
}

// httpsRedirect enforces HTTPS when APP_URL is an https:// URL (production
// behind Caddy/Cloudflare tunnel). TLS is terminated upstream, so the check
// is: not already https at the app layer AND not marked https by the proxy
// (X-Forwarded-Proto). /healthz is exempt so container healthchecks over
// plain http keep working.
func httpsRedirect(appURL string, next http.Handler) http.Handler {
	if !strings.HasPrefix(appURL, "https://") {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.TLS != nil ||
			r.Header.Get("X-Forwarded-Proto") == "https" {
			next.ServeHTTP(w, r)
			return
		}
		http.Redirect(w, r, appURL+r.RequestURI, http.StatusMovedPermanently)
	})
}
