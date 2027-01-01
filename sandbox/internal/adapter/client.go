package adapter

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
)

// The waits of the client. They are variables so that tests can make them short.
var (
	// EventRetry is the pause before an event that had an error is tried again,
	// and EventRetryFor the time after which the client gives it up.
	EventRetry    = 30 * time.Second
	EventRetryFor = 24 * time.Hour
	// ConnectPause is the first pause before a new connection. Each next one is
	// two times longer, to ConnectPauseMax.
	ConnectPause    = time.Second
	ConnectPauseMax = 30 * time.Second
	// StreamQuiet is the time with no frame after which the client leaves a
	// stream. The broker sends a ping each 20 seconds.
	StreamQuiet = 60 * time.Second
)

const (
	postTimeout  = 30 * time.Second
	callTimeout  = 60 * time.Second // the broker waits this long for page.action, less for the others
	eventsAtOnce = 8
	// endedKept is the number of ended events that the client knows. The broker
	// sends an event again when an ack was lost.
	endedKept = 1000
	frameMax  = 4 << 20
)

// Client connects an adapter to the broker.
type Client struct {
	URL      string // http://broker:8090
	Platform string
	// Token gives the token of the platform. The client asks before each request,
	// so a new token file counts at once.
	Token func() (string, error)
	// Calls has a handler for each method. See Method.
	Calls map[string]func(ctx context.Context, params json.RawMessage) (any, error)
	// Event does the work of an event: it starts the agent of the task again. With
	// nil, the broker gets the ack. With an error, the client tries it again.
	// Events of different keys run at the same time, events of one key in order.
	Event func(ctx context.Context, e Event) error
	// DoneFile keeps the IDs of the events whose work is done ("": only in memory).
	// The broker sends an event again when the adapter stops before the ack; with the
	// file, the next start of the adapter does its work not a second time.
	DoneFile string
	// SkillsChanged runs at the start of a stream and when the tool skills of
	// the broker may have changed (nil: no effect).
	SkillsChanged func()

	featMu   sync.Mutex
	features map[string]bool // nil: there is no stream
}

// HasFeature tells if the broker of the current stream has the feature
// (FeaturesHeader). connected is false while there is no stream: then nobody knows.
func (c *Client) HasFeature(name string) (has, connected bool) {
	c.featMu.Lock()
	defer c.featMu.Unlock()
	return c.features[name], c.features != nil
}

func (c *Client) setFeatures(features map[string]bool) {
	c.featMu.Lock()
	defer c.featMu.Unlock()
	c.features = features
}

func parseFeatures(header string) map[string]bool {
	features := map[string]bool{}
	for f := range strings.SplitSeq(header, ",") {
		features[strings.TrimSpace(f)] = true
	}
	return features
}

// Method makes a handler for Client.Calls from a function with typed params.
func Method[P, R any](f func(ctx context.Context, p P) (R, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p P
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return f(ctx, p)
	}
}

// Run serves events and calls until ctx ends. It connects again after a fault.
func (c *Client) Run(ctx context.Context) error {
	w := &events{c: c, ctx: ctx, slots: make(chan struct{}, eventsAtOnce), queue: map[Key][]Event{}, known: map[string]bool{}, acking: map[string]bool{}}
	w.load()
	defer w.wg.Wait()
	pause, last := ConnectPause, ""
	for {
		start := time.Now()
		err := c.stream(ctx, w)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) >= ConnectPauseMax {
			pause, last = ConnectPause, ""
		}
		if err.Error() != last { // a broker that is away gives one line, not one for each try
			last = err.Error()
			log.Printf("adapter %s: no connection to the broker: %v", c.Platform, err)
		}
		if !sleep(ctx, pause) {
			return ctx.Err()
		}
		pause = min(2*pause, ConnectPauseMax)
	}
}

// Runs gives a client for the runs of the platform. The body of a run is a
// wire.RunRequest: with a Prompt, the broker makes the folders and starts the program.
func (c *Client) Runs() (runclient.Client, error) {
	tok, err := c.Token()
	return runclient.Client{URL: c.URL, Token: tok}, err
}

// SetOff tells the broker that the person took the connection to the platform
// away, or that it is there again. While it is off, the broker deletes sandboxes
// with no run for 24 hours. So do not use it for a fault.
func (c *Client) SetOff(ctx context.Context, off bool) error {
	return c.send(ctx, "PUT", "off", map[string]bool{"off": off})
}

