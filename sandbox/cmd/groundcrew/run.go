package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/localrun"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const (
	defaultBrokerURL = "http://broker:8090"
	defaultTokenFile = "/run/gc-cli/broker_token"

	exitFailure = 1
	exitUsage   = 2
	// exitLimit is the exit code with --no-wait at a usage limit
	// (EX_TEMPFAIL: try again later).
	exitLimit = 75
)

const usage = `Usage: groundcrew run [flags] PROMPT
       groundcrew status [TASK]
       groundcrew follow TASK [LINE]
       groundcrew stop TASK
       groundcrew report-client --cli V --skill V --skill-current V
       groundcrew help

groundcrew run gives a task to the broker. It prints "task <id>" on stderr,
then the output, and ends with the exit code of the task. Ctrl-C or SIGTERM to
this program stops the task.
With the command on the Docker host, the task continues after Ctrl-C:
"groundcrew stop <task>" stops it. The command tells this on stderr.

Flags of run:
  --program claude|codex   the program to run (default claude)
  --repo owner/name        a GitHub repository that the sandbox clones. The
                           sandbox gets the pushed code, not your files.
  --ref REF                the branch, tag or commit (needs --repo)
  --task ID                continue the task with this ID
  --no-follow              do not wait for the end of the task
  --direct                 run in this process through the run API

Flags only with --direct:
  --agent NAME             the agent name (default: the program name)
  --task ID                the task id (default: a new id). The same id
                           continues the same sandbox and work folder.
  --model M                the model for the program
  --no-wait                at a usage limit, exit with code 75 and do not wait

groundcrew status prints one state line for each task. With TASK it prints
the state line of the task and its last 20 output lines.
groundcrew follow shows the output of a task from its start, or after line LINE,
until the run ends. Ctrl-C ends only the display.
groundcrew stop stops the active run of a task.

Environment:
  BROKER_URL               the broker address (default http://broker:8090; in
                           the broker container, http://127.0.0.1:8090)
  GC_TOKEN_FILE            the file with the broker token
                           (default /run/gc-cli/broker_token)
`

// These are variables so that the tests can replace them.
var (
	// workRoot is where the work volume is. The broker accepts only paths
	// below it.
	workRoot = "/work"
	mkdirAll = os.MkdirAll
	now      = time.Now
	after    = time.After
	// limitMargin is added to the end time of a usage limit.
	limitMargin = 5 * time.Second
	// limitDefaultWait is the wait when the end time is not known or is in
	// the past.
	limitDefaultWait = 15 * time.Minute
)

// programArgv is localrun.Argv. The tests of this command use this name.
var programArgv = localrun.Argv

// options are the values of the command line of run.
type options struct {
	direct  bool
	program string
	task    string
	prompt  string
	// Only for a task of the task service.
	repo, ref string
	noFollow  bool
	// Only with --direct.
	agent  string
	model  string
	noWait bool
}

// flagForm says for which form of run a flag is: true for --direct, false for a
// task of the task service. A flag that is not here is for the two forms.
var flagForm = map[string]bool{
	"agent": true, "model": true, "no-wait": true,
	"repo": false, "ref": false, "no-follow": false,
}

// errNeedsDirect is the full text for the person.
var errNeedsDirect = errors.New("This flag needs --direct.")

// Main runs the command and returns the process exit code.
func Main(args []string, env map[string]string, stdout, stderr io.Writer, sigs <-chan os.Signal) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stderr, usage)
		if len(args) == 0 {
			return exitUsage
		}
		return 0
	}
	switch args[0] {
	case "run", "status", "follow", "stop", "report-client":
	default:
		return usageError(stderr, fmt.Errorf("unknown command %q", args[0]))
	}
	rest := args[1:]
	if args[0] != "run" && len(rest) > 0 && (rest[0] == "-h" || rest[0] == "--help") {
		fmt.Fprint(stderr, usage)
		return 0
	}
	if args[0] != "run" {
		ctx, cancel := signalContext(sigs)
		defer cancel()
		switch args[0] {
		case "status":
			return statusCommand(ctx, rest, env, stdout, stderr)
		case "follow":
			return followCommand(ctx, rest, env, stdout, stderr)
		case "stop":
			return stopCommand(ctx, rest, env, stderr)
		}
		return reportClient(ctx, rest, env, stderr)
	}
	o, err := parseRun(rest)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stderr, usage)
		return 0
	case errors.Is(err, errNeedsDirect):
		fmt.Fprintln(stderr, err)
		return exitUsage
	case err != nil:
		return usageError(stderr, err)
	case o.direct:
		return runTask(o, env, stdout, stderr, sigs)
	}
	ctx, cancel := signalContext(sigs)
	defer cancel()
	return giveTask(ctx, o, env, stdout, stderr)
}

func usageError(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "groundcrew: %v\n\n%s", err, usage)
	return exitUsage
}

func parseRun(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("groundcrew run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&o.direct, "direct", false, "")
	fs.StringVar(&o.program, "program", wire.ProgramClaude, "")
	fs.StringVar(&o.repo, "repo", "", "")
	fs.StringVar(&o.ref, "ref", "", "")
	fs.BoolVar(&o.noFollow, "no-follow", false, "")
	fs.StringVar(&o.agent, "agent", "", "")
	fs.StringVar(&o.task, "task", "", "")
	fs.StringVar(&o.model, "model", "", "")
	fs.BoolVar(&o.noWait, "no-wait", false, "")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	var err error
	fs.Visit(func(f *flag.Flag) {
		switch direct, one := flagForm[f.Name]; {
		case !one || direct == o.direct:
		case direct:
			err = errNeedsDirect
		default:
			err = fmt.Errorf("--%s does not go with --direct", f.Name)
		}
	})
	if err != nil {
		return o, err
	}
	if o.program != wire.ProgramClaude && o.program != wire.ProgramCodex {
		return o, fmt.Errorf("unknown program %q: use claude or codex", o.program)
	}
	o.prompt = strings.TrimSpace(strings.Join(fs.Args(), " "))
	if o.prompt == "" {
		return o, errors.New("the prompt is empty")
	}
	if !o.direct {
		return o, nil
	}
	if o.agent == "" {
		o.agent = o.program
	}
	if o.task == "" {
		o.task = localrun.NewTaskID()
	}
	return o, nil
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "groundcrew: %v\n", err)
	return exitFailure
}

