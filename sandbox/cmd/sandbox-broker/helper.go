package main

import (
	"context"
	"encoding/json"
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
	if job.Platform == "" {
		_, err = fmt.Fprintln(out, job.Action)
	} else {
		_, err = fmt.Fprintln(out, job.Action, job.Platform)
	}
	return err
}

// helperNote tells the broker about the job. The note comes from stdin (JSON of
// broker.HelperNote).
func helperNote(ctx context.Context, args []string, in io.Reader) error {
	resp, err := askHelper(ctx, "helper-note", args, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(os.Stdout, io.LimitReader(resp.Body, 128))
	return err
}

// askHelper sends GET /api/helper, or POST with a note. The answer has a good status.
func askHelper(ctx context.Context, name string, args []string, note io.Reader) (*http.Response, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	method := http.MethodGet
	if note != nil {
		method = http.MethodPost
	}
	_ = fs.Parse(args)
	// The broker answers in 25 s, also when it has no job, and up to 2 min for a candidate check.
	resp, err := localDo(ctx, *sock, *base, method, "/api/helper", note, 3*time.Minute)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", name, resp.StatusCode)
	}
	return resp, nil
}