// Skills asks the broker which tool skills the agents of the platform get, and
// for their texts.
func (c *Client) Skills(ctx context.Context, req SkillsRequest) (SkillsAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, postTimeout)
	defer cancel()
	b, err := json.Marshal(req)
	if err != nil {
		return SkillsAnswer{}, err
	}
	resp, err := c.request(ctx, http.MethodPost, "/v1/skills/render", b)
	if err != nil {
		return SkillsAnswer{}, err
	}
	defer resp.Body.Close()
	var ans SkillsAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, frameMax)).Decode(&ans); err != nil {
		return SkillsAnswer{}, fmt.Errorf("bad skills answer: %w", err)
	}
	return ans, nil
}

// stream opens the stream and serves it to its end. It never gives nil.
func (c *Client) stream(ctx context.Context, w *events) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(StreamQuiet, func() { cancel(errors.New("the stream is quiet")) })
	defer quiet.Stop()
	resp, err := c.do(ctx, "GET", "stream", nil)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	defer resp.Body.Close()
	c.setFeatures(parseFeatures(resp.Header.Get(FeaturesHeader)))
	defer c.setFeatures(nil)
	log.Printf("adapter %s: connected to the broker", c.Platform)
	in := bufio.NewScanner(resp.Body)
	in.Buffer(nil, frameMax)
	name := ""
	for in.Scan() {
		quiet.Reset(StreamQuiet)
		line := in.Text()
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = v
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		switch name {
		case "event":
			var e Event
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				return fmt.Errorf("bad event: %w", err)
			}
			w.take(e)
		case "call":
			var q Call
			if err := json.Unmarshal([]byte(data), &q); err != nil {
				return fmt.Errorf("bad call: %w", err)
			}
			w.wg.Go(func() { c.answer(ctx, q) })
		case "skills":
			if c.SkillsChanged != nil {
				w.wg.Go(c.SkillsChanged)
			}
		}
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err := in.Err(); err != nil {
		return err
	}
	return errors.New("the broker ended the stream")
}

func (c *Client) answer(ctx context.Context, q Call) {
	var a Answer
	h := c.Calls[q.Method]
	switch {
	case h == nil && q.Method == PageViewMethod: // the broker asks each adapter
		a.Result = json.RawMessage("{}")
	case h == nil && q.Method == TaskToolMethod:
		a.Error = ErrUnsupported.Error()
	case h == nil:
		a.Error = "unknown method " + q.Method
	default:
		callCtx, cancel := context.WithTimeout(ctx, callTimeout)
		v, err := h(callCtx, q.Params)
		cancel()
		if err == nil {
			a.Result, err = json.Marshal(v)
		}
		if err != nil {
			a.Error = err.Error()
		}
	}
	if err := c.send(ctx, "POST", "calls/"+q.ID, a); err != nil {
		log.Printf("adapter %s: the answer to %s did not get to the broker: %v", c.Platform, q.Method, err)
	}
}

func (c *Client) ack(ctx context.Context, id string) error {
	return c.send(ctx, "POST", "ack", map[string][]string{"ids": {id}})
}