func readToken(env map[string]string) (string, error) {
	file := env["GC_TOKEN_FILE"]
	if file == "" {
		file = defaultTokenFile
	}
	tok, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read the broker token: %w", err)
	}
	return strings.TrimSpace(string(tok)), nil
}

// runTask is "run --direct": this process makes the folders, sends the run to
// the run API and reads its stream.
func runTask(o options, env map[string]string, stdout, stderr io.Writer, sigs <-chan os.Signal) int {
	k := key.Local(o.agent, o.task)
	if err := k.Validate(); err != nil {
		return fail(stderr, fmt.Errorf("--agent and --task: %w", err))
	}
	brokerURL := env["BROKER_URL"]
	if brokerURL == "" {
		brokerURL = defaultBrokerURL
	}
	token, err := readToken(env)
	if err != nil {
		return fail(stderr, err)
	}
	client := runclient.Client{URL: brokerURL, Token: token}

	// The broker mounts ws and claude of the work volume read-write and makes
	// these folders for the runs of the page. This command makes them for its
	// own runs. The sandbox mounts them, and Docker refuses a mount of a
	// folder that does not exist.
	work, config := localrun.Folders(workRoot, o.program, o.agent, o.task)
	for _, d := range []string{work, config} {
		if err := mkdirAll(d, 0o700); err != nil {
			return fail(stderr, fmt.Errorf("make the folder %s: %w", d, err))
		}
	}
	if o.program == wire.ProgramCodex {
		if err := localrun.PrepareCodexHome(config); err != nil {
			return fail(stderr, fmt.Errorf("write the Codex config: %w", err))
		}
	}
	runEnv := localrun.Env(o.program, config)
	fmt.Fprintf(stderr, "groundcrew: task %s, %s in %s\n", o.task, o.program, work)

	// cont becomes true when a run stopped at a usage limit in the middle:
	// the next run continues its session.
	cont := false
	for {
		prompt := o.prompt
		if cont {
			prompt = localrun.ContinuePrompt
		}
		body, _ := json.Marshal(wire.RunRequest{
			Key:     k,
			Argv:    programArgv(o.program, o.model, prompt, cont),
			Env:     runEnv,
			Cwd:     work,
			Paths:   []string{work, config},
			Program: o.program,
			NoWait:  o.noWait,
		})
		// The program gets no input: the prompt is in argv.
		res, err := client.Run(strings.NewReader(""), stdout, stderr, "/v1/runs", body, sigs)
		var limit *runclient.Limit
		var se *runclient.StatusError
		switch {
		case errors.As(err, &se) && se.Locked():
			fmt.Fprintln(stderr, "groundcrew: the broker is locked. Waiting for it to unlock...")
			if o.noWait {
				return exitLimit
			}
			select {
			case s := <-sigs:
				fmt.Fprintf(stderr, "groundcrew: stopped during the wait. Run again with --task %s to continue in the same work folder.\n", o.task)
				if s == syscall.SIGINT {
					return 130
				}
				return 143
			case <-after(5 * time.Second):
				continue
			}
		case errors.As(err, &se) && se.Limit() != nil:
			// The run did not start. The same request goes again.
			limit = se.Limit()
		case err != nil:
			return fail(stderr, err)
		case res.Limit != nil && !res.Signaled:
			limit = res.Limit
			cont = true
		default:
			return res.ExitCode
		}

		wait := limitDefaultWait
		if d := limit.Until.Sub(now()); !limit.Until.IsZero() && d > 0 {
			wait = d + limitMargin
		}
		fmt.Fprintln(stderr, limitLine(o, limit))
		if o.noWait {
			return exitLimit
		}
		select {
		case s := <-sigs:
			fmt.Fprintf(stderr, "groundcrew: stopped during the wait. Run again with --task %s to continue in the same work folder.\n", o.task)
			if s == syscall.SIGINT {
				return 130
			}
			return 143
		case <-after(wait):
		}
	}
}

// limitLine is the one line that tells the person about a usage limit.
func limitLine(o options, l *runclient.Limit) string {
	s := o.program + " is at its usage limit"
	t := now().UTC()
	known := !l.Until.IsZero() && l.Until.After(t)
	permits := ""
	if known {
		u := l.Until.UTC()
		layout := "15:04 UTC"
		if u.Format("2006-01-02") != t.Format("2006-01-02") {
			layout = "2006-01-02 15:04 UTC"
		}
		if l.Guess {
			permits = ". Groundcrew permits runs again at " + u.Format(layout)
		} else {
			s += " until " + u.Format(layout)
		}
	}
	if r := strings.TrimRight(strings.TrimSpace(strings.ReplaceAll(l.Reason, "\n", " ")), "."); r != "" {
		s += ": " + r
	}
	s += permits
	switch {
	case o.noWait:
		return s + ". Run again later with --task " + o.task + "."
	case known:
		return s + ". The task waits and runs again then."
	}
	return s + fmt.Sprintf(". The task waits %d minutes and runs again then.", int(limitDefaultWait.Minutes()))
}
