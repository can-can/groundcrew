// gh-checks runs gh for the commands that read checks. The wrapper of gh in a sandbox
// (sandbox/gh-wrapper.sh) starts it.
//
// GitHub has no permission "Checks" for a fine-grained token, so "gh pr checks" fails in a
// private repository. gh-checks runs the real gh first. Only when GitHub refuses the token,
// it answers from GitHub Actions and the commit statuses, and says that this is not all.
// With a GitHub App, or in a public repository, the answer is the one of gh.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ghchecks"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The exit codes of "gh pr checks".
const (
	exitFail    = 1
	exitPending = 8
)

const (
	scope = "This list has only GitHub Actions and commit statuses. A token cannot read the checks of other services: they can be there, and they can fail."
	hint  = "Groundcrew: GitHub refused the full command because it also reads checks, and a GitHub token cannot read checks. Run it again without them, for example: gh pr view <number> --json title,body,state. For the results of GitHub Actions and commit statuses, run: gh pr checks <number>"
)

type program struct {
	gh             string // the real gh
	api            string
	token          string
	http           *http.Client
	in             io.Reader
	stdout, stderr io.Writer
	wait           func(time.Duration)
}

func main() {
	p := program{
		gh:     cmp.Or(os.Getenv("GC_GH_REAL"), "/usr/local/libexec/gh"),
		api:    "https://api.github.com",
		token:  cmp.Or(os.Getenv("GH_TOKEN"), os.Getenv("GITHUB_TOKEN")),
		http:   &http.Client{Timeout: time.Minute}, // the wrapper gives the proxy and its CA in the environment
		in:     os.Stdin,
		stdout: os.Stdout, stderr: os.Stderr,
		wait: time.Sleep,
	}
	os.Exit(p.run(os.Args[1:]))
}

func (p program) run(args []string) int {
	errs := &holder{to: p.stderr}
	code, err := p.real(args, p.stdout, errs)
	if err != nil {
		fmt.Fprintln(p.stderr, "gh:", err)
		return 127
	}
	if !errs.refused() || code == 0 {
		errs.release()
		return code
	}
	o := parse(args)
	if !o.checks {
		errs.release()
		if aboutChecks(args, errs.held.String()) {
			fmt.Fprintln(p.stderr, hint)
		}
		return code
	}
	switch {
	case o.required:
		fmt.Fprintln(p.stderr, "Groundcrew: a GitHub token cannot read which checks are required. Run the command again without --required.")
		return exitFail
	case o.template:
		fmt.Fprintln(p.stderr, "Groundcrew: with a GitHub token, gh pr checks has no --template. Use --json with --jq.")
		return exitFail
	}
	repo, sha, ok := p.head(o)
	if !ok {
		// The token cannot read the pull request either: the text of gh is the correct one.
		errs.release()
		return code
	}
	return p.answer(o, repo, sha)
}

// real runs the real gh. A signal for this program goes on to gh.
func (p program) real(args []string, stdout, stderr io.Writer) (int, error) {
	cmd := exec.Command(p.gh, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = p.in, stdout, stderr
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case s := <-sig:
				_ = cmd.Process.Signal(s)
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return exit.ExitCode(), nil
	}
	return 0, err
}

// head asks gh for the repository and the newest commit of the pull request.
func (p program) head(o options) (repo, sha string, ok bool) {
	args := []string{"pr", "view", "--json", "headRefOid,url"}
	if o.repo != "" {
		args = append(args, "--repo", o.repo)
	}
	if o.pr != "" {
		args = append(args, "--", o.pr)
	}
	var out bytes.Buffer
	if code, err := p.real(args, &out, io.Discard); err != nil || code != 0 {
		return "", "", false
	}
	var pr struct{ HeadRefOid, URL string }
	if json.Unmarshal(out.Bytes(), &pr) != nil {
		return "", "", false
	}
	u, err := url.Parse(pr.URL)
	if err != nil {
		return "", "", false
	}
	// The path is /owner/name/pull/number.
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || pr.HeadRefOid == "" {
		return "", "", false
	}
	return parts[0] + "/" + parts[1], pr.HeadRefOid, true
}

func (p program) get(ctx context.Context, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.api+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "groundcrew")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return 0, nil, errors.New(safetext.Cause(err)) // the address of the proxy has a token
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

// answer prints the checks of the commit sha.
func (p program) answer(o options, repo, sha string) int {
	var r ghchecks.Report
	for first := true; ; first = false {
		var err error
		if r, err = ghchecks.Read(context.Background(), p.get, repo, sha); err != nil {
			fmt.Fprintf(p.stderr, "Groundcrew: could not read GitHub Actions and the commit statuses: %v\n", err)
			return exitFail
		}
		n := r.Count(ghchecks.Pending)
		if !o.watch || n == 0 || o.failFast && r.Count(ghchecks.Fail) > 0 {
			break
		}
		if first {
			fmt.Fprintf(p.stderr, "Groundcrew: waits for %s.\n", count(n, "check"))
		}
		p.wait(o.interval)
	}
	if o.json != nil {
		return p.json(o, r, repo)
	}
	for _, c := range r.Checks {
		took := "0"
		if c.CompletedAt.After(c.StartedAt) && !c.StartedAt.IsZero() {
			took = c.CompletedAt.Sub(c.StartedAt).Round(time.Second).String()
		}
		fmt.Fprintf(p.stdout, "%s\t%s\t%s\t%s\t%s\n", c.Name, c.Bucket, took, safetext.Line(c.Link, 500), c.Description)
	}
	word, code := result(r)
	fmt.Fprintf(p.stdout, "\nResult for commit %.7s: %s.\n%s\n", sha, word, scope)
	if len(r.Missing) > 0 {
		fmt.Fprintln(p.stdout, missing(r, repo))
	}
	return code
}

