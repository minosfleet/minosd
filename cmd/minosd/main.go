// Command minosd is the hub: one binary that serves the API, sign-in, the
// agent gateway and the background jobs, or one of them (--role).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/minosfleet/minosd/internal/hub"
)

// version is set at release time with -ldflags; a build without it reports
// what the Go toolchain recorded.
var version = ""

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := hub.LoadConfig(os.Args[1:], os.Getenv, os.Stderr)
	switch {
	case errors.Is(err, hub.ErrHelp):
		return 0
	case hub.IsVersionRequest(err):
		fmt.Println(buildVersion())
		return 0
	case err != nil:
		fmt.Fprintln(os.Stderr, "minosd:", err)
		return 2
	}
	// The first signal starts an orderly shutdown; a second one ends the
	// process at once.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	if err := hub.Run(ctx, cfg, buildVersion(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "minosd:", err)
		return 1
	}
	return 0
}
