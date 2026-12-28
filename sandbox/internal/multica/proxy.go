package multica

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"
)

// NoSettings is the answer of the proxy when there is no Multica.
const NoSettings = "Groundcrew has no Multica settings."

// Proxy passes the requests of the sandboxes on to the Multica backend
// of the settings that are valid now, WebSocket included. A sandbox reaches it
// through the service multica-relay. The proxy adds no token: a request has
// the token that the sandbox gives.
func Proxy(s *Settings) http.Handler {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableCompression = true // the answer goes back as it is
	var (
		logMu sync.Mutex
		seen  string // the last fault in the log
		at    time.Time
	)
	// logFault logs when the text changes, then at most once an hour. An
	// answer of Multica starts this again.
	logFault := func(text string) {
		logMu.Lock()
		defer logMu.Unlock()
		if now := time.Now(); seen != text || now.Sub(at) >= logRepeat {
			seen, at = text, now
			log.Printf("multica proxy: %s", text)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.Get()
		if !ok {
			http.Error(w, NoSettings, http.StatusServiceUnavailable)
			return
		}
		target, err := url.Parse(c.BaseURL)
		if err != nil {
			http.Error(w, "The Multica address of Groundcrew is not correct.", http.StatusBadGateway)
			return
		}
		p := httputil.ReverseProxy{
			Transport: tr,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target) // also sets the host header of the backend
				pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			},
			ModifyResponse: func(*http.Response) error {
				logMu.Lock()
				defer logMu.Unlock()
				seen = ""
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if !errors.Is(err, context.Canceled) {
					// The full text of a network error can have a local port,
					// which is different each time.
					var op *net.OpError
					if errors.As(err, &op) {
						err = fmt.Errorf("%s: %w", op.Op, op.Err)
					}
					logFault(c.BaseURL + ": " + err.Error())
				}
				http.Error(w, "Multica does not answer.", http.StatusBadGateway)
			},
		}
		p.ServeHTTP(w, r)
	})
}
