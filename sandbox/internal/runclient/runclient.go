// Package runclient is the client of the broker run API: it starts a run
// with a POST and relays the stream of the run. claude-shim and groundcrew
// use it.
package runclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Timeouts for the broker calls. The established stream has no deadline.
// PostTimeout covers the POST, which waits for the broker to create or
// resume the sandbox and upload the run env file. They are variables so
// that tests can make them short.
var (
	DialTimeout      = 30 * time.Second
	PostTimeout      = 5 * time.Minute
	HandshakeTimeout = 30 * time.Second
	// BrokerWait is how long a run start waits for a broker that does not
	// answer (an update takes some seconds, a restart of the computer some
	// minutes). Without it, the runs that the daemon starts in that time all
	// fail at once.
	BrokerWait       = 5 * time.Minute
	BrokerRetryPause = time.Second
	// ResumeWait is how long a run waits for the broker to come back.
	ResumeWait = 10 * time.Minute
)

// Client holds the address and the token of the broker.
type Client struct {
	// URL is the base URL of the broker, for example http://broker:8090.
	URL string
	// Token is the broker token (header X-GC-Token).
	Token string
	// Unwanted reports that the caller does not want the run anymore. Run asks
	// after the POST, before it opens the stream. With true, Run releases the
	// run, the program does not start, and Run returns ErrUnwanted. nil: the
	// run is always wanted.
	Unwanted func() bool
	// Answer gets the answer of the broker to the POST, before Run opens the stream
	// (optional). When it gives an error or a body, Run releases the run, and its
	// program does not start. The error is then the error of Run. With a body, Run starts
	// a run with this body.
	Answer func(answer []byte) (body []byte, err error)
	// OnStart gets the ID of the run before its program starts (optional). With
	// it, Resume can continue the run in a new process.
	OnStart func(runID string)
	// Keep gives the position that the client confirms to the broker (optional).
	// The broker does not have the output before it any more, so a client that
	// can continue in a new process must have it on the disk. Keep gets the
	// output that was written. nil: all of it.
	Keep func(Position) Position
	// Leave closes when the client leaves the run, which continues (optional).
	// The result is ErrLeft.
	Leave <-chan struct{}
	// Away gets the ID of a run that got a signal while there is no connection
	// to the broker (optional, one call). A caller that can be killed before the
	// broker is back starts a process there that calls Stop.
	Away func(runID string)
}

// Position is the number of output bytes that a client has.
type Position struct {
	Stdout, Stderr int64
}

// ErrUnwanted says that the run was released before its program started.
var ErrUnwanted = errors.New("the run was released before the program started")

// ErrLeft says that the client left, and that the run continues.
var ErrLeft = errors.New("the client left the run")

// Limit is a usage limit of the subscription that stopped a run.
type Limit struct {
	// Program is the program at its limit. It can be empty.
	Program string
	// Until is the time when the limit ends. It is zero when the broker
	// does not know the time.
	Until time.Time
	// Guess says that the provider gave no time: Until is only the time when the
	// broker permits runs again.
	Guess bool
	// Reason is the text for the person.
	Reason string
}

// Result is the result of a run that got to its end.
type Result struct {
	// ExitCode is the exit code of the program, or 130 or 143 when the
	// stream closed after a signal.
	ExitCode int
	// Limit is not nil when the broker sent a limit frame: the run stopped
	// at a usage limit.
	Limit *Limit
	// Signaled is true when a signal was sent to the run.
	Signaled bool
}

// StatusError is an answer of the broker to the POST that is not a success.
type StatusError struct {
	// Status is the status line, for example "429 Too Many Requests".
	Status string
	Code   int
	// Body is the start of the answer body.
	Body []byte
}

func (e *StatusError) Error() string {
	b := e.Body
	if len(b) > 512 {
		b = b[:512]
	}
	return fmt.Sprintf("broker returned %s: %s", e.Status, strings.TrimSpace(strings.ReplaceAll(string(b), "\n", " ")))
}

// Limit returns the usage limit of a 429 answer with the code LIMIT, or nil.
func (e *StatusError) Limit() *Limit {
	if e.Code != http.StatusTooManyRequests {
		return nil
	}
	var v struct {
		Code    string `json:"code"`
		Program string `json:"program"`
		Until   string `json:"until"`
		Reason  string `json:"reason"`
		Guess   bool   `json:"guess"`
	}
	if json.Unmarshal(e.Body, &v) != nil || v.Code != "LIMIT" {
		return nil
	}
	return &Limit{Program: v.Program, Until: parseTime(v.Until), Reason: v.Reason, Guess: v.Guess}
}

// Locked reports if the answer is 503 with the code LOCKED (the broker waits
// for its secret store key).
func (e *StatusError) Locked() bool {
	if e.Code != http.StatusServiceUnavailable {
		return false
	}
	var v struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(e.Body, &v) == nil && v.Code == "LOCKED"
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}
	}
	return t
}

// tryAgain reports if a POST with this error can have a second try: there was no
// connection, or it broke before the answer. That is safe, because the program
// starts only when the client opens the stream. The broker ends a run that
// nobody streams.
func tryAgain(err error) bool {
	var ne net.Error
	return !errors.As(err, &ne) || !ne.Timeout() || isDial(err)
}

