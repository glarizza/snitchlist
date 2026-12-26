package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"time"

	"github.com/glarizza/snitchlist/internal/version"
)

// Forensic request logging (spec ai-specs/20261214-forensic-logging-and-
// auth-hardening.md). One JSON line per request carrying enough identity to
// reconstruct a request after the fact: proxy-derived IP, the true TCP peer
// (never spoofable, so header forgery is visible), user agent, session user
// when known, and a request id echoed in X-Request-Id so other log lines and
// audit rows can be tied back to it.
//
// The query string is logged truncated; no secret may ever be placed in a
// query param (code comment is the guardrail, tests pin the truncation).
const maxQueryLogged = 200

// requestTrace carries forensic fields from the middleware/handlers back to
// the logging middleware for emission (spec 20261225-access-log-identity-
// fields.md): who (UserID), which cookie (SessionID); the human-readable
// name is resolved at log time into the username arg below.
type requestTrace struct {
	UserID    int
	SessionID string
}

func logging(a *App, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := requestID()
		w.Header().Set("X-Request-Id", id)
		trace := &requestTrace{}
		ctx := context.WithValue(r.Context(), ctxTrace, trace)
		ctx = context.WithValue(ctx, ctxReqID, id)
		r = r.WithContext(ctx)
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		peer, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			peer = r.RemoteAddr
		}
		// Self-probe exclusion (opt-in, ACCESS_LOG_EXCLUDE_PROBES): the
		// container's own healthcheck dials loopback, which no external
		// caller can originate from or spoof — skipping loopback-peer
		// lines hides the prober without hiding any attacker. Access-log
		// only: limiters and security events still see every request.
		if a.AccessLogExcludeProbes && isLoopbackPeer(peer) {
			return
		}
		args := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"query", truncate(r.URL.RawQuery, maxQueryLogged),
			"status", rec.status,
			"dur_ms", time.Since(start).Milliseconds(),
			"ip", a.clientIP(r),
			"ip_peer", peer,
			"ua", truncate(r.UserAgent(), 200),
			"req_id", id,
			// Build identity on every line (spec 20261225-log-version-stamp.md):
			// correlate errors with the binary that emitted them.
			"version", version.Version,
			"commit", version.GitCommit,
		}
		if trace.UserID != 0 {
			args = append(args, "user", trace.UserID)
			// Human-readable identity (spec 20261225): Plex username first,
			// Seerr display name as fallback. Resolved post-response; a
			// deleted user's session outlives the row, so a missing row
			// simply omits the field rather than erroring.
			if name, err := a.userName(trace.UserID); err == nil && name != "" {
				args = append(args, "username", truncate(name, 100))
			}
		}
		if trace.SessionID != "" {
			args = append(args, "session_id", trace.SessionID)
		}
		// Cloudflare forwards the visitor's country on tunneled requests;
		// direct LAN hits lack the header and omit the field.
		if cc := r.Header.Get("CF-IPCountry"); cc != "" {
			args = append(args, "cf_country", truncate(cc, 8))
		}
		// Access lines live in their own file once the sink is active
		// (hardening design C5): scanner volume must not bury application
		// events, and the docker-logs window stays event-only. Without a
		// sink the request line falls back to the app log so no request
		// trail is ever silently lost.
		if a.AccessLogger != nil {
			a.AccessLogger.Info("http", args...)
		} else {
			a.Log.Info("http", args...)
		}
	})
}

// isLoopbackPeer reports whether a host string is a loopback address:
// structurally self-probe traffic (the container's own healthcheck dials
// loopback from inside its network namespace; remote callers cannot).
func isLoopbackPeer(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// requestID is a short random correlation id (8 hex chars).
func requestID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "00000000" // never happens; crypto/rand only errors on broken OS
	}
	return hex.EncodeToString(b)
}

// userName resolves the human-readable name for a user id: Plex username
// first (the owner-facing identity), Seerr display name as fallback.
func (a *App) userName(id int) (string, error) {
	var name string
	err := a.DB.QueryRow(
		"SELECT COALESCE(NULLIF(plex_username, ''), display_name) FROM users WHERE id = ?",
		id).Scan(&name)
	return name, err
}

// truncate caps a logged string so a hostile or accidental long header
// cannot bloat the log.
func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// reqIDFromContext returns the request id set by the logging middleware.
func reqIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(ctxReqID).(string)
	return id
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
