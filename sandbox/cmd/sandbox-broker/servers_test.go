package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testaddr"
)

// At the stop of the broker, a request in progress gets its answer, and a new
// connection is refused, so that it waits in the relay.
func TestServersEndTheirRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	web := &servers{ctx: ctx}
	arrived, finish := make(chan bool), make(chan bool)
	then := false
	addr := testaddr.New(t)
	web.side(&http.Server{Addr: addr, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			arrived <- true
			<-finish
		}
		_, _ = io.WriteString(w, "done")
	})}, "test", func(context.Context) { then = true })
	for range 100 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	answer := make(chan string)
	go func() {
		resp, err := http.Get("http://" + addr + "/slow")
		if err != nil {
			answer <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		answer <- string(b)
	}()
	<-arrived
	cancel()
	done := make(chan bool)
	go func() { web.wait(); close(done) }()
	for i := 0; ; i++ {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			break
		}
		c.Close()
		if i > 100 {
			t.Fatal("a new connection is still accepted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("the stop did not wait for the request")
	case <-time.After(100 * time.Millisecond):
	}
	finish <- true
	if got := <-answer; got != "done" {
		t.Fatal(got)
	}
	<-done
	if !then {
		t.Fatal("the function after the shutdown was not called")
	}
}
