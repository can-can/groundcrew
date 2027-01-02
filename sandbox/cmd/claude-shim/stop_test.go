package main

import (
	"bytes"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testaddr"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// Multica cancels a task while the broker is away, and kills the process group
// of the shim. The process that the shim leaves stops the run at the next
// broker.
func TestShimLeavesAStop(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	conns, stopped := make(chan *ws.Conn, 1), make(chan string, 4)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"run_id":"r1"}`)) })
	mux.HandleFunc("GET /v1/runs/r1/stream", func(w http.ResponseWriter, r *http.Request) {
		c, err := (&ws.Upgrader{Subprotocols: []string{wire.Subprotocol2}}).Upgrade(w, r)
		if err != nil {
			return
		}
		_ = c.WriteMessage(ws.TextMessage, []byte(`{"type":"connected"}`))
		conns <- c
	})
	mux.HandleFunc("DELETE /v1/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		stopped <- r.PathValue("id") + " " + r.Header.Get("X-GC-Token")
		w.WriteHeader(http.StatusNoContent)
	})
	ln, err := net.Listen("tcp", testaddr.New(t))
	if err != nil {
		t.Fatal(err)
	}
	first := &http.Server{Handler: mux}
	go first.Serve(ln)

	cmd := exec.Command(bin)
	for k, v := range env(t, "http://"+ln.Addr().String()) {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Dir = t.TempDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, _ := cmd.StdinPipe()
	defer stdin.Close()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan bool)
	go func() { _ = cmd.Wait(); close(ended) }()
	select {
	case c := <-conns:
		time.Sleep(200 * time.Millisecond)
		first.Close()
		c.Close()
	case <-ended:
		t.Fatalf("no stream: %s", out.String())
	case <-time.After(10 * time.Second):
		t.Fatal("no stream")
	}
	time.Sleep(200 * time.Millisecond)
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	time.Sleep(500 * time.Millisecond)
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-ended: // all its pipes are closed: the daemon does not wait
	case <-time.After(5 * time.Second):
		t.Fatal("a process keeps the output of the shim")
	}
	if ln, err = net.Listen("tcp", ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	next := &http.Server{Handler: mux}
	go next.Serve(ln)
	defer next.Close()
	select {
	case got := <-stopped:
		if got != "r1 secret" {
			t.Fatal(got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nobody stops the run")
	}
}
