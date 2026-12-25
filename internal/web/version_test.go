package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/glarizza/snitchlist/internal/version"
)

// fullPageTemplates are the standalone HTML pages (they end with </body>);
// htmx fragments (round, reveal, options, …) are swapped into pages and must
// NOT carry the footer themselves.
func fullPageTemplates(t *testing.T) []string {
	t.Helper()
	entries, err := fs.ReadDir(templateFS, "templates")
	if err != nil {
		t.Fatal(err)
	}
	var full []string
	for _, e := range entries {
		name := e.Name()
		if name == "footer.html" {
			continue
		}
		body, err := templateFS.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "</body>") {
			full = append(full, name)
		}
	}
	if len(full) < 10 {
		t.Fatalf("expected the usual set of full-page templates, found %d", len(full))
	}
	return full
}

// unauthTemplates are the full pages reachable without a session: the login
// card and the OAuth-callback error page. They must NOT carry the version
// footer — unauthenticated callers get no version/build disclosure at all
// (hardening design 20261224 G1/P6; owner decision 2026-12-25: the footer
// was pre-existing but predates the review's "no version string" claim).
// Every other full page is session-gated and keeps the footer: that is the
// ops version-discoverability contract (/settings, /admin, …).
var unauthTemplates = map[string]bool{"index.html": true, "error.html": true}

// Session-gated full pages must include the shared footer; unauthenticated
// pages must not. A template that silently drifts either way is a
// regression of one of the two contracts.
func TestFooterIncludedOnEveryFullPage(t *testing.T) {
	for _, name := range fullPageTemplates(t) {
		body, err := templateFS.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		has := strings.Contains(string(body), `{{template "footer" .}}`)
		if unauthTemplates[name] {
			if has {
				t.Errorf("%s is reachable unauthenticated but includes the version footer", name)
			}
			continue
		}
		if !has {
			t.Errorf("%s is a full page but does not include the footer partial", name)
		}
	}
}

// The unauthenticated pages render no footer and no version at all.
// error.html is exercised with the same map[string]string{"Message": …}
// shape renderError uses on the OAuth-callback failure paths.
func TestFooterAbsentOnUnauthPages(t *testing.T) {
	app, _ := newTestApp(t, &stubPlex{})
	for _, tc := range []struct {
		name string
		data any
	}{
		{"index.html", nil},
		{"error.html", map[string]string{"Message": "That login link expired. Try signing in again."}},
	} {
		w := httptest.NewRecorder()
		if err := app.Tmpl.ExecuteTemplate(w, tc.name, tc.data); err != nil {
			t.Fatal(err)
		}
		body := w.Body.String()
		if strings.Contains(body, version.Footer()) {
			t.Errorf("%s output contains the footer line %q", tc.name, version.Footer())
		}
		if strings.Contains(body, "<footer") {
			t.Errorf("%s output contains a <footer> element", tc.name)
		}
	}
}

// End-to-end: the live unauthenticated routes carry no version in their
// responses — the login card and the callback failure page (hardening
// design P6; owner decision 2026-12-25).
func TestUnauthRoutesCarryNoVersion(t *testing.T) {
	app, _ := newTestApp(t, &stubPlex{})

	w := httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("login card = %d", w.Code)
	}
	if body := w.Body.String(); strings.Contains(body, version.Footer()) || strings.Contains(body, "<footer") {
		t.Errorf("login card leaks the version footer:\n%s", body)
	}

	// /auth/callback without the pin cookie fails into error.html.
	w = httptest.NewRecorder()
	app.Routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/callback?pin=1", nil))
	if body := w.Body.String(); strings.Contains(body, version.Footer()) || strings.Contains(body, "<footer") {
		t.Errorf("callback error page leaks the version footer:\n%s", body)
	}
}

func TestFooterReflectsBuildMode(t *testing.T) {
	ov, oc, ob, od, om := version.Version, version.GitCommit, version.GitBranch, version.BuildDate, version.Build
	t.Cleanup(func() {
		version.Version, version.GitCommit, version.GitBranch, version.BuildDate, version.Build = ov, oc, ob, od, om
	})

	app, _ := newTestApp(t, &stubPlex{})

	// A stamped dev build shows branch @ commit.
	version.Version, version.GitCommit, version.GitBranch = "0.1.0", "ede14e2", "main"
	version.BuildDate, version.Build = "2026-12-12T18:03:11Z", "dev"
	w := httptest.NewRecorder()
	if err := app.Tmpl.ExecuteTemplate(w, "footer", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "SnitchList v0.1.0 · dev build · branch main @ ede14e2 · 2026-12-12T18:03:11Z") {
		t.Errorf("dev-build footer missing:\n%s", w.Body.String())
	}

	// A release build shows the clean version only — no branch/commit.
	version.Build = "release"
	w = httptest.NewRecorder()
	if err := app.Tmpl.ExecuteTemplate(w, "footer", nil); err != nil {
		t.Fatal(err)
	}
	out := w.Body.String()
	if !strings.Contains(out, "SnitchList v0.1.0 · release") {
		t.Errorf("release footer missing:\n%s", out)
	}
	if strings.Contains(out, "ede14e2") {
		t.Error("release build must not expose the commit hash in the footer")
	}
}

// The footer must not carry inline scripts/styles that would violate the CSP
// (design doc §17: script-src 'self', no unsafe-inline).
func TestFooterCSFSafe(t *testing.T) {
	app, _ := newTestApp(t, &stubPlex{})
	w := httptest.NewRecorder()
	if err := app.Tmpl.ExecuteTemplate(w, "footer", nil); err != nil {
		t.Fatal(err)
	}
	body := w.Body.String()
	for _, bad := range []string{"<script", "onclick=", "onload=", "javascript:"} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Errorf("footer contains %q — CSP regression", bad)
		}
	}
}

func TestHealthzReportsVersion(t *testing.T) {
	db := openWebTestDB(t)
	insertUser(t, db, 1, "Alice")
	sess := sessionForUser(t, db)
	w := doHealth(t, db, sess)
	if !strings.Contains(w.Body.String(), `"version":"snitchlist`) {
		t.Errorf("healthz body has no version field: %s", w.Body.String())
	}
}
