// Command groundcrew gives one task to the broker: the official program
// (claude or codex) runs in a sandbox with the sign-in of the owner.
package main

import (
	"os"
	"os/signal"
	"strings"
	"syscall"
)

func main() {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	os.Exit(Main(os.Args[1:], env, os.Stdout, os.Stderr, sigs))
}
