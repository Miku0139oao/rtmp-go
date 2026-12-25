package api

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// spaRoutes mirrors the client-side routes rendered by web/src/App.svelte
// (knownPaths). Only these paths fall back to index.html: arbitrary
// extension-less paths (scanner probes such as /ui/@id/__vite-browser-...)
// get a real 404 instead of a 200 copy of the app shell.
var spaRoutes = map[string]struct{}{
	"":            {},
	"streams":     {},
	"stream-keys": {},
	"recordings":  {},
	"settings":    {},
	"security":    {},
	"access-log":  {},
	"audit":       {},
	"alerts":      {},
	"users":       {},
	"login":       {},
}

// newStaticHandler serves the embedded Svelte SPA with history-API fallback.
func newStaticHandler() http.Handler {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "web UI is not built", http.StatusInternalServerError)
		})
	}
	fileServer := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" || clean == "." || clean == "index.html" {
			serveIndexHTML(w, r, sub)
			return
		}
		// Serve a real embedded file when it exists.
		if f, err := sub.Open(clean); err == nil {
			st, serr := f.Stat()
			f.Close()
			if serr == nil && !st.IsDir() {
				if strings.HasPrefix(clean, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// Extension-less paths that match a client-side route fall back to the
		// SPA shell; anything else is a real 404.
		if _, ok := spaRoutes[clean]; ok {
			serveIndexHTML(w, r, sub)
			return
		}
		http.NotFound(w, r)
	})
}

func serveIndexHTML(w http.ResponseWriter, r *http.Request, sub fs.FS) {
	data, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		http.Error(w, "web UI is not built", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
