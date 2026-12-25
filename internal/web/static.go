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
