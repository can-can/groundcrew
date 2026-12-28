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
	"path/filepath"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/broker"
)

// updateState prints one line for scripts/onboard.sh with the numbers of the
// runs: "active ending restored back lost". With --json it first gives the
// broker a note about the update.
func updateState(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("update-state", flag.ExitOnError)
	base := fs.String("url", "http://127.0.0.1:8092", "URL of the broker page")
	keyFile := fs.String("key-file", defaultAdminKeyFile, "file with the owner key")
	note := fs.String("json", "", "file with a note about the update as JSON (-: stdin); empty: send no note")
	_ = fs.Parse(args)
	// A server with --admin-open has no key file.
	key, err := broker.ReadAdminKey(*keyFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("update-state: %w", err)
	}
	method, body := http.MethodGet, io.Reader(nil)
	if *note != "" {
		method, body = http.MethodPost, in
		if *note != "-" {
			f, err := os.Open(*note)
			if err != nil {
				return fmt.Errorf("update-state: %w", err)
			}
			defer f.Close()
			body = f
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, method, *base+"/api/update", body)
	if err != nil {
		return err
	}
	if key != "" {
		rq.Header.Set("Authorization", "Bearer "+key)
	}
	rq.Header.Set("X-Broker-Page", "1")
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		return fmt.Errorf("update-state: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("update-state: HTTP %d", resp.StatusCode)
	}
	var v broker.UpdateView
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v); err != nil {
		return fmt.Errorf("update-state: %w", err)
	}
	r := v.Runs
	_, err = fmt.Fprintln(out, r.Active, r.Ending, r.Restored, r.Back, r.Lost)
	return err
}

// checkState reads the state files of the installation, before this version of
// the broker replaces the version that runs. It changes nothing.
func checkState(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("check-state", flag.ExitOnError)
	home := fs.String("home", "/work/home", "dir with the state of the broker (the defaults of serve)")
	_ = fs.Parse(args)
	set := func(name string) string { return filepath.Join(*home, ".settings", name) }
	files := broker.StateFiles{
		Runs: filepath.Join(*home, ".runs", "state.json"), Limits: filepath.Join(*home, ".limits", "state.json"),
		Jobs: filepath.Join(*home, ".jobs", "state.json"), Settings: set("settings.json"),
		Tasks: set("tasks.json"), Onboarding: set("onboarding.json"), Macs: set("macs.json"), Helper: set("helper.json"),
	}
	if err := files.Check(); err != nil {
		return fmt.Errorf("check-state: %w", err)
	}
	// onboard.sh reads the number.
	_, err := fmt.Fprintf(out, "The state files are good for this version. Runs in the list: %d\n", files.RunCount())
	return err
}
