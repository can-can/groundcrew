// Command gc-task runs task platform operations through the broker sandbox API.
// It runs in a neutral sandbox where the broker provides GC_JOBS_URL and GC_JOBS_TOKEN.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

const (
	maxTextFileBytes = 200 << 10
	httpTimeout      = 75 * time.Second
	// Claude Code ends a shell command after 120 seconds. Stopping at 100
	// seconds lets the agent read the message about what was not done.
	defaultRetryTime = 100 * time.Second
	defaultLastTry   = 10 * time.Second // the last try can go on for this time after the limit
	maxAnswerBytes   = 2 << 20
)

var defaultBackoff = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	10 * time.Second,
}

type runOptions struct {
	baseURL    string
	token      string
	cwd        string
	backoff    []time.Duration
	retryLimit time.Duration
	lastTry    time.Duration
	client     *http.Client
}

type uploadFile struct {
	id   string
	name string // base name sent to the platform
	path string // local absolute path
	size int64
}

type apiReq struct {
	RequestID string         `json:"request_id"`
	Task      string         `json:"task,omitempty"`
	Args      map[string]any `json:"args,omitempty"`
	Files     []apiReqFile   `json:"files,omitempty"`
}

type apiReqFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type apiResp struct {
	Result  json.RawMessage `json:"result,omitempty"`
	Files   []apiRespFile   `json:"files,omitempty"`
	Error   string          `json:"error,omitempty"`
	Missing []string        `json:"missing,omitempty"`
}

type apiRespFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	opts := runOptions{
		baseURL: strings.TrimRight(os.Getenv("GC_JOBS_URL"), "/"),
		token:   os.Getenv("GC_JOBS_TOKEN"),
		cwd:     cwd,
	}
	os.Exit(run(ctx, os.Args[1:], opts, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, opts runOptions, stdout, stderr io.Writer) int {
	if code, handled := handleHelp(args, stdout, stderr); handled {
		return code
	}
	req, err := tasktool.Parse(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if opts.baseURL == "" || opts.token == "" {
		fmt.Fprintln(stderr, "gc-task: no GC_JOBS_URL/GC_JOBS_TOKEN: this run has no task platform tool.")
		return 1
	}
	if opts.client == nil {
		opts.client = &http.Client{Timeout: httpTimeout}
	}
	if len(opts.backoff) == 0 {
		opts.backoff = defaultBackoff
	}
	if opts.retryLimit <= 0 {
		opts.retryLimit = defaultRetryTime
	}
	if opts.lastTry <= 0 {
		opts.lastTry = defaultLastTry
	}

	payloadArgs, uploads, textBody, err := prepareInputs(req, opts.cwd)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := checkLimits(req.Op, uploads); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if req.Op == tasktool.File {
		if err := checkDestDir(opts.cwd, req.To); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}

	r := &retryer{
		ctx:     ctx,
		client:  opts.client,
		baseURL: strings.TrimRight(opts.baseURL, "/"),
		token:   opts.token,
		backoff: opts.backoff,
		limit:   opts.retryLimit,
		lastTry: opts.lastTry,
		start:   time.Now(),
		request: randomHex32(),
	}

	if err := r.uploadAll(uploads); err != nil {
		return failCall(stderr, ctx, err, req, uploads, textBody)
	}

	reqFiles := make([]apiReqFile, len(uploads))
	for i, u := range uploads {
		reqFiles[i] = apiReqFile{ID: u.id, Name: u.name}
	}
	body, err := json.Marshal(apiReq{
		RequestID: r.request,
		Task:      req.Task,
		Args:      payloadArgs,
		Files:     reqFiles,
	})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	resp, err := r.postOp(string(req.Op), body, uploads)
	if err != nil {
		return failCall(stderr, ctx, err, req, uploads, textBody)
	}

	if req.Op == tasktool.File {
		if len(resp.Files) == 0 {
			fmt.Fprintln(stderr, "The task platform returned no file.")
			return 1
		}
		saved, err := r.downloadFile(resp.Files[0], opts.cwd, req.To)
		if err != nil {
			return failCall(stderr, ctx, err, req, uploads, textBody)
		}
		return writeIndentedJSON(stdout, stderr, map[string]string{"path": saved})
	}

	raw := resp.Result
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		raw = json.RawMessage("{}")
	}
	return writeRawIndentedJSON(stdout, stderr, raw)
}

func handleHelp(args []string, stdout, stderr io.Writer) (int, bool) {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, tasktool.Help())
		return 0, true
	}
	if args[0] == "help" {
		if len(args) == 1 {
			fmt.Fprint(stdout, tasktool.Help())
			return 0, true
		}
		if h := tasktool.OpHelp(tasktool.Op(args[1])); h != "" {
			fmt.Fprintln(stdout, h)
			return 0, true
		}
		fmt.Fprintf(stderr, "Unknown operation %q. Run gc-task --help.\n", args[1])
		return 2, true
	}
	for _, a := range args[1:] {
		if a == "--" {
			break
		}
		if a == "--help" || a == "-h" {
			if h := tasktool.OpHelp(tasktool.Op(args[0])); h != "" {
				fmt.Fprintln(stdout, h)
				return 0, true
			}
			fmt.Fprintf(stderr, "Unknown operation %q. Run gc-task --help.\n", args[0])
			return 2, true
		}
	}
	return 0, false
}

