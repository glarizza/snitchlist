package web

import (
	"io/fs"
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

// Every full page must include the shared footer — a template that silently
// drops it is a regression of the version-discoverability contract.
func TestFooterIncludedOnEveryFullPage(t *testing.T) {
	for _, name := range fullPageTemplates(t) {
		body, err := templateFS.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `{{template "footer" .}}`) {
			t.Errorf("%s is a full page but does not include the footer partial", name)
		}
	}
}

func TestFooterRendersVersionOnIndex(t *testing.T) {
	app, _ := newTestApp(t, &stubPlex{})
	w := httptest.NewRecorder()
	if err := app.Tmpl.ExecuteTemplate(w, "index.html", nil); err != nil {
		t.Fatal(err)
	}
	body := w.Body.String()
	if !strings.Contains(body, version.Footer()) {
		t.Errorf("index.html output does not contain the footer line %q:\n%s", version.Footer(), body)
	}
	// The footer must render inside a <footer> element, before </body>.
	if !strings.Contains(body, "<footer") {
		t.Error("no <footer> element in index.html output")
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
	if err := app.Tmpl.ExecuteTemplate(w, "index.html", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "SnitchList v0.1.0 · dev build · branch main @ ede14e2 · 2026-12-12T18:03:11Z") {
		t.Errorf("dev-build footer missing from index output:\n%s", w.Body.String())
	}

	// A release build shows the clean version only — no branch/commit.
	version.Build = "release"
	w = httptest.NewRecorder()
	if err := app.Tmpl.ExecuteTemplate(w, "index.html", nil); err != nil {
		t.Fatal(err)
	}
	out := w.Body.String()
	if !strings.Contains(out, "SnitchList v0.1.0 · release") {
		t.Errorf("release footer missing from index output:\n%s", out)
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
