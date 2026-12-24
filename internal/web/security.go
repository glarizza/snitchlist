package web

import (
	"net"
	"net/http"
	"strings"
)

// securityEvent logs a security-relevant rejection with the forensic context
// the logging middleware carries in its request context (spec 20261214:
// every rejection must be traceable to an IP, a user agent, and a request).
func (a *App) securityEvent(r *http.Request, event, detail string) {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	user := 0
	if tr, ok := r.Context().Value(ctxTrace).(*requestTrace); ok {
		user = tr.UserID
	}
	a.Log.Warn("security",
		"event", event,
		"detail", detail,
		"method", r.Method,
		"path", r.URL.Path,
		"ip", a.clientIP(r),
		"ip_peer", peer,
		"ua", truncate(r.UserAgent(), 200),
		"user", user,
		"req_id", reqIDFromContext(r.Context()))
}

// securityHeaders sets baseline hardening headers on every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// script-src has NO 'unsafe-inline': all JS lives in /static/app.js
		// and htmx.min.js (hardening pass). style-src keeps unsafe-inline
		// for the per-page <style> blocks — low risk, big simplicity win.
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; "+
				"style-src 'self' 'unsafe-inline'; img-src 'self' https://image.tmdb.org data:; "+
				"connect-src 'self'; frame-ancestors 'none'; base-uri 'self'")
		// HSTS: browsers ignore this over plain http, so it is safe to send
		// always; it arms the moment the app is served over https.
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
		next.ServeHTTP(w, r)
	})
}

// httpsRedirect enforces HTTPS when APP_URL is an https:// URL (production
// behind Caddy/Cloudflare tunnel). TLS is terminated upstream, so the check
// is: not already https at the app layer AND not marked https by a TRUSTED
// proxy (X-Forwarded-Proto from a declared peer only — a direct caller
// cannot opt out of the redirect by setting the header; hardening design
// C2). /healthz is exempt so container healthchecks over plain http keep
// working.
func (a *App) httpsRedirect(next http.Handler) http.Handler {
	appURL := a.AppURL
	if !strings.HasPrefix(appURL, "https://") {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.TLS != nil ||
			(r.Header.Get("X-Forwarded-Proto") == "https" && a.fromTrustedProxy(r)) {
			next.ServeHTTP(w, r)
			return
		}
		http.Redirect(w, r, appURL+r.RequestURI, http.StatusMovedPermanently)
	})
}
