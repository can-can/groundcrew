// Command sandbox-broker runs claude for claude-shim in per-key OpenSandbox
// sandboxes (serve).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/broker"
	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

var instanceRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func usage() {
	fmt.Fprintln(os.Stderr, "usage: sandbox-broker serve [flags] | check-secrets [--secrets-dir /run/secrets] | status [--socket path] | portal-link [--socket path] [--qr-only] | approve [--socket path] [CODE] | api [--socket path] [--data JSON|-] METHOD PATH | unlock [--socket path] [--source S] [--init|--passphrase|--passphrase-setup|--recovery] | unlock-status [--socket path] | unlock-host-status [--socket path] [--error E] | unlock-rotate [--socket path] --begin|--commit|--abort | unlock-key [--socket path] | connector-key [--socket path] --get|--next|--set | unlock-finalize [--socket path] | mac-join [--socket path] NAME | platform-off [--url http://127.0.0.1:8090] NAME | platform-state [--socket path] NAME | onboarding [--socket path] [--host-json file] | update-state [--socket path] [--json file] | helper-wait [--socket path] | helper-note [--socket path] | check-state [--home /work/home] | count-runs | health [--url http://127.0.0.1:8090] | version")
	os.Exit(2)
}

// checkSecrets tells if this user can read the secret files (no values).
func checkSecrets(args []string) error {
	fs := flag.NewFlagSet("check-secrets", flag.ExitOnError)
	dir := fs.String("secrets-dir", "/run/secrets", "dir with the broker secret files")
	_ = fs.Parse(args)
	if err := broker.CheckSecrets(*dir, os.Stdout); err != nil {
		return fmt.Errorf("check-secrets: uid %d cannot use all secret files in %s", os.Getuid(), *dir)
	}
	fmt.Printf("check-secrets: uid %d can read all secret files in %s\n", os.Getuid(), *dir)
	return nil
}

