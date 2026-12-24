package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"time"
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

type requestTrace struct{ UserID int }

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
		}
		if trace.UserID != 0 {
			args = append(args, "user", trace.UserID)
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
