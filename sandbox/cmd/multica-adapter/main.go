// multica-adapter connects Multica to Groundcrew. It answers the questions of the
// broker about issues and starts their agents again (protocol gc-adapter.v1,
// docs/adapters.md). It also has two servers: the proxy to the Multica backend for the
// sandboxes, which reach it through the service multica-relay, and the API of the
// container multica-agent, which has the Multica daemon.
//
//	multica-adapter
//	multica-adapter import [--settings DIR] [--secrets DIR]
//	multica-adapter check [URL of a proxy]
package main

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/multica"
	"github.com/can-can/groundcrew/sandbox/internal/seal"
)

// drainTime is the time that the requests in progress have at the stop. The
// stop_grace_period in compose.yml must be longer.
const drainTime = 5 * time.Second

// config is what the environment and the image give.
type config struct {
	data, secrets         string // folders
	brokerURL             string
	tokenFile             string // of the adapter; the daemon container has the same one
	proxyAddr, daemonAddr string
	shimFile              string // claude-shim for the daemon container
	toolsFrom, toolsTo    string // platform tools copied into the tools volume at start
	backend, app, relay   string // GC_MULTICA_BACKEND, GC_MULTICA_APP_URL, GC_MULTICA_RELAY_URL
}

func main() {
	data := cmp.Or(os.Getenv("DATA_DIR"), "/data")
	if len(os.Args) > 1 {
		if err := command(data, os.Args[1:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "multica-adapter:", err)
			os.Exit(1)
		}
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	c := config{
		data: data, secrets: "/run/secrets",
		brokerURL: cmp.Or(os.Getenv("BROKER_URL"), "http://broker:8090"),
		tokenFile: cmp.Or(os.Getenv("GC_TOKEN_FILE"), "/run/gc-adapter/token"),
		proxyAddr: ":8094", daemonAddr: ":8095", shimFile: "/usr/local/bin/claude-shim",
		toolsFrom: "/opt/multica/bin", toolsTo: "/tools/bin",
		backend: os.Getenv("GC_MULTICA_BACKEND"), app: os.Getenv("GC_MULTICA_APP_URL"), relay: os.Getenv("GC_MULTICA_RELAY_URL"),
	}
	if err := adapter.MakeToken(c.tokenFile); err != nil {
		log.Fatalf("make the token of the adapter: %v", err)
	}
	if err := run(ctx, c); err != nil {
		log.Fatal(err)
	}
}

// run works until ctx ends.
func run(ctx context.Context, c config) error {
	if c.toolsFrom != "" {
		if err := syncTools(c.toolsFrom, c.toolsTo); err != nil {
			return fmt.Errorf("tools: %w", err)
		}
	}
	env, err := fileSettings(c)
	if err != nil {
		return err
	}
	client := &adapter.Client{URL: strings.TrimRight(c.brokerURL, "/"), Platform: key.PlatformMultica, Token: tokenFile(c.tokenFile), DoneFile: filepath.Join(c.data, "events.json")}
	// After the move of the master key, the saved tokens are encrypted: then nothing here
	// works before the broker gives the key.
	box := &seal.Box{Mark: filepath.Join(c.data, sealMark)}
	if err := client.OpenBox(ctx, box); err != nil {
		return nil // the end of ctx
	}
	set := &multica.Settings{
		Store: &filestore.Secrets{Dir: filepath.Join(c.data, secretsDir), Cover: box}, Box: box, File: filepath.Join(c.data, settingsFile),
		Env: env, Relay: c.relay, SetOff: client.SetOff, Stopping: ctx.Done(),
	}
	switch v := set.View(); { // View logs a fault
	case v.Fault != "":
	case v.Source == "":
		log.Print("there are no Multica settings: give them on the page Setup of the portal")
	default:
		log.Printf("Multica is at %s (the settings of the %s)", v.Address, v.Source)
	}
	p := multica.New(set, filepath.Join(c.data, setupFile), filepath.Join(c.data, skillsFile))
	runs := &multica.RunTokenStore{Dir: filepath.Join(c.data, "runs"), Box: box}
	p.Runs, p.Adapter, p.Switch.File = runs, client, filepath.Join(c.data, switchFile)
	client.Calls, client.Event = p.Calls(), p.Event

	daemon := http.NewServeMux()
	auth := withToken(client.Token)
	set.DaemonRoutes(daemon, auth)
	runs.Routes(daemon, auth, p.Switch.On, func() (bool, bool) { return client.HasFeature(adapter.FeatureTaskTool) })
	daemon.HandleFunc("GET /v1/shim", auth(shim(c.shimFile)))
	daemon.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for addr, h := range map[string]http.Handler{c.proxyAddr: multica.Proxy(set), c.daemonAddr: daemon} {
		srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 30 * time.Second}
		wg.Go(func() {
			if err := srv.ListenAndServe(); err != http.ErrServerClosed {
				cancel(err)
			}
		})
		wg.Go(func() {
			<-ctx.Done()
			sctx, stop := context.WithTimeout(context.Background(), drainTime)
			defer stop()
			_ = srv.Shutdown(sctx)
		})
	}
	wg.Go(func() { runs.Run(ctx) })
	wg.Go(func() {
		client.KeepBox(ctx, box, func() error { return errors.Join(set.Sealed(), runs.CloseAll()) })
	})
	wg.Go(func() { p.Run(ctx) })
	_ = client.Run(ctx)
	wg.Wait()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func tokenFile(path string) func() (string, error) {
	return func() (string, error) {
		b, err := os.ReadFile(path)
		return strings.TrimSpace(string(b)), err
	}
}

// withToken permits only requests with the token of the adapter.
func withToken(token func() (string, error)) func(http.HandlerFunc) http.HandlerFunc {
	return func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			want, err := token()
			if err != nil || want == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-GC-Token")), []byte(want)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
}

// fileSettings gives the Multica settings of .env and secrets/. A token file that is
// empty is the same as none: compose.yml always has the mount.
func fileSettings(c config) (env multica.Env, err error) {
	for name, to := range map[string]*string{"bot_multica_pat": &env.BrokerToken, "multica_token": &env.DaemonToken} {
		b, err := os.ReadFile(filepath.Join(c.secrets, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return env, fmt.Errorf("the token file: %w", err)
		}
		*to = strings.TrimSpace(string(b))
	}
	env.AppURL = c.app
	switch {
	case c.backend == "":
		if env.BrokerToken != "" || env.DaemonToken != "" {
			log.Print("secrets/ has a Multica token, but .env has no GC_MULTICA_BACKEND: the token is not used")
		}
	case strings.Contains(c.backend, "://"):
		env.BaseURL = c.backend
	default:
		env.BaseURL = "http://" + c.backend
	}
	return env, nil
}
