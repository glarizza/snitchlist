package web

import (
	"io/fs"
	"net/http"
	"strings"
)

// staticSubFS is the embedded /static tree, resolved once.
var staticSubFS = mustStaticSub()

// staticFiles is the exact set of servable files under /static/, walked once
// from the embedded FS. Directory listing is deliberately OFF (hardening
// design C3): anything that is not a known file member 404s, so anonymous
// callers cannot enumerate the asset surface.
var staticFiles = buildStaticFiles()

func mustStaticSub() fs.FS {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err) // embed path is a compile-time constant
	}
	return sub
}

func buildStaticFiles() map[string]bool {
	set := map[string]bool{}
	_ = fs.WalkDir(staticSubFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			set[path] = true
		}
		return nil
	})
	return set
}

// handleFavicon serves the embedded emoji SVG at /favicon.ico, ending the
// per-visit 404 noise in the access log (spec 20261225-favicon-emoji.md).
// Browsers accept image/svg+xml favicons from any path, /favicon.ico
// included, so no template change is needed; the glyph is the same 🎬 the
// game screen renders, drawn by each device's own system emoji font.
func (a *App) handleFavicon(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(staticSubFS, "favicon.svg")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(b)
}

// handleAppleTouchIcon serves the embedded 180x180 clapperboard PNG at the
// two paths iOS probes for home-screen icons, so add-to-home-screen stops
// logging 404s (spec 20261225-favicon-emoji.md). Rendered from the same
// favicon.svg by WebKit (qlmanage) at vendoring time — the same system emoji
// glyph the game screens draw.
func (a *App) handleAppleTouchIcon(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(staticSubFS, "apple-touch-icon.png")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(b)
}

// staticHandler serves known embedded assets and 404s everything else,
// including directory paths (/static/, /static/sub/) and unknown names.
func (a *App) staticHandler() http.Handler {
	fileServer := http.StripPrefix("/static/", http.FileServer(http.FS(staticSubFS)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/static/")
		if p == "" || !staticFiles[p] {
			http.NotFound(w, r)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}
