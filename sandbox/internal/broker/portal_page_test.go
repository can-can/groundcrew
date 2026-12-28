package broker

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// testPortal is a small portal in the form of the real build result.
func testPortal() fs.FS {
	return fstest.MapFS{
		"index.html":               {Data: []byte(`<!DOCTYPE html><script type="module" src="./assets/index-a1.js"></script>`)},
		"assets/index-a1.js":       {Data: []byte("render()")},
		"assets/index-a1.css":      {Data: []byte("body{}")},
		"assets/overpass-a1.woff2": {Data: []byte("font")},
		"assets/index-a1.js.map":   {Data: []byte("{}")},
	}
}

func TestPortalFiles(t *testing.T) {
	f := newPageFix(t)
	for path, want := range map[string]struct{ kind, cache string }{
		"/":                         {"text/html; charset=utf-8", "no-store"},
		"/assets/index-a1.js":       {"text/javascript; charset=utf-8", "private, max-age=31536000, immutable"},
		"/assets/index-a1.css":      {"text/css; charset=utf-8", "private, max-age=31536000, immutable"},
		"/assets/overpass-a1.woff2": {"font/woff2", "private, max-age=31536000, immutable"},
	} {
		resp, body := f.do("GET", path, "", "", false)
		if resp.StatusCode != 200 || body == "" || resp.Header.Get("Content-Type") != want.kind || resp.Header.Get("Cache-Control") != want.cache {
			t.Errorf("%s: %d %q %q", path, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
		}
		policy := resp.Header.Get("Content-Security-Policy")
		for _, part := range []string{"default-src 'none'", "script-src 'self'", "style-src 'self'", "font-src 'self'"} {
			if !strings.Contains(policy+";", part+";") {
				t.Errorf("%s: no %s in the policy %q", path, part, policy)
			}
		}
	}
	// A file that is not there, a type that is not known, and a path out of the folder.
	for _, path := range []string{"/assets/old.js", "/assets/index-a1.js.map", "/assets/", "/assets/..%2findex.html", "/index.html", "/README.txt"} {
		resp, _ := f.do("GET", path, "", "", false)
		if resp.StatusCode != 404 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %q", path, resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
	}
}

func TestABuildWithNoPortalTellsHowToMakeIt(t *testing.T) {
	mux := http.NewServeMux()
	portalRoutes(mux, fstest.MapFS{}, "")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 503 || !strings.Contains(w.Body.String(), "make -C sandbox portal") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if builtPortal() == nil {
		t.Error("no folder")
	}
}
