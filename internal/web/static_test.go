package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFaviconEmojiServed pins the favicon story (spec
// 20261225-favicon-emoji.md): /favicon.ico answers 200 with the embedded
// emoji SVG — browser-visible tab icon, access-log 404 noise gone — and the
// same asset is servable under /static/ via the embedded allowlist.
func TestFaviconEmojiServed(t *testing.T) {
	var buf bytes.Buffer
	app, _ := newLogApp(t, &stubPlex{}, &buf)

	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/favicon.ico", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /favicon.ico = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("content-type = %q, want image/svg+xml", ct)
	}
	if !strings.Contains(w.Body.String(), "🎬") {
		t.Error("favicon body lacks the clapperboard emoji")
	}

	w2 := httptest.NewRecorder()
	app.Routes().ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/static/favicon.svg", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("GET /static/favicon.svg = %d, want 200", w2.Code)
	}
}

// TestAppleTouchIconPNG pins the iOS home-screen icon: both paths iOS probes
// answer 200 with a real PNG (magic bytes) — not the SVG stand-in, not 404.
func TestAppleTouchIconPNG(t *testing.T) {
	var buf bytes.Buffer
	app, _ := newLogApp(t, &stubPlex{}, &buf)
	for _, path := range []string{"/apple-touch-icon.png", "/apple-touch-icon-precomposed.png"} {
		w := httptest.NewRecorder()
		app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != "image/png" {
			t.Errorf("%s content-type = %q, want image/png", path, ct)
		}
		if b := w.Body.Bytes(); len(b) < 8 || string(b[:4]) != "\x89PNG" {
			t.Errorf("%s body is not a PNG", path)
		}
	}
}