func prepareInputs(req tasktool.Request, cwd string) (args map[string]any, uploads []uploadFile, textBody string, err error) {
	args = make(map[string]any, len(req.Args))
	for k, v := range req.Args {
		args[k] = v
	}

	if p, ok := args["file"].(string); ok {
		text, err := readWorkTextFile(cwd, p)
		if err != nil {
			return nil, nil, "", err
		}
		delete(args, "file")
		args["text"] = text
		textBody = text
	}
	if p, ok := args["questions"].(string); ok {
		text, err := readWorkTextFile(cwd, p)
		if err != nil {
			return nil, nil, "", err
		}
		if !json.Valid([]byte(text)) {
			return nil, nil, "", fmt.Errorf("The file %s is not valid JSON.", p)
		}
		args["questions"] = json.RawMessage(text)
	}
	if p, ok := args["instruction_file"].(string); ok {
		text, err := readWorkTextFile(cwd, p)
		if err != nil {
			return nil, nil, "", err
		}
		delete(args, "instruction_file")
		args["instruction"] = text
		textBody = text
	}

	for _, name := range []string{tasktool.ArgOld, tasktool.ArgNew} {
		if p, ok := args[name+"_file"].(string); ok {
			text, err := readWorkTextFile(cwd, p)
			if err != nil {
				return nil, nil, "", err
			}
			delete(args, name+"_file")
			args[name] = text
		}
	}

	var attachPaths []string
	if ap, ok := args["attach"].([]string); ok {
		attachPaths = ap
		delete(args, "attach")
	}
	if req.Op == tasktool.Attach {
		attachPaths = req.Files
	}
	for _, p := range attachPaths {
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(cwd, p)
		}
		st, err := os.Stat(abs)
		if err != nil {
			return nil, nil, "", fmt.Errorf("Cannot read %s: %w", p, err)
		}
		if !st.Mode().IsRegular() {
			return nil, nil, "", fmt.Errorf("The path %s is not a regular file.", p)
		}
		base := filepath.Base(abs)
		if base == "" || base == "." || base == ".." {
			return nil, nil, "", fmt.Errorf("Bad file name %q.", p)
		}
		uploads = append(uploads, uploadFile{id: randomHex32(), name: base, path: abs, size: st.Size()})
	}
	for _, name := range []string{tasktool.ArgText, tasktool.ArgNew} {
		if text, ok := args[name].(string); ok {
			if err := checkLinks(req.Op, text, cwd, uploads); err != nil {
				return nil, nil, "", err
			}
		}
	}
	return args, uploads, textBody, nil
}

