package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// attachEnv is gc-task with a real broker and a task platform that keeps its comments. As
// Multica does, it makes one comment for each request ID.
type attachEnv struct {
	*e2eEnv
	t    *testing.T
	work string
	opts runOptions
	net  *attachNet

	mu       sync.Mutex
	order    []string // request IDs
	comments map[string]attachComment
}

type attachComment struct {
	text  string
	files map[string][sha256.Size]byte
}

// attachNet is the connection of gc-task. It counts the requests and can break them.
type attachNet struct {
	mu    sync.Mutex
	puts  int
	onPut func(n int, rq *http.Request)
	lose  bool // the answer of the next operation does not arrive
}

func (n *attachNet) RoundTrip(rq *http.Request) (*http.Response, error) {
	n.mu.Lock()
	lose := n.lose && rq.Method == http.MethodPost
	if lose {
		n.lose = false
	}
	if rq.Method == http.MethodPut {
		n.puts++
		if n.onPut != nil {
			n.onPut(n.puts, rq)
		}
	}
	n.mu.Unlock()
	resp, err := http.DefaultTransport.RoundTrip(rq)
	if lose && err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return nil, errors.New("the connection broke before the answer")
	}
	return resp, err
}

func (n *attachNet) uploads() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.puts
}

func newAttachEnv(t *testing.T) *attachEnv {
	t.Helper()
	e := &attachEnv{e2eEnv: newE2EEnv(t), t: t, work: t.TempDir(), net: &attachNet{}, comments: map[string]attachComment{}}
	k := key.Key{Platform: "acme", Scope: "ws-1", Agent: "ag-1", Kind: key.KindTask, TaskID: "T-1"}
	r, err := e.cur.manager.StartRun(context.Background(), wire.RunRequest{
		Key: k, Argv: []string{"-p", "hi"}, Cwd: "/work/ws/p-acme/" + k.ID(), ExternalRunID: "ext-1", TaskTool: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !e.cur.manager.SetSession(r.ID, "sess-1") {
		t.Fatal("SetSession failed")
	}
	var ac *adapter.Client
	ac = &adapter.Client{
		URL: e.runSw.url(), Platform: "acme", Token: func() (string, error) { return e2eAcmeToken, nil },
		Calls: map[string]func(context.Context, json.RawMessage) (any, error){
			adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
				return e.comment(ctx, ac, p)
			}),
		},
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ac.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		<-done
	})
	e.waitConnected(e.cur)
	e.opts = runOptions{
		baseURL: e.apiSw.url(), token: e.fs.jobTokenForRun(t, r.ID), cwd: e.work,
		backoff: []time.Duration{5 * time.Millisecond, 20 * time.Millisecond, 50 * time.Millisecond}, retryLimit: time.Minute,
		client: &http.Client{Transport: e.net},
	}
	e.write("evidence.md", "All scenarios pass.")
	return e
}

func (e *attachEnv) comment(ctx context.Context, ac *adapter.Client, p adapter.ToolParams) (adapter.ToolResult, error) {
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(p.Args, &args); err != nil {
		return adapter.ToolResult{}, err
	}
	if strings.Contains(args.Text, "REFUSE") {
		return adapter.ToolResult{Refused: "There is no task T-9 in this workspace."}, nil
	}
	files := map[string][sha256.Size]byte{}
	for _, f := range p.Files {
		rc, err := ac.GetFile(ctx, f.ID)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		h := sha256.New()
		_, err = io.Copy(h, rc)
		rc.Close()
		if err != nil {
			return adapter.ToolResult{}, err
		}
		files[f.Name] = [sha256.Size]byte(h.Sum(nil))
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, has := e.comments[p.RequestID]; !has {
		e.comments[p.RequestID] = attachComment{args.Text, files}
		e.order = append(e.order, p.RequestID)
	}
	n := 1
	for e.order[n-1] != p.RequestID {
		n++
	}
	return adapter.ToolResult{Result: json.RawMessage(fmt.Sprintf(`{"id":"comment-%d"}`, n))}, nil
}

func (e *attachEnv) write(name, data string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.work, name), []byte(data), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// shots makes n small files and gives their names.
func (e *attachEnv) shots(prefix string, n int) (names []string) {
	for i := range n {
		name := fmt.Sprintf("%s-%02d.png", prefix, i+1)
		e.write(name, "picture "+name)
		names = append(names, name)
	}
	return names
}

// video makes a file of this size.
func (e *attachEnv) video(name string, size int64) string {
	e.t.Helper()
	e.write(name, name)
	if err := os.Truncate(filepath.Join(e.work, name), size); err != nil {
		e.t.Fatal(err)
	}
	return name
}

// send runs gc-task comment, and logs it as an agent sees it.
func (e *attachEnv) send(ctx context.Context, body string, files []string) (code int, stdout, stderr string) {
	e.t.Helper()
	args := []string{"comment", "--file", body}
	for _, f := range files {
		args = append(args, "--attach", f)
	}
	var out, errb bytes.Buffer
	before := e.net.uploads()
	code = run(ctx, args, e.opts, &out, &errb)
	e.t.Logf("$ gc-task comment --file %s   (%d x --attach)\n%s%sexit code %d, %d uploads, %d comments on the task",
		body, len(files), out.String(), errb.String(), code, e.net.uploads()-before, len(e.all()))
	return code, out.String(), errb.String()
}

func (e *attachEnv) all() (list []attachComment) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range e.order {
		list = append(list, e.comments[id])
	}
	return list
}

