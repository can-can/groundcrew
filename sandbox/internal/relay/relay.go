// Package relay forwards TCP connections. The sandboxes cannot resolve names,
// so they reach the broker through it.
package relay

import (
	"context"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

// Relay forwards each connection to Target.
type Relay struct {
	Target string // host:port
	// Wait is how long a connection waits for a target that does not answer,
	// for example while the broker gets a new container. 0: 60 seconds.
	Wait time.Duration
}

// retryEvery is the time between two tries to reach the target.
const retryEvery = 200 * time.Millisecond

// Serve forwards every connection accepted on ln until ctx ends.
func (r Relay) Serve(ctx context.Context, ln net.Listener) error {
	defer context.AfterFunc(ctx, func() { ln.Close() })()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go r.conn(ctx, c)
	}
}

// dial connects to the target. It tries again until the time ends or until the
// client c leaves: a client that left can send its request again, so the target
// must not get the first one too.
func (r Relay) dial(ctx context.Context, c net.Conn) net.Conn {
	wait := r.Wait
	if wait == 0 {
		wait = time.Minute
	}
	start := time.Now()
	ctx, cancel := context.WithDeadline(ctx, start.Add(wait))
	defer cancel()
	for first := true; ; first = false {
		d := net.Dialer{Timeout: 3 * time.Second}
		t, err := d.DialContext(ctx, "tcp", r.Target)
		left := !first && clientLeft(c)
		if err == nil && !left {
			if !first {
				log.Printf("relay: %s answers after %v", r.Target, time.Since(start).Round(time.Millisecond))
			}
			return t
		}
		if t != nil {
			t.Close()
		}
		if left {
			return nil
		}
		if first {
			log.Printf("relay: %s does not answer, the connection waits: %v", r.Target, err)
		}
		select {
		case <-ctx.Done():
			log.Printf("relay: %s: no answer in %v: %v", r.Target, wait, err)
			return nil
		case <-time.After(retryEvery):
		}
	}
}

func (r Relay) conn(ctx context.Context, c net.Conn) {
	defer c.Close()
	t := r.dial(ctx, c)
	if t == nil {
		return
	}
	defer t.Close()
	var wg sync.WaitGroup
	pipe := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			dst.Close()
		}
	}
	wg.Add(2)
	go pipe(t, c)
	go pipe(c, t)
	wg.Wait()
}