// checkLimits refuses too many or too large attachments before the first one is sent.
func checkLimits(op tasktool.Op, uploads []uploadFile) error {
	var total int64
	large := ""
	for _, u := range uploads {
		total += u.size
		if u.size > tasktool.MaxFileBytes {
			large += fmt.Sprintf(" The file %s has %s.", u.name, megabytes(u.size))
		}
	}
	if len(uploads) <= tasktool.MaxFiles && total <= tasktool.MaxTotalBytes && large == "" {
		return nil
	}
	what, next := "command", "Run the command again for the others."
	switch op {
	case tasktool.Comment:
		what, next = "comment", "Send the others in a second comment."
	case tasktool.Create:
		what, next = "task", "Add the others with gc-task comment."
	}
	return fmt.Errorf("Nothing was sent. Attachments of this %s: %d, %s together.%s One %s can have %s. Use fewer or smaller files and run the command again now: you do not have to wait. %s",
		what, len(uploads), megabytes(total), large, what, tasktool.LimitText(), next)
}

// megabytes rounds up: a size that is over a limit must not look equal to it.
func megabytes(n int64) string {
	tenths := (n*10 + 1<<20 - 1) >> 20
	return fmt.Sprintf("%d.%d MB", tenths/10, tenths%10)
}

// checkLinks refuses a text with a link to a file that only this sandbox has: for each
// reader the link is dead. The adapter gives a link to an attached file its address. A
// path with no file in the sandbox can be a page of the platform, so it is good.
func checkLinks(op tasktool.Op, text, cwd string, uploads []uploadFile) (err error) {
	do := "Give the file with --attach PATH, or write"
	if op == tasktool.Doc {
		do = "A document has no files, so write"
	}
	tasktool.ReplaceLinks(text, func(target string) string {
		p, ok := tasktool.LocalPath(target)
		if !ok || err != nil || slices.ContainsFunc(uploads, func(u uploadFile) bool { return u.name == filepath.Base(p) }) {
			return target
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		} else if strings.HasPrefix(p, cwd+"/") {
			p = "" // no page has this address
		}
		st, serr := os.Stat(p)
		if p == "" || strings.HasPrefix(target, "file://") || serr == nil && st.Mode().IsRegular() {
			err = fmt.Errorf("The text has a link to %s, and nobody but you can open it. %s the path as `code` and not as a link.", target, do)
		}
		return target
	})
	return err
}

func readWorkTextFile(cwd, userPath string) (string, error) {
	workRoot, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", fmt.Errorf("work folder: %w", err)
	}
	abs := userPath
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(workRoot, userPath)
	}
	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("Cannot read %s: %w", userPath, err)
	}
	rel, err := filepath.Rel(workRoot, realPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("The file %s must be inside your work folder.", userPath)
	}
	st, err := os.Stat(realPath)
	if err != nil {
		return "", fmt.Errorf("Cannot read %s: %w", userPath, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("The path %s is not a regular file.", userPath)
	}
	if st.Size() > maxTextFileBytes {
		return "", fmt.Errorf("The file %s is larger than 200 KB.", userPath)
	}
	b, err := os.ReadFile(realPath)
	if err != nil {
		return "", fmt.Errorf("Cannot read %s: %w", userPath, err)
	}
	if len(b) > maxTextFileBytes {
		return "", fmt.Errorf("The file %s is larger than 200 KB.", userPath)
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return "", fmt.Errorf("The file %s is empty.", userPath)
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("The file %s is not valid UTF-8.", userPath)
	}
	return string(b), nil
}

type brokerErr struct {
	msg string
}

func (e *brokerErr) Error() string { return e.msg }

var errRetryTimeout = errors.New("retry timeout")

