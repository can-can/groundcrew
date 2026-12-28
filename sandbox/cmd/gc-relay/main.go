// Command gc-relay forwards the traffic of the sandboxes to the broker. It has
// its own image, which changes only with this program. So it stays while the
// broker gets a new container, and the connections of the agents wait in it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/relay"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

// routeFlag is the list of the --route values.
type routeFlag []string

func (r *routeFlag) String() string     { return strings.Join(*r, ",") }
func (r *routeFlag) Set(v string) error { *r = append(*r, v); return nil }

// run forwards TCP connections for the sandboxes: each --route is
// "listen=target". One process does all routes. If one listener fails, the
// process ends (Docker starts it again).
func run(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("gc-relay", flag.ContinueOnError)
	var routes routeFlag
	fs.Var(&routes, "route", "listen=target, for example :18080=backend:8080 (repeat for more routes)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("gc-relay: unknown argument %q", fs.Arg(0))
	}
	if len(routes) == 0 {
		return errors.New("gc-relay: no --route listen=target")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var lns []net.Listener
	defer func() {
		for _, ln := range lns {
			ln.Close()
		}
	}()
	var targets []string
	for _, r := range routes {
		l, t, ok := strings.Cut(r, "=")
		if !ok || l == "" || t == "" {
			return fmt.Errorf("gc-relay: bad route %q (want listen=target)", r)
		}
		ln, err := net.Listen("tcp", l)
		if err != nil {
			return err
		}
		lns, targets = append(lns, ln), append(targets, t)
	}
	errs := make(chan error, len(lns))
	for i, ln := range lns {
		log.Printf("relay %s -> %s", ln.Addr(), targets[i])
		go func() { errs <- relay.Relay{Target: targets[i]}.Serve(ctx, ln) }()
	}
	var first error
	for range lns {
		if err := <-errs; err != nil && first == nil {
			first = err
			cancel()
		}
	}
	return first
}
