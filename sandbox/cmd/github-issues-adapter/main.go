// github-issues-adapter lets agents work on GitHub issues. A person puts the label
// agent:claude or agent:codex on an issue. The agent then works in a clone of the
// repository, and its answer becomes a comment. A new comment of a person starts it again.
//
// It uses the protocol gc-adapter.v1 (docs/adapters.md) and no part of the broker.
package main

import (
	"cmp"
	"context"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
)

func main() {
	st, err := openStore(cmp.Or(os.Getenv("DATA_DIR"), "/data"))
	if err != nil {
		log.Fatal(err)
	}
	client := &adapter.Client{URL: cmp.Or(os.Getenv("BROKER_URL"), "http://broker:8090"), Platform: platform, Token: tokenFile(os.Getenv("GC_TOKEN_FILE"))}
	a := newApp(st, cmp.Or(os.Getenv("GITHUB_API_URL"), "https://api.github.com"))
	a.start, a.stop, a.setOff = brokerRuns(client), brokerStop(client), client.SetOff
	client.Calls, client.Event, client.DoneFile = a.calls(), a.event, filepath.Join(st.dir, "events.json")

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	go a.poll(ctx, 30*time.Second)
	_ = client.Run(ctx)
	a.workers.Wait() // the runs continue at the broker
}

func tokenFile(path string) func() (string, error) {
	return func() (string, error) {
		b, err := os.ReadFile(cmp.Or(path, "/run/secrets/adapter_token"))
		return strings.TrimSpace(string(b)), err
	}
}

// runArgs is a run for app.start. With an id, it continues a run that the broker has.
type runArgs struct {
	body     []byte
	id       string
	pos      runclient.Position
	out, err io.Writer
	started  func(id string)
	leave    <-chan struct{}
}

func brokerRuns(c *adapter.Client) func(runArgs) (runclient.Result, error) {
	return func(r runArgs) (runclient.Result, error) {
		rc, err := c.Runs()
		if err != nil {
			return runclient.Result{}, err
		}
		rc.OnStart, rc.Leave = r.started, r.leave
		if r.id != "" {
			return rc.Resume(strings.NewReader(""), r.out, r.err, r.id, r.pos, nil)
		}
		return rc.Run(strings.NewReader(""), r.out, r.err, "/v1/runs", r.body, nil)
	}
}

func brokerStop(c *adapter.Client) func(string) error {
	return func(id string) error {
		rc, err := c.Runs()
		if err != nil {
			return err
		}
		return rc.Stop(id)
	}
}