type retryer struct {
	ctx     context.Context
	client  *http.Client
	baseURL string
	token   string
	backoff []time.Duration
	limit   time.Duration // from start: the shell of the agent counts from there too
	lastTry time.Duration
	start   time.Time
	attempt int
	request string // the ID of this command, the same for each try
}

func (r *retryer) do(rq *http.Request) (*http.Response, error) {
	c := *r.client
	if left := r.limit + r.lastTry - time.Since(r.start); left < c.Timeout {
		c.Timeout = max(left, time.Millisecond)
	}
	return c.Do(rq)
}

func (r *retryer) noteFaultAndWait() error {
	if r.ctx.Err() != nil {
		return r.ctx.Err()
	}
	left := r.limit - time.Since(r.start)
	if left <= 0 {
		return errRetryTimeout
	}
	wait := min(r.backoff[min(r.attempt, len(r.backoff)-1)], left)
	r.attempt++
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-t.C:
		return nil
	}
}

func isRetryableStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func (r *retryer) uploadAll(files []uploadFile) error {
	for _, u := range files {
		if err := r.uploadOne(u); err != nil {
			return err
		}
	}
	return nil
}

func (r *retryer) uploadOne(u uploadFile) error {
	for {
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		f, err := os.Open(u.path)
		if err != nil {
			return fmt.Errorf("Cannot read %s: %w", u.name, err)
		}
		st, serr := f.Stat()
		rq, err := http.NewRequestWithContext(r.ctx, http.MethodPut, r.baseURL+"/v1/task/files/"+u.id+"?request="+r.request, f)
		if err != nil {
			f.Close()
			return err
		}
		rq.Header.Set("Authorization", "Bearer "+r.token)
		rq.Header.Set("Content-Type", "application/octet-stream")
		if serr == nil {
			rq.ContentLength = st.Size()
		}
		resp, err := r.do(rq)
		f.Close()
		if err != nil {
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			if werr := r.noteFaultAndWait(); werr != nil {
				return werr
			}
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
			return nil
		}
		if isRetryableStatus(resp.StatusCode) {
			if werr := r.noteFaultAndWait(); werr != nil {
				return werr
			}
			continue
		}
		return parseBrokerError(resp.StatusCode, b)
	}
}

func (r *retryer) postOp(op string, body []byte, uploads []uploadFile) (apiResp, error) {
	reuploadUsed := false
	for {
		if r.ctx.Err() != nil {
			return apiResp{}, r.ctx.Err()
		}
		rq, err := http.NewRequestWithContext(r.ctx, http.MethodPost, r.baseURL+"/v1/task/"+op, bytes.NewReader(body))
		if err != nil {
			return apiResp{}, err
		}
		rq.Header.Set("Authorization", "Bearer "+r.token)
		rq.Header.Set("Content-Type", "application/json")
		resp, err := r.do(rq)
		if err != nil {
			if r.ctx.Err() != nil {
				return apiResp{}, r.ctx.Err()
			}
			reuploadUsed = false
			if werr := r.noteFaultAndWait(); werr != nil {
				return apiResp{}, werr
			}
			continue
		}
		b, rerr := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
		resp.Body.Close()
		if rerr != nil {
			if r.ctx.Err() != nil {
				return apiResp{}, r.ctx.Err()
			}
			reuploadUsed = false
			if werr := r.noteFaultAndWait(); werr != nil {
				return apiResp{}, werr
			}
			continue
		}
		var ar apiResp
		_ = json.Unmarshal(b, &ar)
		switch {
		case resp.StatusCode == http.StatusOK:
			return ar, nil
		case resp.StatusCode == http.StatusGone:
			if time.Since(r.start) >= r.limit {
				return apiResp{}, errRetryTimeout
			}
			// Re-upload missing files at most once per try; a second 410 backs off.
			if !reuploadUsed && len(uploads) > 0 {
				need := uploads
				if len(ar.Missing) > 0 {
					need = nil
					for _, u := range uploads {
						if slices.Contains(ar.Missing, u.id) {
							need = append(need, u)
						}
					}
				}
				if len(need) > 0 {
					reuploadUsed = true
					if err := r.uploadAll(need); err != nil {
						return apiResp{}, err
					}
					continue
				}
			}
			reuploadUsed = false
			if werr := r.noteFaultAndWait(); werr != nil {
				return apiResp{}, werr
			}
			continue
		case isRetryableStatus(resp.StatusCode):
			reuploadUsed = false
			if werr := r.noteFaultAndWait(); werr != nil {
				return apiResp{}, werr
			}
			continue
		default:
			return apiResp{}, parseBrokerError(resp.StatusCode, b)
		}
	}
}