// result gives the result in words, and the exit code.
func result(r ghchecks.Report) (string, int) {
	var parts []string
	for _, b := range []string{ghchecks.Fail, ghchecks.Cancel, ghchecks.Pending, ghchecks.Pass, ghchecks.Skipped} {
		if n := r.Count(b); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, b))
		}
	}
	all := " (" + strings.Join(parts, ", ") + ")"
	switch {
	case r.Count(ghchecks.Fail) > 0:
		return "failed" + all, exitFail
	case r.Count(ghchecks.Cancel) > 0:
		return "cancelled, not passed" + all, exitFail
	case r.Count(ghchecks.Pending) > 0:
		return "not finished" + all, exitPending
	case len(r.Missing) > 0 && len(r.Checks) > 0:
		return "not known, because a part is missing" + all, exitFail
	case len(r.Missing) > 0:
		return "not known", exitFail
	case len(r.Checks) == 0:
		return "no checks seen. This is not a pass", exitFail
	}
	return "passed" + all, 0
}

// missing names the permissions that the token does not have.
func missing(r ghchecks.Report, repo string) string {
	word := "permission"
	if len(r.Missing) > 1 {
		word = "permissions"
	}
	return fmt.Sprintf(`The GitHub token does not have the %s "%s" (Read-only) for %s: the owner can add it to the token on GitHub.`, word, strings.Join(r.Missing, `" and "`), repo)
}

// json prints the fields that the command asks for. The scope goes to stderr, so the
// output stays JSON. An answer with a missing part has no output: an empty list looks
// like "nothing failed".
func (p program) json(o options, r ghchecks.Report, repo string) int {
	if len(r.Missing) > 0 {
		fmt.Fprintln(p.stderr, "Groundcrew: "+missing(r, repo))
		return exitFail
	}
	if len(r.Checks) == 0 {
		fmt.Fprintln(p.stderr, "Groundcrew: no checks seen. This is not a pass. "+scope)
		return exitFail
	}
	list := []map[string]any{}
	for _, c := range r.Checks {
		b, _ := json.Marshal(c)
		var all map[string]any
		_ = json.Unmarshal(b, &all)
		some := map[string]any{}
		for _, f := range o.json {
			some[f] = all[f]
		}
		list = append(list, some)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(list)
	fmt.Fprintln(p.stderr, "Groundcrew: "+scope)
	if o.jq == "" {
		_, _ = p.stdout.Write(out.Bytes())
		return 0
	}
	// The space: a filter that starts with "-" is not an option of jq.
	cmd := exec.Command("jq", "-rc", " "+o.jq)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = &out, p.stdout, p.stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(p.stderr, "Groundcrew: jq:", err)
		return exitFail
	}
	return 0
}

func count(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return strconv.Itoa(n) + " " + word
}

// aboutChecks tells if GitHub refused the command because it reads checks. The text of gh
// names the field for its own commands, but not for "gh api".
func aboutChecks(args []string, refusal string) bool {
	if strings.Contains(refusal, "statusCheckRollup") {
		return true
	}
	if len(args) == 0 || args[0] != "api" {
		return false
	}
	all := strings.Join(args[1:], " ")
	return strings.Contains(all, "statusCheckRollup") || strings.Contains(all, "/check-runs") || strings.Contains(all, "/check-suites")
}

// options are those of "gh pr checks". The real gh read them first, so they are good.
type options struct {
	checks             bool // the command is "gh pr checks"
	pr, repo           string
	watch, failFast    bool
	required, template bool
	interval           time.Duration
	json               []string
	jq                 string
}

func parse(args []string) options {
	o := options{interval: 10 * time.Second}
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			words = append(words, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			words = append(words, a)
			continue
		}
		name, value, has := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "--") {
			name, value, has = a[:2], strings.TrimPrefix(a[2:], "="), len(a) > 2
		}
		on := !has || value != "false" && value != "0"
		switch name {
		case "--watch":
			o.watch = on
			continue
		case "--fail-fast":
			o.failFast = on
			continue
		case "--required":
			o.required = on
			continue
		case "-R", "--repo", "-i", "--interval", "--json", "-q", "--jq", "-t", "--template":
		default:
			continue
		}
		if !has && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch name {
		case "-R", "--repo":
			o.repo = value
		case "-i", "--interval":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				o.interval = time.Duration(n) * time.Second
			}
		case "--json":
			o.json = append(o.json, strings.Split(value, ",")...)
		case "-q", "--jq":
			o.jq = value
		case "-t", "--template":
			o.template = true
		}
	}
	o.checks = len(words) >= 2 && words[0] == "pr" && words[1] == "checks"
	if o.checks && len(words) > 2 {
		o.pr = words[2]
	}
	return o
}

// holder gives the errors of gh on at once, but keeps them from the refusal of GitHub on.
type holder struct {
	to   io.Writer
	held bytes.Buffer
}

func (h *holder) Write(b []byte) (int, error) {
	if h.held.Len() == 0 && !bytes.Contains(b, []byte(ghchecks.Refused)) {
		return h.to.Write(b)
	}
	return h.held.Write(b)
}
func (h *holder) refused() bool { return h.held.Len() > 0 }
func (h *holder) release()      { _, _ = h.to.Write(h.held.Bytes()) }
