package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/broker"
)

// The setup helper (scripts/lib-helper.sh) has no network. It runs these two commands in
// the container of the broker.

// helperWait waits for a job and prints it as "ACTION PLATFORM". It prints nothing when
// there is no job after some time: the caller then asks again.
func helperWait(ctx context.Context, args []string, out io.Writer) error {
	resp, err := askHelper(ctx, "helper-wait", args, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	var job broker.HelperJob
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&job); err != nil {
		return fmt.Errorf("helper-wait: %w", err)
	}
	_, err = fmt.Fprintln(out, job.Action, job.Platform)
	return err
}

// helperNote tells the broker about the job. The note comes from stdin (JSON of
// broker.HelperNote).
func helperNote(ctx context.Context, args []string, in io.Reader) error {
	resp, err := askHelper(ctx, "helper-note", args, in)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// askHelper sends GET /api/helper, or POST with a note. The answer has a good status.
func askHelper(ctx context.Context, name string, args []string, note io.Reader) (*http.Response, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	base := fs.String("url", "http://127.0.0.1:8092", "URL of the broker page")
	keyFile := fs.String("key-file", defaultAdminKeyFile, "file with the owner key")
	method := http.MethodGet
	if note != nil {
		method = http.MethodPost
	}
	_ = fs.Parse(args)
	// A server with --admin-open has no key file.
	key, err := broker.ReadAdminKey(*keyFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	rq, err := http.NewRequestWithContext(ctx, method, *base+"/api/helper", note)
	if err != nil {
		return nil, err
	}
	if key != "" {
		rq.Header.Set("Authorization", "Bearer "+key)
	}
	rq.Header.Set("X-Broker-Page", "1")
	// The broker answers in 25 s, also when it has no job.
	resp, err := (&http.Client{Timeout: 40 * time.Second}).Do(rq)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", name, resp.StatusCode)
	}
	return resp, nil
}