func (r *retryer) downloadFile(f apiRespFile, cwd, to string) (string, error) {
	destDir, err := ensureDestDir(cwd, to)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(destDir)
	if err != nil {
		return "", err
	}
	defer root.Close()

	base := filepath.Base(f.Name)
	if base == "" || base == "." || base == ".." {
		base = f.ID
	}

	for {
		if r.ctx.Err() != nil {
			return "", r.ctx.Err()
		}
		rq, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.baseURL+"/v1/task/files/"+f.ID, nil)
		if err != nil {
			return "", err
		}
		rq.Header.Set("Authorization", "Bearer "+r.token)
		resp, err := r.do(rq)
		if err != nil {
			if r.ctx.Err() != nil {
				return "", r.ctx.Err()
			}
			if werr := r.noteFaultAndWait(); werr != nil {
				return "", werr
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			resp.Body.Close()
			if isRetryableStatus(resp.StatusCode) {
				if werr := r.noteFaultAndWait(); werr != nil {
					return "", werr
				}
				continue
			}
			return "", parseBrokerError(resp.StatusCode, b)
		}
		tr := &readErrTracker{r: resp.Body}
		savedName, werr := saveExclusive(root, base, tr)
		resp.Body.Close()
		if werr != nil {
			if tr.err != nil {
				if r.ctx.Err() != nil {
					return "", r.ctx.Err()
				}
				if berr := r.noteFaultAndWait(); berr != nil {
					return "", berr
				}
				continue
			}
			return "", werr
		}
		if to == "" || to == "." {
			return savedName, nil
		}
		return filepath.Join(to, savedName), nil
	}
}

type readErrTracker struct {
	r   io.Reader
	err error
}

func (t *readErrTracker) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && err != io.EOF {
		t.err = err
	}
	return n, err
}

// checkDestDir validates that no existing path component of to is a symlink.
func checkDestDir(cwd, to string) error {
	if to == "" || to == "." {
		return nil
	}
	if filepath.IsAbs(to) {
		p := filepath.Clean(to)
		for {
			st, err := os.Lstat(p)
			if err == nil {
				if st.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("The folder %s is a symbolic link.", to)
				}
				if !st.IsDir() {
					return fmt.Errorf("The path %s is not a folder.", to)
				}
				return nil
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			parent := filepath.Dir(p)
			if parent == p {
				return nil
			}
			p = parent
		}
	}
	cur := cwd
	for _, part := range strings.Split(filepath.Clean(to), string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("The folder %s is a symbolic link.", to)
		}
		if !st.IsDir() {
			return fmt.Errorf("The path %s is not a folder.", to)
		}
	}
	return nil
}

func ensureDestDir(cwd, to string) (string, error) {
	if err := checkDestDir(cwd, to); err != nil {
		return "", err
	}
	dest := cwd
	if to != "" && to != "." {
		if filepath.IsAbs(to) {
			dest = filepath.Clean(to)
		} else {
			dest = filepath.Join(cwd, filepath.Clean(to))
		}
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return "", err
	}
	st, err := os.Lstat(dest)
	if err != nil {
		return "", err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return "", fmt.Errorf("The folder %s is not a real folder.", to)
	}
	return dest, nil
}

