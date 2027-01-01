package main

import (
	"context"
	"encoding/json"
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
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	note := fs.String("json", "", "file with a note about the update as JSON (-: stdin); empty: send no note")
	_ = fs.Parse(args)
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
	resp, err := localDo(ctx, *sock, *base, method, "/api/update", body, 30*time.Second)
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
		Tasks: set("tasks.json"), Onboarding: set("onboarding.json"), Macs: set("macs.json"),
		Helper: set("helper.json"), Sessions: set("sessions.json"), Passkeys: set("passkeys.json"),
		UnlockAttempts: set("unlock-attempts.json"),
	}
	if err := files.Check(); err != nil {
		return fmt.Errorf("check-state: %w", err)
	}
	// onboard.sh reads the number.
	_, err := fmt.Fprintf(out, "The state files are good for this version. Runs in the list: %d\n", files.RunCount())
	return err
}