// version is the git commit of the build (scripts/build-broker.sh sets it).
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(ctx, os.Args[2:])
	case "status":
		err = status(ctx, os.Args[2:], os.Stdout)
	case "portal-link":
		err = portalLink(ctx, os.Args[2:], os.Stdout)
	case "approve":
		err = approveCmd(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "api":
		err = apiCmd(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "unlock":
		err = unlockCmd(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "unlock-status":
		err = unlockStatusCmd(ctx, os.Args[2:], os.Stdout)
	case "unlock-host-status":
		err = unlockHostStatusCmd(ctx, os.Args[2:])
	case "unlock-rotate":
		err = unlockRotateCmd(ctx, os.Args[2:], os.Stdin)
	case "unlock-key":
		err = unlockKeyCmd(ctx, os.Args[2:], os.Stdout)
	case "connector-key":
		err = connectorKeyCmd(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "unlock-finalize":
		err = unlockFinalizeCmd(ctx, os.Args[2:], os.Stdout)
	case "mac-join":
		err = macJoin(ctx, os.Args[2:], os.Stdout)
	case "platform-off":
		err = platformOff(ctx, os.Args[2:])
	case "platform-state":
		err = platformState(ctx, os.Args[2:], os.Stdout)
	case "onboarding":
		err = onboarding(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "update-state":
		err = updateState(ctx, os.Args[2:], os.Stdin, os.Stdout)
	case "helper-wait":
		err = helperWait(ctx, os.Args[2:], os.Stdout)
	case "helper-note":
		err = helperNote(ctx, os.Args[2:], os.Stdin)
	case "check-state":
		err = checkState(os.Args[2:], os.Stdout)
	case "count-runs":
		err = countRuns(os.Stdin, os.Stdout)
	case "version":
		fmt.Println(version)
	case "health":
		err = health(ctx, os.Args[2:])
	case "check-secrets":
		err = checkSecrets(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		log.Fatal(err)
	}
}

// status prints the data of the broker page as JSON (it has no tokens).
func status(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	_ = fs.Parse(args)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodGet, "/api/state", nil, 30*time.Second)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status: HTTP %d", resp.StatusCode)
	}
	_, err = io.Copy(out, resp.Body)
	return err
}

// portalLink prints a one-time link to the broker page. With --qr-only it
// prints a terminal QR code for a phone if the portal is reachable from the
// network (or nothing when local-only).
func portalLink(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("portal-link", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	qrOnly := fs.Bool("qr-only", false, "print a terminal QR code for a phone instead of the local link")
	_ = fs.Parse(args)
	var body io.Reader
	if *qrOnly {
		body = strings.NewReader(`{"qr_only":true}`)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodPost, "/api/link", body, 30*time.Second)
	if err != nil {
		return fmt.Errorf("portal-link: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("portal-link: HTTP %d", resp.StatusCode)
	}
	var answer struct {
		URL     string `json:"url"`
		Address string `json:"address"`
		QRText  string `json:"qr_text"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&answer); err != nil {
		return errors.New("portal-link: the answer of the broker was not valid JSON")
	}
	if *qrOnly {
		if answer.QRText == "" {
			return nil
		}
		_, err = fmt.Fprintf(out, "Phone: scan this code (one time, 30 minutes):\n%s%s\n", answer.QRText, answer.Address)
		return err
	}
	if answer.URL == "" {
		return errors.New("portal-link: the answer of the broker has no URL")
	}
	_, err = fmt.Fprintln(out, answer.URL)
	return err
}

// macJoin prints a new join command for a Mac that the owner added in the
// portal.
func macJoin(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("mac-join", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: sandbox-broker mac-join [--socket path] [--url URL] NAME")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodPost, "/api/macs/"+url.PathEscape(fs.Arg(0))+"/code", nil, 30*time.Second)
	if err != nil {
		return fmt.Errorf("mac-join: %w", err)
	}
	defer resp.Body.Close()
	var answer struct {
		Command string `json:"command"`
		Error   string `json:"error"`
	}
	bad := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&answer)
	switch {
	case resp.StatusCode != http.StatusOK:
		if answer.Error != "" {
			return fmt.Errorf("mac-join: HTTP %d: %s", resp.StatusCode, answer.Error)
		}
		return fmt.Errorf("mac-join: HTTP %d", resp.StatusCode)
	case bad != nil || answer.Command == "":
		return errors.New("mac-join: the answer of the broker has no command")
	}
	_, err = fmt.Fprintln(out, answer.Command)
	return err
}

// platformOff tells the broker that the person removes the adapter of a platform.
func platformOff(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("platform-off", flag.ExitOnError)
	base := fs.String("url", "http://127.0.0.1:8090", "URL of the run API")
	tokens := fs.String("adapter-token-dir", "/run/gc-adapters", "dir with the token of the adapter in memory")
	dir := fs.String("secrets-dir", "/run/secrets", "dir with the token of an adapter of an older version")
	_ = fs.Parse(args)
	name := fs.Arg(0)
	if fs.NArg() != 1 || !key.ValidPlatform(name) {
		return errors.New("usage: sandbox-broker platform-off [--url URL] [--secrets-dir dir] NAME")
	}
	c := adapter.Client{URL: *base, Platform: name, Token: func() (string, error) {
		b, err := os.ReadFile(filepath.Join(*tokens, name, "token"))
		if errors.Is(err, os.ErrNotExist) {
			b, err = os.ReadFile(filepath.Join(*dir, "adapter_"+name+"_token"))
		}
		return strings.TrimSpace(string(b)), err
	}}
	return c.SetOff(ctx, true)
}

// platformState prints "connected" or "away" for the adapter of a platform. The update
// reads it.
func platformState(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("platform-state", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	_ = fs.Parse(args)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, http.MethodGet, "/api/platforms", nil, 30*time.Second)
	if err != nil {
		return fmt.Errorf("platform-state: %w", err)
	}
	defer resp.Body.Close()
	var list []broker.PlatformView
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("platform-state: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&list); err != nil {
		return fmt.Errorf("platform-state: %w", err)
	}
	for _, p := range list {
		if p.Name != fs.Arg(0) {
			continue
		}
		state := "away"
		if p.Connected {
			state = "connected"
		}
		_, err := fmt.Fprintln(out, state)
		return err
	}
	return fmt.Errorf("platform-state: there is no platform %q", fs.Arg(0))
}

// onboarding prints the state of the onboarding steps as JSON. With
// --host-json it first gives the broker the checks of the Docker host.
func onboarding(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("onboarding", flag.ExitOnError)
	sock := fs.String("socket", defaultAdminSocket, "Unix socket of the local broker channel")
	base := fs.String("url", "", "URL of the broker page (empty: use --socket)")
	hostJSON := fs.String("host-json", "", "file with the checks of the Docker host as JSON (-: stdin); empty: send no checks")
	_ = fs.Parse(args)
	method, path := http.MethodGet, "/api/onboarding"
	var body io.Reader
	if *hostJSON != "" {
		method, path = http.MethodPost, "/api/onboarding/host"
		body = in
		if *hostJSON != "-" {
			f, err := os.Open(*hostJSON)
			if err != nil {
				return fmt.Errorf("onboarding: %w", err)
			}
			defer f.Close()
			body = f
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := localDo(ctx, *sock, *base, method, path, body, 30*time.Second)
	if err != nil {
		return fmt.Errorf("onboarding: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var answer struct {
			Error string `json:"error"`
		}
		// An answer with no good JSON has no text to show.
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&answer) != nil || answer.Error == "" {
			return fmt.Errorf("onboarding: HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("onboarding: HTTP %d: %s", resp.StatusCode, answer.Error)
	}
	_, err = io.Copy(out, resp.Body)
	return err
}

// countRuns reads the JSON of the subcommand status and prints the number of
// runs in all sandboxes. It does not count the macOS jobs: they continue
// through a broker start.
func countRuns(in io.Reader, out io.Writer) error {
	b, err := io.ReadAll(in)
	if err != nil {
		return fmt.Errorf("count-runs: %w", err)
	}
	var st struct {
		Sandboxes []struct {
			Runs []json.RawMessage `json:"runs"`
		} `json:"sandboxes"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("count-runs: the input is not the JSON of the subcommand status: %w", err)
	}
	// nil: the list is not in the input. An empty list is not nil.
	if st.Sandboxes == nil {
		return errors.New("count-runs: the input has no list of sandboxes")
	}
	n := 0
	for _, s := range st.Sandboxes {
		if s.Runs == nil {
			return errors.New("count-runs: a sandbox in the input has no list of runs")
		}
		n += len(s.Runs)
	}
	_, err = fmt.Fprintln(out, n)
	return err
}

// health asks the run API if the broker answers. The image has no shell and
// no curl, so the container health check runs this command.
func health(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("health", flag.ExitOnError)
	base := fs.String("url", "http://127.0.0.1:8090", "URL of the run API")
	_ = fs.Parse(args)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, *base+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		return fmt.Errorf("health: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health: HTTP %d", resp.StatusCode)
	}
	return nil
}

// splitList splits a comma-separated list and drops empty items.
func splitList(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
}

// defaultManagedLogins is the default of --managed-logins: the broker keeps the
// Grok and the Codex login, and lets the program renew it in time.
const defaultManagedLogins = "grok,codex"

// parseManagedLogins checks the --managed-logins list. Empty gives no program.
func parseManagedLogins(v string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		if p != "grok" && p != "codex" {
			return nil, fmt.Errorf("unknown program %q (use grok or codex)", p)
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

// loginLoop does one login pass at once, then one each interval, until ctx
// ends. A pass renews the due logins (tick), then writes them into the key
// homes and VMs (sync). The callers log the errors; no error stops the loop.
func loginLoop(ctx context.Context, interval time.Duration, tick func(context.Context), sync func()) {
	tick(ctx)
	sync()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick(ctx)
			sync()
		}
	}
}

func serve(ctx context.Context, args []string) error {
	stopJobs := func() {} // set when the job service is on
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", ":8090", "listen address")
	tokenFile := fs.String("token-file", "/run/gc-cli/broker_token", "file with the X-GC-Token value of the command groundcrew; the broker waits for it at the start")
	osURL := fs.String("opensandbox-url", "http://opensandbox-server:8080/v1", "OpenSandbox lifecycle API base URL")
	osKeyFile := fs.String("opensandbox-key-file", "", "file with the API key of OpenSandbox; the broker waits for it at the start (empty: the key is in env OPENSANDBOX_SERVER_API_KEY)")
	image := fs.String("image", "groundcrew-sandbox:dev", "sandbox image")
	imageRev := fs.String("image-rev", "", "ID of the sandbox image content (scripts/build-sandbox.sh writes it); a new value makes the old sandboxes stale")
	secrets := fs.String("secrets-dir", "/run/secrets", "dir with claude_oauth_token, gh_pat_<agent-slug> and gh_pat")
	homeRoot := fs.String("home-root", "/work/home", "broker path of the key home volume")
	adapterTokens := fs.String("adapter-token-dir", "/run/gc-adapters", "dir with <platform>/token of each adapter, only in memory")
	adaptersDir := fs.String("adapters-dir", "/adapters", "dir with <platform>/manifest.json of each task platform that has an adapter")
	workRoot := fs.String("work-root", "/work", "work volume root")
	volume := fs.String("volume", "groundcrew-work", "work volume claimName")
	homeVolume := fs.String("home-volume", "groundcrew-key-homes", "key home volume claimName")
	instance := fs.String("instance", "main", "gc.instance metadata value; the broker manages only sandboxes with this value")
	cpu := fs.String("cpu", "2", "sandbox CPU limit")
	mem := fs.String("memory", "4Gi", "sandbox memory limit")
	uid := fs.Int("sandbox-uid", 1000, "owner uid of key home dirs (execd uid in the sandbox image)")
	gid := fs.Int("sandbox-gid", 1000, "owner gid of key home dirs")
	gcInterval := fs.Duration("gc-interval", 10*time.Minute, "clean-up loop interval")
	idleStop := fs.Duration("idle-stop", broker.DefaultIdleStop, "pause a sandbox with no run for this long")
	cleanStale := fs.Bool("clean-stale-env", true, "remove all run env files under --home-root at startup (set false for a second broker next to a live one)")
	tartHosts := fs.String("tart-hosts", os.Getenv("GC_MACOS_HOSTS"), "the Macs with Tart for macOS jobs, by name: mac1,mac2 (empty: no macOS jobs). Each Mac runs the host agent gc-host. The first Mac keeps --tart-state-dir; the others use <state-dir>/<name>")
	tartHostMem := fs.String("tart-host-memory-mb", os.Getenv("GC_MACOS_HOST_MEMORY_MB"), "issue VM memory per host: name=MB,name=MB (default --tart-memory-mb)")
	// Host agents (gc-host on each Mac) connect to this listener. The
	// defaults of the macOS flags come from the environment: compose.yml has the
	// ones of the listener. compose.macos.yml, the old way to add Macs, has the
	// others, with no copy of the command.
	hostsListen := fs.String("hosts-listen", os.Getenv("GC_HOSTS_LISTEN"), "TLS listen address for the Macs (empty: off). It is open only while there is a Mac or an open join code")
	hostsPort := fs.Int("hosts-port", envInt("GC_MACOS_PORT", 8093), "port of the Docker host that goes to --hosts-listen, for the join command of a Mac")
	joinFiles := fs.String("join-files", "/usr/local/lib/groundcrew", "dir with the files that a Mac gets when it joins: join.sh, install-host-agent.sh, gc-host and the folder sample")
	hostsCert := fs.String("hosts-cert", os.Getenv("GC_HOSTS_CERT"), "certificate file of --hosts-listen (default <secrets>/hosts_cert.pem). When it is not there, the broker makes a certificate in <login-store>/hosts one time")
	hostsKey := fs.String("hosts-key", os.Getenv("GC_HOSTS_KEY"), "key file of --hosts-listen (default <secrets>/hosts_key.pem)")
	hostsTokens := fs.String("hosts-tokens", os.Getenv("GC_HOSTS_TOKENS"), "file with one line \"name sha256\" for each Mac (default <secrets>/hosts_tokens)")
	tartHostJobs := fs.String("tart-host-jobs", os.Getenv("GC_MACOS_HOST_JOBS"), "macOS jobs at the same time in one build VM of a Mac: name=N,name=N with N from 1 to 4 (default 1). Only the jobs of one agent, for different issues, run together")
	tartHostPlans := fs.String("tart-host-plans", os.Getenv("GC_MACOS_HOST_PLANS"), "test plans (macos-run test) at the same time in one build VM of a Mac: name=N,name=N with N from 1 to 4 (default 1). Only the plans of one agent, for different issues, run together")
	testLanes := fs.String("test-lanes", os.Getenv("GC_MACOS_TEST_LANES"), "devices of one test plan at the same time: name=N,name=N with N 1 or 2 (default 1)")
	testRunner := fs.String("test-runner", "/usr/local/lib/groundcrew/gc-test", "the program gc-test for macOS, which runs the test plans in the build VMs")
	tartCPU := fs.Int("tart-cpu", envInt("GC_MACOS_VM_CPU", 4), "CPUs of an issue VM")
	tartMem := fs.Int("tart-memory-mb", envInt("GC_MACOS_VM_MEMORY_MB", 8192), "memory of an issue VM in MB")
	tartDisk := fs.Int("tart-disk-gb", envInt("GC_MACOS_VM_DISK_GB", 0), "disk of a new build VM in GB (0: the size of the base image). Tart only makes a disk bigger")
	tartHostDisk := fs.String("tart-host-disk-gb", os.Getenv("GC_MACOS_HOST_DISK_GB"), "disk of a new build VM per host: name=GB,name=GB (default --tart-disk-gb)")
	tartState := fs.String("tart-state-dir", "/work/home/.tart", "dir for the key file of each issue VM (read-write)")
	jobsListen := fs.String("jobs-listen", ":8091", "listen address of the macOS job API (reached by sandboxes through sandbox-relay)")
	jobsURL := fs.String("jobs-url", "", "GC_JOBS_URL in the sandboxes (the job relay); empty: no macOS jobs")
	jobAgents := fs.String("macos-job-agents", os.Getenv("GC_MACOS_JOB_AGENTS"), "comma-separated agent names whose sandbox runs can send macOS jobs")
	audioAgents := fs.String("audio-agents", "", "comma-separated agent IDs (or all) that can make audio with ElevenLabs (key in the file elevenlabs_api_key of --secrets-dir, or in env ELEVEN_LABS_APIKEY); empty: no audio")
	audioVoice := fs.String("audio-voice", os.Getenv("GC_AUDIO_VOICE"), "ElevenLabs voice ID of each spoken line (empty: the voice Jessica, that each ElevenLabs account has)")
	jobsState := fs.String("jobs-state-dir", "/work/home/.jobs", "dir for the macOS job queue, the jobs that run and their patches, so they continue after a broker start (empty: the jobs end when the broker stops)")
	audioState := fs.String("audio-state-file", "/work/home/.audio/usage.json", "file with the audio use of each issue")
	mobbinAgents := fs.String("mobbin-agents", "", "comma-separated agent IDs that can search Mobbin (the owner signs in on the broker page); empty: no Mobbin")
	connectorURL := fs.String("connector-url", "", "URL of the owner's OpenConnector, for example http://host.docker.internal:3300; empty: no connector for the agents")
	connectorTokenFile := fs.String("connector-token-file", "/run/gc-connector/runtime_token", "file with the runtime token of the connector; no sandbox gets it")
	githubProxyAgents := fs.String("github-proxy-agents", "", "comma-separated agent IDs (or all) whose sandboxes get no GitHub token: gh and git go through the GitHub proxy of the broker on the job API address; empty: every sandbox gets the token")
	connectorAdminTokenFile := fs.String("connector-admin-token-file", "/run/gc-connector/admin_token", "file with the admin token of the connector, for the page Tools of the portal; no sandbox gets it")
	connectorStateFile := fs.String("connector-state-file", "/work/home/.connectors/state.json", "file with the write rules of the owner and the log of the actions that agents ran")
	settingsFile := fs.String("settings-file", "/work/home/.settings/settings.json", "file with the settings that the owner changes in the portal")
	checkFile := fs.String("check-file", "/work/home/.settings/program-check.json", "file with the result of the last daily check of the programs")
	onboardingFile := fs.String("onboarding-file", "/work/home/.settings/onboarding.json", "file with the state of the onboarding steps: the checks of the Docker host and the result of the first run")
	updateFile := fs.String("update-file", "/work/home/.settings/update.json", "file with the result of the last update (scripts/onboard.sh update)")
	helperFile := fs.String("helper-file", "/work/home/.settings/helper.json", "file with the last job of the setup helper (scripts/lib-helper.sh)")
	macsFile := fs.String("macs-file", "/work/home/.settings/macs.json", "file with the Macs that the owner adds in the portal, with their limits and the agents that can send jobs")
	tasksFile := fs.String("tasks-file", "/work/home/.settings/tasks.json", "file with the history of the last tasks of the page")
	sessionsFile := fs.String("sessions-file", "/work/home/.settings/sessions.json", "file with the browsers that are signed in to the portal: for each one a SHA-256 of its session, no value that signs in (empty: a new start of the broker signs each browser out)")
	ownAgentsFile := fs.String("own-agents-file", "/work/home/.settings/own-agents.json", "file with the own agents of the owner, which call the broker from their own computer: for each one a SHA-256 of its token and its rights (empty: kept in memory only)")
	remoteFile := fs.String("remote-entry-file", "/work/home/.settings/remote-entry.json", "file with the switch and the public address of the remote entry, with no secret (empty: kept in memory only)")
	remoteAgentsFile := fs.String("remote-agents-file", "/work/home/.settings/remote-agents.json", "file with the remote agents, which call the remote entry from the internet: for each one a SHA-256 of its key and its rights (empty: kept in memory only)")
	remoteListen := fs.String("remote-listen", ":8094", "listen address of the remote entry. It is open only while the owner has the switch on")
	tunnelTokenFile := fs.String("tunnel-token-file", "/run/gc-tunnel/token", "file in memory where the broker writes the key of the tunnel for cloudflared, while the remote entry is open")
	passkeysFile := fs.String("passkeys-file", "/work/home/.settings/passkeys.json", "file with the WebAuthn passkey public keys of the portal (empty: kept in memory only)")
	portalBind := fs.String("portal-bind", os.Getenv("GC_BIND_ADDR"), "bind address of the portal port on the Docker host (default: $GC_BIND_ADDR)")
	portalPort := fs.Int("portal-port", envInt("GC_PAGE_PORT", 3200), "port of the portal on the Docker host (default: $GC_PAGE_PORT)")
	oneContainer := fs.Bool("one-container", os.Getenv("GC_ONE_CONTAINER") == "1", "Groundcrew runs in a single container whose ports come from docker run")
	connectorAgents := fs.String("connector-agents", "", "comma-separated agent IDs (or all) that can use the connector through the broker; empty: none")
	webfetchAgents := fs.String("webfetch-agents", "", "comma-separated agent IDs (or all) that can read public web pages through the broker (web-fetch in the sandbox); empty: no web fetch")
	artifactsURL := fs.String("artifacts-url", "", "URL of the service with Open Artifacts, for example http://artifacts:4801; empty: no artifacts")
	artifactsInfo := fs.String("artifacts-info-file", "/run/gc-artifacts/daemon.json", "file that Open Artifacts writes at its start; it has its port and token; no sandbox gets it")
	artifactsAgents := fs.String("artifacts-agents", "", "comma-separated agent IDs (or all) that can make artifacts; empty: none")
	artifactsPageURL := fs.String("artifacts-page-url", "http://localhost:3200", "URL of the artifacts in a browser on this computer: the port of the portal, and the host name must be localhost")
	command := fs.String("command", "", "how a person calls the command groundcrew on the Docker host, for the texts of the page (empty: the scripts of the repository folder)")
	pageURL := fs.String("page-url", "http://localhost:3200", "URL of the broker page in a browser on this computer; Mobbin sends the owner back to it")
	testAgents := fs.String("test-account-agents", "", "comma-separated agent IDs whose macOS jobs can use a test account (name=token,name=token in env GC_TEST_ACCOUNTS); empty: none")
	loginStore := fs.String("login-store", "/var/lib/gc-logins", "dir where the broker keeps the managed logins (broker only; no sandbox or VM can read it)")
	secretStore := fs.String("secret-store", "", "dir of the built-in secret store: the sign-ins and the tokens of the owner, one encrypted file for each (broker only); empty: <login-store>/store")
	storeKeyFile := fs.String("store-key-file", "", "file with the key of the built-in secret store, 64 hex characters (legacy disk key); empty: <secrets-dir>/store_key")
	keyMemDir := fs.String("key-mem-dir", "", "RAM-only tmpfs noswap dir where the broker keeps store_key across broker restarts (for example /run/gc-keys)")
	connectorKeyFile := fs.String("connector-key-file", "", "RAM-only tmpfs noswap file where the broker writes the OpenConnector encryption key (for example /run/gc-connector/encryption_key)")
	unlockAttemptsFile := fs.String("unlock-attempts-file", "/work/home/.settings/unlock-attempts.json", "file with wrong passphrase attempt counts and lockout times")
	managedLogins := fs.String("managed-logins", defaultManagedLogins, "comma-separated programs whose login the broker keeps and renews in time: grok, codex (empty: none)")
	backupStatusFile := fs.String("backup-status-file", os.Getenv("GC_BACKUP_STATUS_FILE"), "status file of the backup container, for the broker page (default: $GC_BACKUP_STATUS_FILE); empty: no backup lines")
	adminListen := fs.String("admin-listen", "", "listen address of the broker page; empty: no page")
	adminSocket := fs.String("admin-socket", defaultAdminSocket, "Unix socket path for local owner commands inside the broker container (empty: off)")
	adminOpen := fs.Bool("admin-open", false, "no sign-in on the broker page: each person who can reach the page port has full control")
	runsFile := fs.String("runs-file", "/work/home/.runs/state.json", "file with the active runs, so they continue after a broker start (empty: the runs end when the broker stops)")
	limitsFile := fs.String("limits-file", "/work/home/.limits/state.json", "file with the programs that are at their usage limit and the tasks that wait")
	_ = fs.Parse(args)

	logRing := &broker.LogRing{}
	if *adminListen != "" {
		log.SetOutput(io.MultiWriter(os.Stderr, logRing))
	}
	if !instanceRe.MatchString(*instance) {
		return fmt.Errorf("--instance %q must be 1-63 chars of [a-z0-9-], starting and ending alphanumeric", *instance)
	}
	token, err := broker.WaitToken(ctx, *tokenFile, tokenWait)
	if err != nil {
		return fmt.Errorf("the token of the broker (the service key-holder makes it): %w", err)
	}
	apiKey := os.Getenv("OPENSANDBOX_SERVER_API_KEY")
	if *osKeyFile != "" {
		if apiKey, err = broker.WaitToken(ctx, *osKeyFile, tokenWait); err != nil {
			return fmt.Errorf("the API key of OpenSandbox (the service key-holder makes it): %w", err)
		}
	}
	if apiKey == "" {
		return fmt.Errorf("--opensandbox-key-file and OPENSANDBOX_SERVER_API_KEY are empty")
	}
	progs, err := parseManagedLogins(*managedLogins)
	if err != nil {
		return fmt.Errorf("--managed-logins: %w", err)
	}
	store, lockSvc, err := openLockedSecretStore(ctx, *secretStore, *storeKeyFile, *keyMemDir, *connectorKeyFile, *unlockAttemptsFile, *secrets, *loginStore, progs)
	if err != nil {
		return err
	}
	web := &servers{ctx: ctx}
	adapters := &broker.Adapters{ManifestDir: *adaptersDir, TokenDir: *adapterTokens, SecretsDir: *secrets, Key: lockSvc.AdapterKey, Dir: filepath.Join(*homeRoot, ".adapters"), Stopping: ctx.Done()}
	ownAgents := &broker.OwnAgents{File: *ownAgentsFile}
	platforms := broker.NewPlatforms(append(adapters.Load(), ownAgents.Platform(*workRoot))...)
	platforms.Adapters = adapters
	client := broker.NewClient(*osURL, apiKey)
	client.HTTP = &http.Client{Timeout: 5 * time.Minute}
	client.ControlKey = lockSvc.ControlKey
	m := broker.NewManager(client, broker.Config{
		Image: *image, ImageRev: *imageRev, Relay: platforms.Relay, ToolsVolume: platforms.ToolsVolume, SecretsDir: *secrets, LoginStore: *loginStore, HomeRoot: *homeRoot,
		WorkRoot: *workRoot, Volume: *volume, HomeVolume: *homeVolume, Instance: *instance, CPU: *cpu, Memory: *mem,
		SandboxUID: *uid, SandboxGID: *gid, JobsURL: *jobsURL,
		RunsFile: *runsFile,
	})
	m.Store, m.ControlKey = store, lockSvc.ControlKey
	var logins *broker.LoginService
	if len(progs) > 0 {
		logins = broker.NewLoginService(*loginStore, *secrets, progs)
		logins.UseStore(store)
		logins.Renew = m.RenewLogin
		m.Logins = logins
		lockSvc.Logins = logins
		log.Printf("managed logins: %s, store %s", strings.Join(progs, ","), *loginStore)
	}
	if !*cleanStale {
		log.Printf("clean-stale-env=false: run env files of other brokers are kept")
	} else if err := m.CleanStaleEnv(); err != nil {
		return fmt.Errorf("remove stale env files: %w", err)
	}
	if err := m.RebuildAtStart(ctx); err != nil {
		return fmt.Errorf("rebuild key table: %w", err)
	}
	// The first sync uses no network: it writes the logins that are in the store.
	syncHomes := func() {
		if lockSvc.Locked() {
			return
		}
		_, err := m.SyncHomeLogins()
		if err = errors.Join(err, m.SyncRunLogins(ctx)); err != nil {
			logins.LogOnce("home-sync", err.Error())
		} else {
			logins.ClearLog("home-sync")
		}
	}
	if logins != nil {
		logins.OnRenewed = syncHomes
		syncHomes()
	}
	gc := broker.NewGC(m, platforms, *idleStop)
	cleanUps := []func(context.Context, time.Time) error{gc.Tick}
	var runs broker.RunService = m
	macs, err := broker.ParseTartHosts(*tartHosts)
	if err != nil {
		return err
	}
	hostMem, err := broker.ParseHostInts(*tartHostMem)
	if err != nil {
		return fmt.Errorf("--tart-host-memory-mb: %w", err)
	}
	hostJobs, err := broker.ParseHostInts(*tartHostJobs)
	if err != nil {
		return fmt.Errorf("--tart-host-jobs: %w", err)
	}
	hostPlans, err := hostLimits("--tart-host-plans", *tartHostPlans, macs, broker.MaxHostPlans)
	if err != nil {
		return err
	}
	hostLanes, err := hostLimits("--test-lanes", *testLanes, macs, broker.MaxHostLanes)
	if err != nil {
		return err
	}
	hostDisk, err := broker.ParseHostInts(*tartHostDisk)
	if err != nil {
		return fmt.Errorf("--tart-host-disk-gb: %w", err)
	}
	for name, gb := range hostDisk {
		if gb < 20 || gb > 4000 {
			return fmt.Errorf("--tart-host-disk-gb: %s=%d is not from 20 to 4000", name, gb)
		}
	}
	if *tartDisk != 0 && (*tartDisk < 20 || *tartDisk > 4000) {
		return fmt.Errorf("--tart-disk-gb: %d is not 0 or from 20 to 4000", *tartDisk)
	}
	for name, n := range hostJobs {
		if !slices.Contains(macs, name) {
			return fmt.Errorf("--tart-host-jobs: %q is not a Mac of --tart-hosts", name)
		}
		if n > broker.MaxHostJobs {
			return fmt.Errorf("--tart-host-jobs: %s=%d is more than the limit %d", name, n, broker.MaxHostJobs)
		}
	}
	link, err := hostLink(macs, *hostsListen, *hostsTokens, *secrets)
	if err != nil {
		return err
	}
	if link == nil { // no Mac in .env
		link = &hostlink.Server{}
	}
	// The Macs of .env, and the Macs that the owner added in the portal.
	pool := &broker.TartPool{}
	macSvc := &broker.MacService{Env: envMacs(macs, hostMem, hostDisk, hostJobs, hostPlans, hostLanes), EnvAgents: strings.Split(*jobAgents, ","), Default: broker.MacSettings{CPU: *tartCPU, MemoryMB: *tartMem, DiskGB: *tartDisk},
		Store: &broker.MacStore{File: *macsFile}, Pool: pool, Link: link, StateDir: *tartState,
		Platforms: platforms, IdleStop: *idleStop, CleanEvery: *gcInterval}
	macSvc.Start(ctx)
	cleanUps = append(cleanUps, macSvc.CleanUp)
	if len(pool.Macs()) == 0 {
		log.Printf("macOS jobs off: there is no Mac")
	}
	join := &broker.MacJoin{Macs: macSvc, Listen: *hostsListen, Port: *hostsPort, Files: *joinFiles, CertDir: filepath.Join(*loginStore, "hosts"), Secrets: store,
		CertFile: orDefault(*hostsCert, filepath.Join(*secrets, "hosts_cert.pem")), KeyFile: orDefault(*hostsKey, filepath.Join(*secrets, "hosts_key.pem"))}
	if logins != nil {
		// The first pass (seed, renewal, sync) runs at once, in the
		// background, so the listener does not wait for the network.
		go loginLoop(ctx, time.Minute, func(lctx context.Context) {
			if lockSvc.Locked() {
				return
			}
			logins.Tick(lctx)
		}, syncHomes)
	}
	usage := &broker.UsageService{Ask: m.AskUsage}
	settings := &broker.SettingsService{File: *settingsFile, BrokerVersion: version, OpenSandboxURL: *osURL, ConnectorURL: *connectorURL}
	m.ExtraHosts = settings.ExtraHosts
	settings.Check = &broker.ProgramCheck{M: m, File: *checkFile, Locked: lockSvc.Locked}
	admin := &broker.Admin{M: m, Pool: pool, Logins: logins, Lock: lockSvc, Log: logRing, Version: version, Commands: broker.NewCommands(*command, version), Usage: usage, BackupStatusFile: *backupStatusFile,
		Platforms: platforms,
		PageURL:   strings.TrimRight(*pageURL, "/"),
		CleanUp: func(ctx context.Context) error {
			var errs []error
			for _, f := range cleanUps {
				errs = append(errs, f(ctx, time.Now()))
			}
			return errors.Join(errs...)
		}}
	lockSvc.Platforms = platforms
	lockSvc.Commands = admin.Commands
	admin.Settings = settings
	admin.Sessions = &broker.PageSessions{File: *sessionsFile}
	admin.Passkeys = &broker.PasskeyStore{File: *passkeysFile}
	admin.PortalBind = *portalBind
	admin.PortalPort = *portalPort
	admin.OneContainer = *oneContainer
	// The runs of the page go to the run API of this broker.
	_, port, err := net.SplitHostPort(*listen)
	if err != nil {
		return fmt.Errorf("--listen: %w", err)
	}
	admin.PageRuns = &broker.PageRuns{BrokerURL: "http://127.0.0.1:" + port, Token: token, WorkRoot: *workRoot, File: *tasksFile, Ctx: ctx, DropSandboxes: m.DropSandboxes}
	m.GitHubUser = &broker.GitHubCheck{}
	// The file comes before the first question about the accounts: they are read one time.
	m.Code.File = filepath.Join(filepath.Dir(*onboardingFile), "code-accounts.json")
	if !lockSvc.Locked() {
		m.ReadGitHubUser()
	}
	admin.Onboarding = &broker.OnboardingService{File: *onboardingFile, A: admin, Store: m.Store, GitHub: m.GitHubUser, Runs: admin.PageRuns,
		// The files (.env and secrets/) set up the Macs, or the page does.
		HasMac: func() bool { return len(macs) > 0 }}
	m.Ready, m.Missing, admin.PageRuns.Ready = admin.Onboarding.Ready, admin.Onboarding.Missing, admin.Onboarding.Ready
	adapters.Removed, adapters.Connected = admin.Onboarding.ForgetPart, admin.ReadPlatformPage
	sample, err := broker.LoadMacSample(filepath.Join(*joinFiles, "sample"))
	if err != nil {
		log.Printf("the check of a new Mac cannot run the sample test: %v", err)
	}
	check := &broker.MacCheck{O: admin.Onboarding, Macs: macSvc, Link: link, Sample: sample, Dir: filepath.Join(filepath.Dir(*onboardingFile), "mac-checks")}
	macSvc.Changed = func() {
		check.Sync()
		adapters.SkillsChanged() // the agents that get the skills macos-run and linux-run
	}
	admin.MacCheck = check
	admin.Onboarding.MacSteps, admin.Onboarding.MacPart, admin.Onboarding.MacOnPage = check.Steps, check.Part, check.Listed
	admin.MacJoin = join
	join.Addresses = admin.Onboarding.HostAddresses
	join.Start(ctx)
	// The runs that were active when the last broker stopped.
	var restored []broker.Run
	var gone []string // runs whose sandbox is not there
	if *jobsURL != "" {
		// The sandbox API (web fetch, connector, GitHub proxy) needs no Mac.
		// With no Mac, the pool is empty and no macOS job gets a VM.
		tokens, bad := broker.ParseTestAccounts(os.Getenv("GC_TEST_ACCOUNTS"))
		log.Printf("test accounts: %q, agents %q, entries with a fault: %d", slices.Sorted(maps.Keys(tokens)), *testAgents, bad)
		jobs := &broker.JobService{Pool: pool, TestAccounts: &broker.TestAccounts{Tokens: tokens, Agents: splitList(*testAgents)}, Platforms: platforms,
			StateDir: *jobsState, GHToken: m.GHTokenFor, WorkRoot: *workRoot}
		if r, err := broker.LoadTestRunner(*testRunner); err != nil {
			log.Printf("test plans are off: %v", err)
		} else {
			jobs.Runner = r
		}
		check.Jobs, jobs.Passed = jobs, check.JobPassed
		// The jobs from before this start: the queue, and the jobs that
		// continued in their build VMs.
		jobs.Restore(ctx)
		check.Start(ctx) // before the first job: a new Mac with no image gets none
		go jobs.Run(ctx)
		stopJobs = func() { jobs.Stop(8 * time.Second) }
		m.Jobs, m.JobAgents, m.LinuxJobAgents = jobs, macSvc.CanSendJobs, macSvc.CanSendLinuxJobs
		if *audioVoice != "" && !broker.ValidVoiceID(*audioVoice) {
			log.Fatal("--audio-voice (GC_AUDIO_VOICE) is not an ElevenLabs voice ID: 8 to 64 letters and digits")
		}
		audioKey := strings.TrimSpace(os.Getenv("ELEVEN_LABS_APIKEY"))
		audio := &broker.AudioService{Jobs: jobs, APIKey: audioKey, Store: store,
			Agents: splitList(*audioAgents), StateFile: *audioState, VoiceID: *audioVoice}
		mobbin := &broker.MobbinService{Jobs: jobs, Agents: splitList(*mobbinAgents), Store: store, PageURL: strings.TrimRight(*pageURL, "/")}
		admin.Jobs, admin.Audio, admin.Mobbin = jobs, audio, mobbin
		if !lockSvc.Locked() {
			mobbin.Load()
		}
		log.Printf("mobbin: on %t, agents %q", mobbin.On(), *mobbinAgents)
		log.Printf("audio: on %t, agents %q", audio.On(), *audioAgents)
		webfetch := &broker.WebFetchService{Jobs: jobs, Agents: splitList(*webfetchAgents)}
		log.Printf("webfetch: on %t, agents %q", webfetch.On(), *webfetchAgents)
		connector := &broker.ConnectorService{Jobs: jobs, Agents: splitList(*connectorAgents), BaseURL: *connectorURL, TokenFile: *connectorTokenFile}
		// The page Tools, the write rule and the call log need the admin
		// token of the connector. With no such file, agents use the connector
		// as before and the page Tools connects nothing.
		if fi, err := os.Stat(*connectorAdminTokenFile); err == nil && fi.Size() > 0 && *connectorURL != "" {
			admin.Connectors = &broker.ConnectorAdmin{BaseURL: *connectorURL, AdminTokenFile: *connectorAdminTokenFile, PageURL: strings.TrimRight(*pageURL, "/"), StateFile: *connectorStateFile}
			connector.Admin = admin.Connectors
		}
		log.Printf("connectors page: on %t", admin.Connectors.On())
		log.Printf("connector: on %t, URL %q, agents %q", connector.On(), *connectorURL, *connectorAgents)
		var ghProxy *broker.GitHubProxy
		if ids := splitList(*githubProxyAgents); len(ids) > 0 {
			var err error
			if ghProxy, err = broker.NewGitHubProxy(store); err != nil {
				return fmt.Errorf("GitHub proxy: %w", err)
			}
			m.GitHub, m.GitHubAgents = ghProxy, broker.GitHubProxyAgents(ids)
		}
		log.Printf("github proxy: on %t, agents %q", ghProxy != nil, *githubProxyAgents)
		artifacts := &broker.ArtifactService{Jobs: jobs, Agents: splitList(*artifactsAgents), URL: *artifactsURL, InfoFile: *artifactsInfo, WorkRoot: *workRoot,
			PageURL: strings.TrimRight(*artifactsPageURL, "/"), Active: m.HasRun, StartTask: admin.PageRuns.Start, Platforms: platforms}
		log.Printf("artifacts: on %t, agents %q", artifacts.On(), *artifactsAgents)
		if artifacts.On() {
			m.Artifacts, admin.Artifacts = artifacts, artifacts
			go artifacts.Run(ctx)
		}
		// The own agents use the same services, at the address of the portal. They have
		// their own connection to Open Artifacts, which wakes nobody.
		var ownArtifacts *broker.ArtifactService
		if artifacts.On() {
			ownArtifacts = &broker.ArtifactService{Jobs: jobs, URL: artifacts.URL, InfoFile: artifacts.InfoFile, WorkRoot: artifacts.WorkRoot, PageURL: artifacts.PageURL, Own: ownAgents}
			go ownArtifacts.Run(ctx)
		}
		admin.Own = &broker.OwnAPI{Agents: ownAgents, Jobs: jobs, Connector: connector, Artifacts: ownArtifacts, PageURL: admin.PageURL, WorkRoot: *workRoot, UID: *uid, GID: *gid, Stopping: ctx.Done(),
			Machines: func() (macs, linux int) {
				macs, _, _ = macSvc.Capacity()
				linux, _ = macSvc.LinuxCapacity()
				return macs, linux
			}}
		ownAgents.Ended = admin.Own.EndedIn(m.Code)
		cleanUps = append(cleanUps, ownAgents.CleanUp, admin.Own.CleanUp)
		go admin.Own.Run(ctx, *gcInterval)
		remoteAgents := &broker.OwnAgents{File: *remoteAgentsFile, Scope: broker.RemoteScope, TokenHead: broker.RemoteTokenHead}
		remoteAgents.Ended = admin.Own.EndedIn(nil)
		cleanUps = append(cleanUps, remoteAgents.CleanUp)
		admin.Remote = &broker.RemoteEntry{Agents: remoteAgents, Connectors: admin.Connectors, Store: store, Locked: lockSvc.Locked,
			File: *remoteFile, TokenFile: *tunnelTokenFile, Listen: *remoteListen, Version: version}
		taskTool := &broker.TaskToolService{Jobs: jobs, Adapters: adapters, Dir: filepath.Join(*homeRoot, "task-files")}
		m.TaskTool, adapters.TaskTool = taskTool, taskTool
		go taskTool.Run(ctx)
		m.Skills = &broker.SkillService{WebFetch: webfetch, Connector: connector, Artifacts: artifacts, Audio: audio, Mobbin: mobbin,
			CanSendJobs: m.JobAgents, JobAgents: macSvc.JobAgents, WorkRoot: *workRoot,
			CanWake: func(k key.Key) bool { return platforms.Can(k, adapter.CapWake) }, Macs: macSvc.Capacity,
			CanSendLinuxJobs: m.LinuxJobAgents, LinuxJobAgents: macSvc.LinuxJobAgents, LinuxMachines: macSvc.LinuxCapacity}
		admin.Skills = m.Skills
		mobbin.Changed = adapters.SkillsChanged
		restored, gone = m.RestoreRuns(ctx) // their tokens must be good at the first request
		jsrv := &http.Server{Addr: *jobsListen, Handler: broker.WithGitHubProxy(ghProxy, broker.SandboxAPI(jobs, audio, mobbin, webfetch, connector, artifacts, &broker.UsageAPI{Jobs: jobs, Usage: usage}, taskTool)), ReadHeaderTimeout: 30 * time.Second}
		if ghProxy != nil {
			web.side(jsrv, "job API", ghProxy.Shutdown)
		} else {
			web.side(jsrv, "job API")
		}
		log.Printf("macOS jobs: API on %s, sandbox URL %s, agents %q", *jobsListen, *jobsURL, *jobAgents)
	} else {
		check.Start(ctx)
		restored, gone = m.RestoreRuns(ctx)
	}
	if *cleanStale {
		if err := m.TidyHomes(); err != nil {
			log.Printf("old login files in the key homes: %v (the next run of the key tries again)", err)
		}
	}
	if logins != nil && len(restored) > 0 {
		go syncHomes() // it asks the sandboxes of these runs
	}
	go gc.Run(ctx, *gcInterval) // after RestoreRuns: it must not stop the sandbox of a run
	if *adminListen != "" {
		runs = admin.Watch(runs)
		admin.Restored(restored)
	}
	server := broker.NewServer(runs, token)
	server.Lock = lockSvc
	if b, err := os.ReadFile(filepath.Join(*secrets, "broker_token")); err == nil {
		server.OldToken = strings.TrimSpace(string(b))
	}
	lockSvc.OnUnlock = func() {
		if m.GitHub != nil {
			_ = m.GitHub.EnsureCA()
		}
		m.ReadGitHubUser()
		if admin.Mobbin != nil {
			admin.Mobbin.Load()
		}
		join.Refresh()
		if logins != nil {
			logins.ImportSeeds()
			syncHomes()
			go logins.Tick(ctx)
		}
		_, _ = store.ImportAgentTokens()
		admin.Remote.Refresh()
	}
	lockSvc.OnEmpty = func() {
		m.Code.Reset()
		if logins != nil {
			logins.Reset()
		}
		if admin.Mobbin != nil {
			admin.Mobbin.Reset()
		}
		if m.GitHub != nil {
			m.GitHub.ResetCA()
		}
		join.ResetCert()
		admin.Remote.Refresh()
	}
	// Wait and run again: a program at its usage limit gets no new run until
	// the reset. Tasks of a platform that can wake them get a wake-up then.
	limits := &broker.LimitService{File: *limitsFile, Usage: usage, Platforms: platforms}
	server.Limits, admin.Limits = limits, limits
	server.Platforms, server.Adapters = platforms, adapters
	server.Skills, server.Version = m.Skills, version
	server.Onboarding = admin.Onboarding
	go limits.Run(ctx)
	go settings.Check.Run(ctx)
	defer settings.Check.Close()
	server.OnUsage = func(prog string, v *broker.UsageView) { usage.Record(prog, v) }
	if *adminListen != "" {
		admin.Stop, server.OnStep = server.StopRun, admin.Step
		server.OnRunEnd, server.OnStartFail = admin.Onboarding.RunEnded, admin.Onboarding.StartFailed
		admin.PageRuns.Continues = m.Continues
		admin.Update = &broker.UpdateService{File: *updateFile, Runs: server.UpdateRuns}
		// An update starts the broker again: with a locked store, nothing could check it.
		admin.Helper = &broker.Helper{File: *helperFile, A: admin, Ctx: ctx, Locked: lockSvc.Locked}
		server.Updates = admin.Helper
		if admin.Remote != nil {
			admin.Remote.Helper = admin.Helper
			go admin.Remote.Run(ctx)
			web.wg.Go(func() {
				<-ctx.Done()
				sctx, cancel := context.WithTimeout(context.Background(), drainTime)
				defer cancel()
				admin.Remote.Shutdown(sctx)
			})
		}
		updatesCtx, stopUpdates := context.WithCancel(ctx)
		updatesDone := make(chan struct{})
		go func() {
			defer close(updatesDone)
			admin.Helper.RunUpdates(updatesCtx)
		}()
		defer func() {
			stopUpdates()
			admin.Helper.CloseUpdates()
			<-updatesDone
		}()
		admin.PageRuns.EndStream, server.OnNoExit = admin.StopRunsOf, admin.PageRuns.NoExit
		// The sign-in from the page: the official program signs in, in a
		// sign-in sandbox. A sign-in sandbox of a broker that stopped is
		// deleted here, and when this broker stops.
		si := &broker.SignInService{M: m, PageURL: strings.TrimRight(*pageURL, "/"), Logins: logins, SignedIn: usage.Forget}
		admin.SignIn = si
		go func() {
			si.Sweep(ctx)
			si.Run(ctx, 5*time.Minute)
		}()
		defer func() {
			sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			si.Stop(sctx)
		}()
		servePage(web, admin, *adminListen, *adminSocket, *adminOpen)
	}
	server.Stopping = ctx.Done()
	server.Restored(restored, gone)
	srv := &http.Server{Addr: *listen, Handler: server.Handler(), ReadHeaderTimeout: 30 * time.Second}
	web.add(srv)
	log.Printf("sandbox-broker serve on %s (build %s)", *listen, version)
	// The programs of the tasks that were active when the last broker stopped.
	go admin.PageRuns.CleanUp(ctx)
	// The two waits are at the same time, because Docker kills the broker after
	// stop_grace_period. The history of the tasks keeps the last lines of the active
	// ones.
	defer func() {
		closed := make(chan struct{})
		go func() { admin.PageRuns.Close(); close(closed) }()
		check.Stop()
		stopJobs()
		<-closed
	}()
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	web.wait()
	return nil
}

// tokenWait is how long the broker waits at its start for the tokens in memory.
const tokenWait = 60 * time.Second

// The plain secret files of a broker before the secret store stay for
// oldFilesTime after the store took them, so that a person can go back to the
// older version, which reads these files. The time does not start again when
// the broker starts again. But after each start the files stay for
// oldFilesLeast: an update that fails goes back in some minutes
// (scripts/lib-update.sh).
const (
	oldFilesTime  = 24 * time.Hour
	oldFilesLeast = time.Hour
)

// oldFilesWait is how long the plain files stay from now. since is the time
// when the store took them.
func oldFilesWait(since, now time.Time) time.Duration {
	return min(max(since.Add(oldFilesTime).Sub(now), oldFilesLeast), oldFilesTime)
}

// openSecretStore gives the secret store of the broker (used by unit tests).
func openSecretStore(ctx context.Context, dir, keyFile, secretsDir, loginStore string, managed []string) (*broker.Secrets, error) {
	store, _, err := openLockedSecretStore(ctx, dir, keyFile, "", "", "", secretsDir, loginStore, managed)
	return store, err
}

// openLockedSecretStore opens or locks the built-in secret store and starts
// the fallback 24-hour cleanup goroutine for legacy pre-secretstore plain files
// (GC-8's unlock-finalize drops them immediately after migration verification).
func openLockedSecretStore(ctx context.Context, dir, keyFile, keyMemDir, connectorKeyFile, attemptsFile, secretsDir, loginStore string, managed []string) (*broker.Secrets, *broker.LockService, error) {
	if dir == "" {
		dir = filepath.Join(loginStore, "store")
	}
	if keyFile == "" {
		keyFile = filepath.Join(secretsDir, "store_key")
	}
	set := map[string]bool{}
	for _, p := range managed {
		set[p] = true
	}
	st := &secretstore.Builtin{Dir: dir}
	secrets := broker.NewSecrets(st, secretsDir, filepath.Join(loginStore, "hand"), set)
	lockSvc := &broker.LockService{
		Builtin:          st,
		Secrets:          secrets,
		KeyFile:          keyFile,
		KeyMemDir:        keyMemDir,
		ConnectorKeyFile: connectorKeyFile,
		SecretsDir:       secretsDir,
		LoginStore:       loginStore,
		Managed:          set,
		AttemptsFile:     attemptsFile,
	}
	if err := lockSvc.Init(); err != nil {
		return nil, nil, err
	}
	if !lockSvc.Locked() {
		since, old, err := st.OldSince(false)
		if err != nil {
			log.Print(err)
		}
		if old {
			now := time.Now()
			wait := oldFilesWait(since, now)
			log.Printf("secret store: the plain files of the older version stay until %s", now.Add(wait).UTC().Format(time.RFC3339))
			go func() {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
				n, err := st.DropOld()
				if n > 0 {
					log.Printf("secret store: removed %d plain file(s) of the older version", n)
				}
				if err != nil {
					log.Printf("secret store: not all plain files of the older version were removed: %v", err)
				}
			}()
		}
	}
	log.Printf("secret store: %s, in %s (mode=%s locked=%t)", st.Describe().Title, dir, lockSvc.Mode(), lockSvc.Locked())
	return secrets, lockSvc, nil
}

// drainTime is the time that the requests in progress have at the stop of the
// broker, for example a "git push". New connections wait in the relay for the
// next broker. stop_grace_period in compose.yml must be longer.
const drainTime = 20 * time.Second

// servers are the HTTP servers of the broker. When ctx ends (SIGTERM), each one
// takes no new connections and ends the requests in progress. The streams of
// the runs are not such requests: they stay open until the end of the process.
type servers struct {
	ctx context.Context
	wg  sync.WaitGroup
}

// add shuts srv down when the context ends, and calls then after that.
func (g *servers) add(srv *http.Server, then ...func(context.Context)) {
	g.wg.Go(func() {
		<-g.ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), drainTime)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil {
			log.Printf("stop: a request on %s did not end in %s", srv.Addr, drainTime)
		}
		for _, f := range then {
			f(sctx)
		}
	})
}

// wait returns when all requests ended or their time is over.
func (g *servers) wait() {
	start := time.Now()
	g.wg.Wait()
	log.Printf("stop: the requests in progress ended after %s", time.Since(start).Round(time.Millisecond))
}

// side starts a server that is not the run API (page, job API). A fault there is logged and never stops the broker.
func (g *servers) side(srv *http.Server, name string, then ...func(context.Context)) {
	ln, err := net.Listen("tcp", orDefault(srv.Addr, ":http"))
	if err != nil {
		log.Printf("%s: %v", name, err)
		return
	}
	g.add(srv, then...)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("%s: %v", name, err)
		}
	}()
}