func isDial(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// Run POSTs body to the broker endpoint ("/v1/runs" or "/v1/probes") and
// relays the run it starts: stdin goes to the run, the output of the run
// goes to stdout and stderr, and each signal from sigs goes to the run.
// An error means that there is no exit code of the program. A *StatusError
// is the error for an answer to the POST that is not a success.
func (c Client) Run(stdin io.Reader, stdout, stderr io.Writer, endpoint string, body []byte, sigs <-chan os.Signal) (Result, error) {
	broker := strings.TrimRight(c.URL, "/")
	if broker == "" {
		return Result{}, errors.New("BROKER_URL is empty")
	}
	in := newInput(stdin) // one time: a new start of the run needs all of it
	defer in.close()
	for try := 1; ; try++ {
		id, err := c.start(broker, endpoint, body, sigs)
		if err != nil {
			return Result{}, err
		}
		if c.OnStart != nil {
			c.OnStart(id)
		}
		res, err := c.follow(broker, id, Position{}, false, in, stdout, stderr, sigs)
		// The broker started again before the stream was open, and no program
		// ran.
		if errors.Is(err, errUnknownRun) && try < maxStarts {
			continue
		}
		return res, err
	}
}

// maxStarts bounds the starts of one run.
const maxStarts = 5

// Resume continues a run of a process that is gone. pos is the output that it
// has. stdin is only for a program that did not get the end of its input.
func (c Client) Resume(stdin io.Reader, stdout, stderr io.Writer, runID string, pos Position, sigs <-chan os.Signal) (Result, error) {
	broker := strings.TrimRight(c.URL, "/")
	if broker == "" {
		return Result{}, errors.New("BROKER_URL is empty")
	}
	in := newInput(stdin)
	defer in.close()
	return c.follow(broker, runID, pos, true, in, stdout, stderr, sigs)
}

// start gives the ID of a run that is ready.
func (c Client) start(broker, endpoint string, body []byte, sigs <-chan os.Signal) (string, error) {
	id, answer, err := c.post(broker, endpoint, body, sigs)
	if err != nil {
		return "", err
	}
	if c.Answer != nil {
		next, err := c.Answer(answer)
		if err != nil || next != nil {
			c.release(broker, id)
		}
		if err != nil {
			return "", err
		}
		if next != nil {
			if id, _, err = c.post(broker, endpoint, next, sigs); err != nil {
				return "", err
			}
		}
	}
	if c.Unwanted != nil && c.Unwanted() {
		c.release(broker, id)
		return "", ErrUnwanted
	}
	return id, nil
}

// release tells the broker that nobody opens the stream of the run. When this does not
// get there, the broker ends the run after a time limit.
func (c Client) release(broker, id string) {
	req, err := http.NewRequest(http.MethodDelete, broker+"/v1/runs/"+url.PathEscape(id), nil)
	if err != nil {
		return
	}
	req.Header.Set("X-GC-Token", c.Token)
	hc := &http.Client{Timeout: DialTimeout}
	defer hc.CloseIdleConnections()
	if resp, err := hc.Do(req); err == nil {
		resp.Body.Close()
	}
}

// post does the POST. It gives the ID of the run and the answer.
func (c Client) post(broker, endpoint string, body []byte, sigs <-chan os.Signal) (string, []byte, error) {
	hc := &http.Client{Timeout: PostTimeout, Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: DialTimeout}).DialContext,
		TLSHandshakeTimeout: DialTimeout,
	}}
	defer hc.CloseIdleConnections()
	post := func() (*http.Response, []byte, error) {
		req, err := http.NewRequest(http.MethodPost, broker+endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GC-Token", c.Token)
		resp, err := hc.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		return resp, b, err
	}
	var resp *http.Response
	var b []byte
	for end := time.Now().Add(BrokerWait); ; {
		var err error
		if resp, b, err = post(); err == nil {
			break
		}
		if !tryAgain(err) || !time.Now().Before(end) {
			return "", nil, fmt.Errorf("broker request: %w", err)
		}
		select {
		case <-sigs:
			return "", nil, fmt.Errorf("stopped during the wait for the broker: %w", err)
		case <-time.After(BrokerRetryPause):
		}
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", nil, &StatusError{Status: resp.Status, Code: resp.StatusCode, Body: b}
	}
	var rr struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(b, &rr); err != nil || rr.RunID == "" {
		return "", nil, errors.New("broker returned no run_id")
	}
	return rr.RunID, b, nil
}

// Stop ends a run with no client: the broker stops its program. It waits for a
// broker that does not answer.
func (c Client) Stop(runID string) error {
	hc := &http.Client{Timeout: PostTimeout, Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: DialTimeout}).DialContext}}
	defer hc.CloseIdleConnections()
	for end := time.Now().Add(ResumeWait); ; time.Sleep(BrokerRetryPause) {
		req, err := http.NewRequest(http.MethodDelete, strings.TrimRight(c.URL, "/")+"/v1/runs/"+url.PathEscape(runID), nil)
		if err != nil {
			return err
		}
		req.Header.Set("X-GC-Token", c.Token)
		resp, err := hc.Do(req)
		if err == nil {
			resp.Body.Close()
			switch {
			case resp.StatusCode < 300, resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusGone:
				return nil // it ends, or it ended
			case resp.StatusCode < 500:
				return &StatusError{Status: resp.Status, Code: resp.StatusCode}
			}
			err = errors.New(resp.Status)
		}
		if !time.Now().Before(end) {
			return fmt.Errorf("stop of the run: %w", err)
		}
	}
}