// want checks the number of comments, and that the last one has the text and all files.
func (e *attachEnv) want(n int, text string, files []string) {
	e.t.Helper()
	list := e.all()
	if len(list) != n {
		e.t.Fatalf("the task has %d comments, want %d", len(list), n)
	}
	last := list[n-1]
	if last.text != text || len(last.files) != len(files) {
		e.t.Fatalf("the comment has %d bytes of text and %d files, want %d and %d", len(last.text), len(last.files), len(text), len(files))
	}
	for _, name := range files {
		f, err := os.Open(filepath.Join(e.work, name))
		if err != nil {
			e.t.Fatal(err)
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			e.t.Fatal(err)
		}
		if last.files[name] != [sha256.Size]byte(h.Sum(nil)) {
			e.t.Fatalf("the file %s did not arrive as it is", name)
		}
	}
}

const attachText = "All scenarios pass."

func TestAttachmentsTooManyThenFewer(t *testing.T) {
	e := newAttachEnv(t)
	files := e.shots("shot", 21)

	code, _, stderr := e.send(t.Context(), "evidence.md", files)
	if code != 1 || e.net.uploads() != 0 || len(e.all()) != 0 {
		t.Fatalf("21 files: code=%d uploads=%d comments=%d, want a refusal before the first upload", code, e.net.uploads(), len(e.all()))
	}
	for _, want := range []string{"Nothing was sent.", "Attachments of this comment: 21,", "One comment can have at most 20 attachments, 50 MB each and 100 MB together.", "you do not have to wait", "Send the others in a second comment."} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the error has no %q: %s", want, stderr)
		}
	}

	if code, _, stderr := e.send(t.Context(), "evidence.md", files[:20]); code != 0 {
		t.Fatalf("20 files directly after it: code=%d %s", code, stderr)
	}
	e.want(1, attachText, files[:20])
}

func TestAttachmentsTextIsNotAnAttachment(t *testing.T) {
	e := newAttachEnv(t)
	text := strings.Repeat("A long report. ", 13000)
	e.write("long.md", text)
	files := e.shots("shot", 20)
	if code, _, stderr := e.send(t.Context(), "long.md", files); code != 0 {
		t.Fatalf("a text of %d bytes and 20 files: code=%d %s", len(text), code, stderr)
	}
	e.want(1, text, files)
	if n := e.net.uploads(); n != 20 {
		t.Fatalf("%d uploads, want 20", n)
	}
}

func TestAttachmentsTooLarge(t *testing.T) {
	e := newAttachEnv(t)
	files := []string{e.video("one.mp4", 40<<20), e.video("two.mp4", 40<<20), e.video("three.mp4", 21<<20)}
	code, _, stderr := e.send(t.Context(), "evidence.md", files)
	if code != 1 || e.net.uploads() != 0 || !strings.Contains(stderr, "Attachments of this comment: 3, 101.0 MB together.") {
		t.Fatalf("101 MB: code=%d uploads=%d %s", code, e.net.uploads(), stderr)
	}
	if code, _, stderr := e.send(t.Context(), "evidence.md", files[:2]); code != 0 {
		t.Fatalf("80 MB directly after it: code=%d %s", code, stderr)
	}
	e.want(1, attachText, files[:2])

	before := e.net.uploads()
	code, _, stderr = e.send(t.Context(), "evidence.md", []string{e.video("long.mp4", 50<<20+1)})
	if code != 1 || e.net.uploads() != before || !strings.Contains(stderr, "The file long.mp4 has 50.1 MB.") {
		t.Fatalf("a file over 50 MB: code=%d %s", code, stderr)
	}
}

