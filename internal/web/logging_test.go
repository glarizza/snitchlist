package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Hardening design C5: the per-request line goes to the dedicated access
// logger when one is wired, and falls back to the app log when not.
func TestLoggingSplitsAccessLine(t *testing.T) {
	var appBuf, accessBuf strings.Builder
	a := &App{
		Log:          slog.New(slog.NewJSONHandler(&appBuf, &slog.HandlerOptions{Level: slog.LevelInfo})),
		AccessLogger: slog.New(slog.NewJSONHandler(&accessBuf, &slog.HandlerOptions{Level: slog.LevelInfo})),
	}
	h := logging(a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/play", nil)
	req.RemoteAddr = "203.0.113.10:5555"
	h.ServeHTTP(httptest.NewRecorder(), req)

	if !strings.Contains(accessBuf.String(), `"path":"/play"`) {
		t.Errorf("access log missing request line: %s", accessBuf.String())
	}
	if strings.Contains(appBuf.String(), `"msg":"http"`) {
		t.Errorf("app log should not carry request lines: %s", appBuf.String())
	}
}

func TestLoggingFallsBackWithoutAccessSink(t *testing.T) {
	var appBuf strings.Builder
	a := &App{Log: slog.New(slog.NewJSONHandler(&appBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))}
	h := logging(a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/play", nil)
	req.RemoteAddr = "203.0.113.10:5555"
	h.ServeHTTP(httptest.NewRecorder(), req)

	if !strings.Contains(appBuf.String(), `"msg":"http"`) {
		t.Errorf("fallback: app log missing request line: %s", appBuf.String())
	}
}

// Hardening design C3: /static/ serves known assets and never lists.
func TestStaticHandlerNoListing(t *testing.T) {
	a := &App{}
	h := a.staticHandler()
	cases := []struct {
		path string
		want int
	}{
		{"/static/", http.StatusNotFound},
		{"/static", http.StatusNotFound},
		{"/static/app.css", http.StatusOK},
		{"/static/app.js", http.StatusOK},
		{"/static/htmx.min.js", http.StatusOK},
		{"/static/nope.js", http.StatusNotFound},
		{"/static/../../etc/passwd", http.StatusNotFound},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.want {
			t.Errorf("%s = %d, want %d", tc.path, w.Code, tc.want)
		}
	}
}

// ACCESS_LOG_EXCLUDE_PROBES: loopback-peer lines (the container's own
// healthcheck) are skipped only when the toggle is on; external peers are
// always logged; with the toggle off, loopback logs too.
func TestAccessLogExcludesLoopbackProbes(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	serve := func(a *App, remote string) string {
		var buf strings.Builder
		a.AccessLogger = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
		a.Log = slog.New(slog.NewJSONHandler(&strings.Builder{}, &slog.HandlerOptions{Level: slog.LevelInfo}))
		logging(a, handler).ServeHTTP(httptest.NewRecorder(), func() *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			req.RemoteAddr = remote
			return req
		}())
		return buf.String()
	}
	excludeOn := &App{AccessLogExcludeProbes: true}
	if got := serve(excludeOn, "127.0.0.1:5555"); got != "" {
		t.Errorf("exclude on + loopback peer: expected no access line, got %s", got)
	}
	if got := serve(excludeOn, "[::1]:5555"); got != "" {
		t.Errorf("exclude on + v6 loopback peer: expected no access line, got %s", got)
	}
	if got := serve(excludeOn, "203.0.113.10:5555"); !strings.Contains(got, `"path":"/healthz"`) {
		t.Errorf("exclude on + external peer: expected access line, got %q", got)
	}
	excludeOff := &App{AccessLogExcludeProbes: false}
	if got := serve(excludeOff, "127.0.0.1:5555"); !strings.Contains(got, `"path":"/healthz"`) {
		t.Errorf("exclude off + loopback peer: expected access line, got %q", got)
	}
}
