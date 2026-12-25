package server

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

const notBuiltPage = `<!doctype html><title>Quiver</title>
<p>The console is not built into this binary.</p>
<p>Run <code>task build</code>, or during development open the Vite dev server (<code>task dev</code>).</p>`

// reservedPrefixes belong to the server. The console never answers for them, so a mistyped API URL gets a 404
// instead of an HTML page. /mcp and /oauth are reserved paths only (ADR-015); nothing serves them. /auth/* are
// console pages (sign-in steps); their API is under /api/v1/auth.
var reservedPrefixes = []string{"/api", "/healthz", "/readyz", "/mcp", "/oauth", "/catalog"}

func isReserved(urlPath string) bool {
	for _, p := range reservedPrefixes {
		if urlPath == p || strings.HasPrefix(urlPath, p+"/") {
			return true
		}
	}
	return false
}

// spaHandler serves the embedded console. Hashed assets (assets/) are cached forever; any other path without a
// file falls back to index.html, so client-side routes work on reload.
func spaHandler(files fs.FS) http.Handler {
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		index = nil
	}
	fileServer := http.FileServerFS(files)
	started := time.Now()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if isDotfile(name) {
			http.NotFound(w, r) // never serve dotfiles (e.g. .gitkeep in the embedded placeholder)
			return
		}
		if name != "" && name != "index.html" {
			info, err := fs.Stat(files, name)
			switch {
			case err == nil && info.IsDir():
				http.NotFound(w, r) // directories aren't files: never list them
				return
			case err == nil:
				if strings.HasPrefix(name, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					w.Header().Set("Cache-Control", "no-cache")
				}
				fileServer.ServeHTTP(w, r)
				return
			case !errors.Is(err, fs.ErrNotExist) || path.Ext(name) != "":
				http.NotFound(w, r) // a missing file with an extension: don't answer with HTML
				return
			}
		}

		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if index == nil {
			_, _ = w.Write([]byte(notBuiltPage))
			return
		}
		http.ServeContent(w, r, "index.html", started, bytes.NewReader(index))
	})
}

// isDotfile reports whether any path segment starts with a dot.
func isDotfile(name string) bool {
	for seg := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}
