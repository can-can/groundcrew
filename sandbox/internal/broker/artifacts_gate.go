package broker

import (
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

// artifactPaths are the paths of Open Artifacts at the address of the portal.
// The portal has no path that starts with one of them. Open Artifacts also has
// /, /mcp and /__harness; no browser needs them, so they do not pass.
var artifactPaths = []string{"/a/", "/api/open-artifacts.", "/_open-artifacts/", "/__open-artifacts/"}

func artifactPath(p string) bool {
	return slices.ContainsFunc(artifactPaths, func(s string) bool { return strings.HasPrefix(p, s) })
}

// agentPath tells if p is one of the two paths of Open Artifacts for an agent.
func agentPath(p string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+p), "/"), "/")
	return strings.EqualFold(first, "mcp") || strings.EqualFold(first, "__harness")
}

// artifactGate is the way of the owner's browser to the pages of the artifacts,
// in front of the portal and at the same port. Open Artifacts has no sign-in:
// each caller on its own computer is the owner. So only the broker reaches it,
// and this handler asks for the session of the portal.
//
// Open Artifacts gives the parts different names, so that a page that an agent
// made cannot read the frame around it or the portal:
//
//	localhost:3200                 the portal, and with artifactPaths the frame
//	                               around an artifact and its API
//	<type>.type.localhost:3200     the editors
//	<id>.frame.localhost:3200      the pages that agents made
//
// The browser sends the session cookie of the portal only to the first name.
// So the cookie check is there, where the owner reads, comments and asks. The
// other two names have no cookie; their addresses have an ID or a token of 80
// bits or more that only the first one gives. No name passes the cookie on.
func (s *adminAPI) artifactGate(page http.Handler) http.Handler {
	target, err := url.Parse(strings.TrimRight(s.a.Artifacts.URL, "/"))
	if err != nil {
		log.Printf("artifacts: no pages: %v", err)
		return page
	}
	proxy := &httputil.ReverseProxy{
		FlushInterval: -1, // the page follows the changes with an event stream
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host // Open Artifacts selects the part by the name
			dropSessions(r.Out)
			r.Out.Header.Del("Authorization")
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			gatePage(w, http.StatusBadGateway, "The artifact service does not answer", "Try again after some seconds.", "")
		},
	}
	pass := func(w http.ResponseWriter, r *http.Request) {
		// The read limit of the portal ends an event stream and a long upload.
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
		proxy.ServeHTTP(w, r)
	}
	portal := strings.TrimRight(s.a.PageURL, "/")
	origin := http.NewCrossOriginProtection() // as for the portal
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port, err := net.SplitHostPort(r.Host)
		if err != nil {
			host, port = r.Host, ""
		}
		if strings.HasSuffix(host, ".type.localhost") || strings.HasSuffix(host, ".frame.localhost") {
			if agentPath(r.URL.Path) {
				http.NotFound(w, r)
				return
			}
			pass(w, r) // never the portal
			return
		}
		if !artifactPath(r.URL.Path) {
			// The link "home" of an artifact goes to the list of the artifacts. The
			// browser keeps the referrer in a redirect, so the query ends the loop.
			if from, err := url.Parse(r.Referer()); err == nil && r.URL.RequestURI() == "/" && from.Host == r.Host && strings.HasPrefix(from.Path, "/a/") {
				http.Redirect(w, r, "/?from=artifact#artifacts", http.StatusSeeOther)
				return
			}
			page.ServeHTTP(w, r)
			return
		}
		switch {
		case host == "127.0.0.1" && r.Method == http.MethodGet:
			// Open Artifacts knows only the name localhost.
			http.Redirect(w, r, "http://"+net.JoinHostPort("localhost", port)+r.URL.RequestURI(), http.StatusTemporaryRedirect)
			return
		case host != "localhost":
			http.Error(w, "An artifact opens only at the name localhost.", http.StatusMisdirectedRequest)
			return
		}
		if !s.useSession(w, r) {
			// SameSite=Strict: with a link from a different site, the browser
			// does not send the cookie. The same address from this page has it.
			if r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Site") == "cross-site" && r.Header.Get("Sec-Fetch-Dest") == "document" {
				w.Header().Set("Refresh", "0")
				gatePage(w, http.StatusOK, "Opens the artifact", "", "")
				return
			}
			gatePage(w, http.StatusUnauthorized, "Sign in first", "Sign in to the portal. Then open this page again.", portal+"/")
			return
		}
		// A page at a different port of localhost is the same site: the browser sends the
		// cookie with its requests.
		if origin.Check(r) != nil {
			http.Error(w, "The request is not from an artifact page.", http.StatusForbidden)
			return
		}
		w.Header().Set("Referrer-Policy", "same-origin")
		pass(w, r)
	})
}

// dropSessions removes the session cookies from the request, also those of a different
// installation on this computer.
func dropSessions(r *http.Request) {
	all := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range all {
		if !strings.HasPrefix(c.Name, adminCookie) {
			r.AddCookie(c)
		}
	}
}

func gatePage(w http.ResponseWriter, status int, title, text, link string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	b := `<!DOCTYPE html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>` + html.EscapeString(title) +
		`</title><style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui;max-width:32rem;margin:20vh auto;padding:0 1.5rem}</style><h1>` + html.EscapeString(title) + `</h1><p>` + html.EscapeString(text) + `</p>`
	if link != "" {
		b += `<p><a href="` + html.EscapeString(link) + `">Open the portal</a></p>`
	}
	_, _ = w.Write([]byte(b))
}

// artifactRoutes has the list for the page Artifacts of the portal.
func (a *Admin) artifactRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/artifacts", auth(func(w http.ResponseWriter, r *http.Request) {
		if !a.Artifacts.On() {
			adminReply(w, http.StatusOK, map[string]any{"on": false, "artifacts": []ArtifactView{}})
			return
		}
		list, err := a.Artifacts.List(r.Context())
		if err != nil {
			adminFail(w, http.StatusBadGateway, "The artifact service does not answer.")
			return
		}
		for i := range list {
			if list[i].Kind != "" {
				list[i].Label = a.Platforms.Label(list[i].key)
			}
		}
		adminReply(w, http.StatusOK, map[string]any{"on": true, "artifacts": list})
	}))
}
