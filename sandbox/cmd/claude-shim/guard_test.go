package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// The end of a real shim with a guard is in sandbox/internal/broker/grokend_test.go.

// Only Grok is killed at its normal end. The other programs run as before.
func TestOnlyGrokHasAGuard(t *testing.T) {
	old := startGuard
	defer func() { startGuard = old }()
	for prog, want := range map[string]string{wire.ProgramClaude: "", wire.ProgramCodex: "", wire.ProgramAgy: "", wire.ProgramGrok: "r1\nanswered\nend\n"} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		startGuard = func(string, map[string]string) *guard { return &guard{pipe: w} }
		fb := newBroker(t, func(c *ws.Conn) {
			c.WriteMessage(ws.BinaryMessage, []byte{wire.Stdout, 'a'})
			c.WriteMessage(ws.BinaryMessage, []byte{wire.Stdout, 'b'})
			c.WriteMessage(ws.TextMessage, exitFrame(0))
		})
		e := newEnv(t, fb.srv.URL)
		switch prog {
		case wire.ProgramClaude:
			e["CLAUDE_CONFIG_DIR"] = "/work/claude/ag1"
		case wire.ProgramCodex:
			e["CODEX_HOME"] = "/work/ws/ws/t1/codex-home"
		}
		pr, pw := io.Pipe()
		var out, errb bytes.Buffer
		if code := RunProgram(prog, pr, &out, &errb, e, []string{"x"}, "/w", make(chan os.Signal)); code != 0 || out.String() != "ab" {
			t.Fatalf("%s: code=%d out=%q err=%q", prog, code, out.String(), errb.String())
		}
		pw.Close()
		w.Close()
		if got, _ := io.ReadAll(r); string(got) != want {
			t.Errorf("%s: the guard got %q, want %q", prog, got, want)
		}
	}
}

// guardSite records what a guard does at the broker and at the adapter.
func guardSite(t *testing.T) (env map[string]string, calls func() []string) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/stream") {
			http.Error(w, "the run ended", http.StatusGone)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tok, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"BROKER_URL": srv.URL, "GC_ADAPTER_URL": srv.URL, "GC_TOKEN_FILE": tok, "MULTICA_TASK_ID": "t1"},
		func() []string { mu.Lock(); defer mu.Unlock(); return got }
}

func TestGuardEndsOnlyTheRunOfAKilledShim(t *testing.T) {
	forget := "DELETE /v1/multica/runs/t1"
	for _, c := range []struct {
		name, lines string
		want        []string
	}{
		{"the shim ended by itself", "r1\nanswered\nend\n", nil},
		{"killed before its run", "", []string{forget}},
		// A stream would start the program of this run.
		{"killed before the program started", "r1\n", []string{"DELETE /v1/runs/r1", forget}},
		{"killed in its second run", "r1\nanswered\nr2\n", []string{"DELETE /v1/runs/r2", forget}},
		{"killed after an answer", "r1\nanswered\n", []string{"GET /v1/runs/r1/stream", "DELETE /v1/runs/r1", forget}},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, calls := guardSite(t)
			if err := runGuard(strings.NewReader(c.lines), env, time.Minute); err != nil {
				t.Fatal(err)
			}
			if got := calls(); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("%q, want %q", got, c.want)
			}
		})
	}
}

func TestTheNextRunWaitsForTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first := lockRun(path, 0)
	if first == nil {
		t.Fatal("no lock")
	}
	if lockRun(path, 50*time.Millisecond) != nil {
		t.Fatal("two runs have the lock")
	}
	next := make(chan *os.File)
	go func() { next <- lockRun(path, time.Minute) }()
	first.Close()
	select {
	case f := <-next:
		if f == nil {
			t.Fatal("no lock after the end of the run before")
		}
		f.Close()
	case <-time.After(30 * time.Second):
		t.Fatal(fmt.Sprint("the next run waits for ", path))
	}
}