// cutBody gives the first half of a file, and then waits.
type cutBody struct {
	io.ReadCloser
	left    int
	half    chan<- struct{}
	release <-chan struct{}
}

func (b *cutBody) Read(p []byte) (int, error) {
	if b.left <= 0 && b.half != nil {
		b.half <- struct{}{}
		b.half = nil
		<-b.release
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= n
	return n, err
}

func TestAttachmentsBrokerRestartsInAnUpload(t *testing.T) {
	e := newAttachEnv(t)
	files := e.shots("shot", 20)
	e.write(files[9], strings.Repeat("one part of a video ", 100000))
	half, release := make(chan struct{}, 1), make(chan struct{})
	e.net.onPut = func(n int, rq *http.Request) {
		if n == 10 {
			rq.Body = &cutBody{ReadCloser: rq.Body, left: 1 << 20, half: half, release: release}
		}
	}
	done := make(chan int, 1)
	go func() {
		code, _, _ := e.send(context.Background(), "evidence.md", files)
		done <- code
	}()
	select {
	case <-half:
	case code := <-done:
		t.Fatalf("gc-task ended before the restart: code=%d", code)
	}
	// The broker has a part of the file.
	for {
		parts, err := filepath.Glob(filepath.Join(e.home, "task-files", "*", "in", ".tmp-*"))
		if err != nil {
			t.Fatal(err)
		}
		if len(parts) == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	b := e.replaceBroker()
	close(release)
	e.waitConnected(b)
	if code := <-done; code != 0 {
		t.Fatalf("code=%d", code)
	}
	e.want(1, attachText, files)
}

func TestAttachmentsAnswerIsLost(t *testing.T) {
	e := newAttachEnv(t)
	files := e.shots("shot", 20)
	e.net.lose = true
	code, stdout, stderr := e.send(t.Context(), "evidence.md", files)
	if code != 0 || !strings.Contains(stdout, "comment-1") {
		t.Fatalf("code=%d %s%s", code, stdout, stderr)
	}
	if n := e.net.uploads(); n != 40 {
		t.Fatalf("%d uploads, want 40: the broker had no files for the second try", n)
	}
	e.want(1, attachText, files)
}

func TestAttachmentsTwoFullComments(t *testing.T) {
	e := newAttachEnv(t)
	for n, name := range []string{"first", "second"} {
		files := e.shots(name, 20)
		if code, _, stderr := e.send(t.Context(), "evidence.md", files); code != 0 {
			t.Fatalf("the %s comment: code=%d %s", name, code, stderr)
		}
		e.want(n+1, attachText, files)
	}
}

// What a command left when it stopped does not count for the next one.
func TestAttachmentsAfterAStoppedCommand(t *testing.T) {
	e := newAttachEnv(t)
	ctx, kill := context.WithCancel(t.Context())
	e.net.onPut = func(n int, _ *http.Request) {
		if n == 20 {
			kill()
		}
	}
	if code, _, _ := e.send(ctx, "evidence.md", e.shots("killed", 20)); code != 1 || len(e.all()) != 0 {
		t.Fatalf("the command was not stopped: code=%d", code)
	}
	files := e.shots("next", 20)
	if code, _, stderr := e.send(t.Context(), "evidence.md", files); code != 0 {
		t.Fatalf("after a stopped command: code=%d %s", code, stderr)
	}
	e.want(1, attachText, files)

	e.write("refuse.md", "REFUSE")
	if code, _, _ := e.send(t.Context(), "refuse.md", files); code != 1 {
		t.Fatalf("refused comment: code=%d", code)
	}
	if code, _, stderr := e.send(t.Context(), "evidence.md", files); code != 0 {
		t.Fatalf("after a refused comment: code=%d %s", code, stderr)
	}
	e.want(2, attachText, files)
}