func orDefault(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

// hostLink makes the server for the host agents of the Macs. It returns nil
// when --tart-hosts names no Mac.
func hostLink(macs []string, listen, tokensFile, secrets string) (*hostlink.Server, error) {
	if len(macs) == 0 {
		return nil, nil
	}
	if listen == "" {
		return nil, fmt.Errorf("--hosts-listen (GC_HOSTS_LISTEN) is not set, but --tart-hosts names %s", strings.Join(macs, ", "))
	}
	tokens, err := hostlink.ReadTokens(orDefault(tokensFile, filepath.Join(secrets, "hosts_tokens")))
	if err != nil {
		return nil, fmt.Errorf("host agent tokens (run scripts/add-mac.sh): %w", err)
	}
	for _, n := range macs {
		if _, ok := tokens[n]; !ok {
			return nil, fmt.Errorf("no host agent token for the Mac %s (run scripts/add-mac.sh %s)", n, n)
		}
	}
	// A name that is only in the token table cannot connect.
	var left []string
	for _, n := range slices.Sorted(maps.Keys(tokens)) {
		if !slices.Contains(macs, n) {
			left = append(left, n)
			delete(tokens, n)
		}
	}
	if len(left) > 0 {
		log.Printf("host agents: the token table has names that are not in --tart-hosts (GC_MACOS_HOSTS); their tokens are not used: %s", strings.Join(left, ", "))
	}
	return &hostlink.Server{Tokens: tokens}, nil
}

// envMacs gives the Macs of --tart-hosts with the values that are set for each
// name. A value that is not there is 0: the default is used.
func envMacs(names []string, memoryMB, diskGB, jobs, plans, lanes map[string]int) []broker.MacSettings {
	var out []broker.MacSettings
	for _, n := range names {
		out = append(out, broker.MacSettings{Name: n, MemoryMB: memoryMB[n], DiskGB: diskGB[n], Jobs: jobs[n], Plans: plans[n], Lanes: lanes[n]})
	}
	return out
}

// servePage starts the broker page on TCP and the local owner channel on a Unix
// socket inside the container. A fault here never stops the broker.
// With open (--admin-open), the page needs no sign-in.
func servePage(web *servers, a *broker.Admin, listen, sockPath string, open bool) {
	if open {
		log.Printf("broker page: no sign-in (--admin-open); each person who can reach %s has full control", listen)
	}
	api := broker.NewAdminAPI(a, open)
	psrv := &http.Server{Addr: listen, Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	web.side(psrv, "broker page")
	log.Printf("broker page on %s", listen)
	if sockPath != "" {
		if err := serveLocalAdmin(web, api.LocalHandler(), sockPath); err != nil {
			log.Printf("broker local channel off: %v", err)
		}
	}
}

// serveLocalAdmin starts the local Unix domain socket inside the broker
// container. Directory mode 0700 and socket mode 0600 limit access to the
// broker user; it lives in /tmp, never in a volume or on a TCP port.
func serveLocalAdmin(web *servers, handler http.Handler, sockPath string) error {
	dir := filepath.Dir(sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if err := os.Remove(sockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return err
	}
	lsrv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	web.add(lsrv, func(context.Context) { _ = os.Remove(sockPath) })
	go func() {
		if err := lsrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("broker local channel: %v", err)
		}
	}()
	log.Printf("broker local channel on %s", sockPath)
	return nil
}

// envInt gives the integer in the environment variable name, or def when it
// is empty or not an integer.
func envInt(name string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil {
		return n
	}
	return def
}

// hostLimits reads a setting "name=N,name=N" with N from 1 to top for the
// Macs in macs.
func hostLimits(flag, value string, macs []string, top int) (map[string]int, error) {
	out, err := broker.ParseHostInts(value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", flag, err)
	}
	for name, n := range out {
		if !slices.Contains(macs, name) {
			return nil, fmt.Errorf("%s: %q is not a Mac of --tart-hosts", flag, name)
		}
		if n > top {
			return nil, fmt.Errorf("%s: %s=%d is more than the limit %d", flag, name, n, top)
		}
	}
	return out, nil
}
