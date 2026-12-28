package broker

import (
	"bytes"
	"embed"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"path"
)

// The portal is a React program in the folder portal/. Its build result is in
// page/dist: "make -C sandbox portal" makes it, and broker.Dockerfile does the
// same. The folder is not in git, so a build with no portal is possible.
//
//go:embed page
var pageFiles embed.FS

// assetTypes are the files that the build of the portal makes. The type of a
// different file is not known, so the broker does not serve it.
var assetTypes = map[string]string{
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".woff2": "font/woff2",
}

// builtPortal gives the files of the portal in this program.
func builtPortal() fs.FS {
	files, err := fs.Sub(pageFiles, "page/dist")
	if err != nil {
		panic(err) // the path is correct
	}
	return files
}

// portalRoutes serves the portal: the page at "/", and the files of the folder
// assets. The name of an asset has a hash of its content, so the browser can keep
// the file. The page itself is never kept. It has the command that makes a link (open),
// because the page for the sign-in cannot ask the broker for it.
func portalRoutes(mux *http.ServeMux, files fs.FS, open string) {
	index, err := fs.ReadFile(files, "index.html")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		panic(err) // embedded at build
	}
	index = bytes.Replace(index, []byte(`<div id="root"`), []byte(`<div id="root" data-open="`+html.EscapeString(open)+`"`), 1)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		if index == nil {
			http.Error(w, "This broker was built with no portal. To make it, run: make -C sandbox portal", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(index)
	})
	mux.HandleFunc("GET /assets/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		kind := assetTypes[path.Ext(name)]
		b, err := fs.ReadFile(files, path.Join("assets", path.Base(name)))
		if kind == "" || err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		_, _ = w.Write(b)
	})
}