func (c *Client) send(ctx context.Context, method, path string, body any) error {
	ctx, cancel := context.WithTimeout(ctx, postTimeout)
	defer cancel()
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := c.do(ctx, method, path, b)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// GetFile downloads a file that a sandbox uploaded for this platform's run.
func (c *Client) GetFile(ctx context.Context, id string) (io.ReadCloser, error) {
	if id == "" {
		return nil, errors.New("file ID is empty")
	}
	resp, err := c.requestStream(ctx, http.MethodGet, "/v1/adapters/"+c.Platform+"/files/"+url.PathEscape(id), "", nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// PutFile uploads a file to the broker before answering task.tool with it.
func (c *Client) PutFile(ctx context.Context, id string, r io.Reader) error {
	if id == "" {
		return errors.New("file ID is empty")
	}
	resp, err := c.requestStream(ctx, http.MethodPut, "/v1/adapters/"+c.Platform+"/files/"+url.PathEscape(id), "application/octet-stream", r)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// do sends a request to a route of this adapter. An answer that is not a success
// is an error.
func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	return c.request(ctx, method, "/v1/adapters/"+c.Platform+"/"+path, body)
}

func (c *Client) request(ctx context.Context, method, fullPath string, body []byte) (*http.Response, error) {
	var r io.Reader
	ctype := ""
	if body != nil {
		r = bytes.NewReader(body)
		ctype = "application/json"
	}
	return c.requestStream(ctx, method, fullPath, ctype, r)
}

func (c *Client) requestStream(ctx context.Context, method, fullPath, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.URL+fullPath, body)
	if err != nil {
		return nil, err
	}
	tok, err := c.Token()
	if err != nil {
		return nil, fmt.Errorf("the token of the adapter: %w", err)
	}
	req.Header.Set("X-GC-Token", tok)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, &StatusError{Status: resp.StatusCode, Text: fmt.Sprintf("the broker answered %s: %s", resp.Status, strings.TrimSpace(string(text)))}
	}
	return resp, nil
}

// StatusError is an answer of the broker that is not a success.
type StatusError struct {
	Status int
	Text   string
}

func (e *StatusError) Error() string { return e.Text }

// MakeToken writes a new token to file if there is none. The file is in memory, and the
// broker reads it there (compose.yml of the adapter). A file that a person or an older
// version made stays: it is not empty.
func MakeToken(file string) error {
	if b, err := os.ReadFile(file); err == nil && len(bytes.TrimSpace(b)) > 0 {
		return nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	return filestore.Write(file, []byte(hex.EncodeToString(b)+"\n"))
}

// events does the work of the events. It stays while connections come and go.
type events struct {
	c     *Client
	ctx   context.Context // of Run, not of one connection
	wg    sync.WaitGroup
	slots chan struct{}

	mu     sync.Mutex
	queue  map[Key][]Event // a key is there while its worker runs
	known  map[string]bool // the IDs in queue, and the last ones that ended
	acking map[string]bool // the IDs whose ack is in progress; true: the event came again since its start
	ended  []string        // the oldest first
}

func (w *events) load() {
	if w.c.DoneFile == "" {
		return
	}
	b, err := os.ReadFile(w.c.DoneFile)
	if err == nil {
		err = json.Unmarshal(b, &w.ended)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("adapter %s: the file with the events that are done is not used: %v", w.c.Platform, err)
	}
	for _, id := range w.ended {
		w.known[id] = true
	}
}

// save writes DoneFile. w.mu is held. With a fault, only a stop before the ack can do
// the work of an event two times.
func (w *events) save() {
	if w.c.DoneFile == "" {
		return
	}
	b, err := json.Marshal(w.ended)
	if err == nil {
		err = filestore.Write(w.c.DoneFile, b)
	}
	if err != nil {
		log.Printf("adapter %s: keep the events that are done: %v", w.c.Platform, err)
	}
}

// take gets an event from the stream. One that the client knows already comes
// again after a new connection, or because its ack was lost.
func (w *events) take(e Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.known[e.ID] {
		if _, acks := w.acking[e.ID]; acks {
			w.acking[e.ID] = true // the broker can have that ack already, so this one needs its own
		} else if slices.Contains(w.ended, e.ID) {
			w.acking[e.ID] = false
			w.wg.Go(func() { w.ack(e.ID) })
		}
		return
	}
	w.known[e.ID] = true
	q, works := w.queue[e.Key]
	w.queue[e.Key] = append(q, e)
	if !works {
		w.wg.Go(func() { w.work(e.Key) })
	}
}

// work does the events of one key until there is no more.
func (w *events) work(k Key) {
	for {
		w.mu.Lock()
		if len(w.queue[k]) == 0 {
			delete(w.queue, k)
			w.mu.Unlock()
			return
		}
		e := w.queue[k][0]
		w.mu.Unlock()

		if !w.do(e) {
			return
		}

		w.mu.Lock()
		w.queue[k] = w.queue[k][1:]
		w.ended = append(w.ended, e.ID)
		if len(w.ended) > endedKept {
			delete(w.known, w.ended[0])
			w.ended = w.ended[1:]
		}
		w.save()
		w.acking[e.ID] = false
		w.mu.Unlock()
		if !w.ack(e.ID) {
			return
		}
	}
}

// ack sends the ack of id until the broker accepts it or Run ends. It sends one more
// when the event came again in that time.
func (w *events) ack(id string) bool {
	for {
		if err := w.c.ack(w.ctx, id); err != nil {
			log.Printf("adapter %s: the ack of the event %s did not get to the broker: %v", w.c.Platform, id, err)
			if !sleep(w.ctx, EventRetry) {
				return false
			}
			continue
		}
		w.mu.Lock()
		again := w.acking[id]
		if again {
			w.acking[id] = false
		} else {
			delete(w.acking, id)
		}
		w.mu.Unlock()
		if !again {
			return true
		}
	}
}

// do gives e to the adapter until it has no error. It is false when the client
// stops before that.
func (w *events) do(e Event) bool {
	if w.c.Event == nil {
		return true
	}
	for first := time.Now(); ; {
		w.slots <- struct{}{}
		err := w.c.Event(w.ctx, e)
		<-w.slots
		if err == nil {
			return true
		}
		if time.Since(first) >= EventRetryFor {
			log.Printf("adapter %s: gave up the event %s (%s): %v", w.c.Platform, e.ID, e.Type, err)
			return true
		}
		log.Printf("adapter %s: the event %s (%s) had an error, and is tried again: %v", w.c.Platform, e.ID, e.Type, err)
		if !sleep(w.ctx, EventRetry) {
			return false
		}
	}
}

// sleep is false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
