// machbox-guest is the agent the host runs tasks through.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ac0d3r/machbox/guest-agent/macos"
	"github.com/ac0d3r/machbox/internal/agent"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: machbox-guest")
		os.Exit(2)
	}
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := macos.NewServer()
	// Replace the last agent's report now: it may claim a grant this build
	// lacks, and Setup should not wait for the host to ask.
	go func() { _, _ = srv.Check() }()

	ln, err := macos.Listen()
	if err != nil {
		fmt.Fprintf(os.Stderr, "vsock listen: %v\n", err)
		return 1
	}
	defer ln.Close()

	fmt.Printf("[agent] listening on vsock %d\n", agent.DefaultVsockPort)
	if err := srv.Serve(ctx, ln); err != nil {
		fmt.Fprintf(os.Stderr, "agent serve: %v\n", err)
		return 1
	}
	return 0
}
