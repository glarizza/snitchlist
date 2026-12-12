package web

import (
	"context"
	"database/sql"
	"net/http"
)

type ctxKey int

const ctxSession ctxKey = iota

// withSession resolves the session cookie (sliding expiry), injects the
// session into the request context, and enforces CSRF on unsafe methods
// when a session exists. Anonymous requests pass through untouched —
// there is no session to protect yet (e.g. /auth/plex/start).
func withSession(db *sql.DB, s *Sessions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		for _, name := range []string{hostSessionCookie, plainSessionCookie} {
			if c, err := r.Cookie(name); err == nil && c.Value != "" {
				token = c.Value
				break
			}
		}
		if sess, err := s.Lookup(r.Context(), token); err == nil {
			r = r.WithContext(context.WithValue(r.Context(), ctxSession, sess))
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				token := r.Header.Get("X-CSRF-Token")
				if token == "" {
					// Allow plain form posts (e.g. logout) with a _csrf field.
					_ = r.ParseForm()
					token = r.PostFormValue("_csrf")
				}
				if token != sess.CSRFToken {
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