func saveExclusive(root *os.Root, name string, src io.Reader) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	if stem == "" {
		// Hidden file with no other dot (e.g. ".env").
		stem, ext = name, ""
	}
	for n := 1; n <= 1000; n++ {
		cand := name
		if n > 1 {
			cand = fmt.Sprintf("%s-%d%s", stem, n, ext)
		}
		// Skip existing files and symlinks (even dangling or escaping ones).
		if _, err := root.Lstat(cand); err == nil {
			continue
		}
		f, err := root.OpenFile(cand, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, cerr := io.Copy(f, src)
		err = errors.Join(cerr, f.Close())
		if err != nil {
			_ = root.Remove(cand)
			return "", err
		}
		return cand, nil
	}
	return "", fmt.Errorf("Too many files named %s.", name)
}

func parseBrokerError(status int, body []byte) error {
	var ar apiResp
	if json.Unmarshal(body, &ar) == nil && strings.TrimSpace(ar.Error) != "" {
		return &brokerErr{msg: strings.TrimSpace(ar.Error)}
	}
	if status == http.StatusNotFound {
		// Groundcrew went back to a version with no gc-task during this run. A second
		// try has no use.
		return errRetryTimeout
	}
	if s := strings.TrimSpace(string(body)); s != "" && len(s) < 300 {
		return &brokerErr{msg: s}
	}
	return &brokerErr{msg: fmt.Sprintf("broker returned HTTP %d", status)}
}

func failCall(stderr io.Writer, ctx context.Context, err error, req tasktool.Request, uploads []uploadFile, textBody string) int {
	if errors.Is(err, errRetryTimeout) {
		fmt.Fprintln(stderr, timeoutMessage(req, uploads, textBody))
		return 1
	}
	if ctx.Err() != nil {
		return 1
	}
	fmt.Fprintln(stderr, err)
	return 1
}

func timeoutMessage(req tasktool.Request, uploads []uploadFile, textBody string) string {
	switch req.Op {
	case tasktool.Show, tasktool.Comments, tasktool.History, tasktool.File, tasktool.Find, tasktool.People:
		return "The task platform does not answer. Try again later, or report what you could not read in your last answer."
	case tasktool.Wake, tasktool.Doc:
		if act, _ := req.Args["action"].(string); act == "list" || act == "get" || act == "find" {
			return "The task platform does not answer. Try again later, or report what you could not read in your last answer."
		}
	}
	msg := "The task platform does not answer. Write the text in your last answer: it becomes a comment."
	var notDone []string
	if strings.Contains(textBody, "](mention://") ||
		req.Args["steer"] != nil || req.Args["steer_active"] != nil ||
		req.Args["assignee"] != nil || req.Args["assignee_id"] != nil {
		notDone = append(notDone, "the handover")
	}
	if len(uploads) > 0 {
		notDone = append(notDone, "the attachment")
	}
	if req.Op == tasktool.Status || req.Args["status"] != nil {
		notDone = append(notDone, "the status")
	}
	switch req.Op {
	case tasktool.Ask:
		notDone = append(notDone, "the question card")
	case tasktool.Create:
		notDone = append(notDone, "creating the task")
	case tasktool.Outcome:
		notDone = append(notDone, "recording the outcome")
	case tasktool.Wake:
		notDone = append(notDone, "the wake-up")
	case tasktool.Doc:
		notDone = append(notDone, "the change of the document")
	}
	if len(notDone) > 0 {
		msg += " These things are NOT done and your last answer cannot do them: " + strings.Join(notDone, ", ") + "."
	}
	return msg
}

func writeIndentedJSON(stdout, stderr io.Writer, v any) int {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = stdout.Write(append(b, '\n'))
	return 0
}

func writeRawIndentedJSON(stdout, stderr io.Writer, raw json.RawMessage) int {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		fmt.Fprintln(stderr, "broker returned invalid JSON:", err)
		return 1
	}
	buf.WriteByte('\n')
	_, _ = stdout.Write(buf.Bytes())
	return 0
}

func randomHex32() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
