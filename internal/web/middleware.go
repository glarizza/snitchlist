package web

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

type ctxKey int

const (
	ctxSession ctxKey = iota
	ctxTrace          // *requestTrace, forensic per-request fields
	ctxReqID          // request correlation id
)

// withSession resolves the session cookie (sliding expiry), injects the
// session into the request context, and enforces CSRF on unsafe methods
// when a session exists. Anonymous requests pass through untouched —
// there is no session to protect yet (e.g. /auth/plex/start).
func (a *App) withSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		for _, name := range []string{hostSessionCookie, plainSessionCookie} {
			if c, err := r.Cookie(name); err == nil && c.Value != "" {
				token = c.Value
				break
			}
		}
		if sess, err := a.Sessions.Lookup(r.Context(), token); err == nil {
			r = r.WithContext(context.WithValue(r.Context(), ctxSession, sess))
			if tr, ok := r.Context().Value(ctxTrace).(*requestTrace); ok {
				tr.UserID = sess.UserID // forensic log: who made this request
				// Which cookie (spec 20261225): 8 hex chars of the token
				// hash — correlation, not a credential.
				if len(sess.TokenHash) >= 8 {
					tr.SessionID = sess.TokenHash[:8]
				}
			}
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				token := r.Header.Get("X-CSRF-Token")
				if token == "" {
					// Allow plain form posts (e.g. logout) with a _csrf field.
					// Multipart uploads (preference restore) need the multipart
					// parse — ParseForm ignores multipart bodies.
					if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
						_ = r.ParseMultipartForm(4 << 20)
					} else {
						_ = r.ParseForm()
					}
					token = r.PostFormValue("_csrf")
				}
				if token != sess.CSRFToken {
					a.securityEvent(r, "csrf_rejected", "missing or invalid CSRF token")
					http.Error(w, "CSRF token missing or invalid", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sessionFrom returns the session stored by withSession, if any.
func sessionFrom(ctx context.Context) (Session, bool) {
	sess, ok := ctx.Value(ctxSession).(Session)
	return sess, ok
}

// ipLimiter is a fixed-window per-IP limiter keyed by client IP string
// (M6 §18.6: blunt-force protection for login endpoints and a generous
// global cap).
type IPLimiter struct {
	mu      sync.Mutex
	windows map[string]*window
	limit   int
	window  time.Duration
}

// NewIPLimit builds a per-IP fixed-window limiter.
func NewIPLimit(limit int, win time.Duration) *IPLimiter {
	return &IPLimiter{windows: map[string]*window{}, limit: limit, window: win}
}

func (l *IPLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	w, ok := l.windows[key]
	if !ok || now.Sub(w.start) >= l.window {
		// Opportunistic cleanup keeps the map bounded.
		if len(l.windows) > 4096 {
			l.windows = map[string]*window{}
		}
		l.windows[key] = &window{start: now, count: 1}
		return true
	}
	w.count++
	return w.count <= l.limit
}

// limitIP wraps a handler with a per-IP rate limit; 429 when exceeded.
func (a *App) limitIP(l *IPLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if l == nil || l.allow(a.clientIP(r)) {
			next(w, r)
			return
		}
		a.securityEvent(r, "rate_limited", "per-IP limiter window exceeded")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}
}

// fromTrustedProxy reports whether r's TCP peer is an address the operator
// declared as a proxy (TRUSTED_PROXIES). Only then may proxy headers be
// believed: on any direct path they are attacker-settable (hardening design
// C2). An empty list trusts nothing.
func (a *App) fromTrustedProxy(r *http.Request) bool {
	if len(a.TrustedProxies) == 0 {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	for _, p := range a.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// clientIP extracts the client address for rate limits and forensic logs.
// Proxy headers are believed only when the socket peer is a declared proxy
// (TRUSTED_PROXIES): the LAST X-Forwarded-For entry first — Cloudflare and
// Caddy-style proxies both place the real client at the end of the chain,
// whatever they do with a client-supplied one, so a trusted proxy that
// passes a spoofed CF-Connecting-IP through untouched cannot poison this —
// then CF-Connecting-IP, then the socket peer. Without a trusted peer every
// proxy header is ignored (hardening design C2).
func (a *App) clientIP(r *http.Request) string {
	if a.TrustProxyHeaders && a.fromTrustedProxy(r) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
		if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
