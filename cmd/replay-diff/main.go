package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/JoshFransix/replay-diff/internal/gateway"
)

const (
	exitClean    = 0
	exitFindings = 1
	exitFailed   = 2
)

const usage = `Replay Diff runs two versions of a web app and reports what changed.

Usage:
  replay-diff run --base <commit> --head <commit>

Run "replay-diff run -h" for all options.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal the default handler is back, so a second Ctrl+C ends a stuck cleanup.
	context.AfterFunc(ctx, stop)
	os.Exit(command(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func command(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitFailed
	}
	switch args[0] {
	case "run":
		o, err := parseRun(args[1:], stderr)
		if errors.Is(err, flag.ErrHelp) {
			return exitClean
		}
		if err != nil {
			return fail(stderr, err)
		}
		found, err := run(ctx, o, stdout, stderr)
		if err != nil && ctx.Err() != nil {
			err = errors.New("the run was interrupted")
		}
		if err != nil {
			return fail(stderr, err)
		}
		if found {
			return exitFindings
		}
		return exitClean
	case "gateway":
		// Started by the engine inside a container, so it is left out of the usage text.
		if len(args) != 2 {
			return fail(stderr, errors.New("gateway takes the path of its settings"))
		}
		if err := gateway.Run(ctx, args[1]); err != nil {
			fmt.Fprintln(stderr, "gateway:", err)
			return exitFailed
		}
		return exitClean
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return exitClean
	}
	return fail(stderr, fmt.Errorf("unknown command %q, only run is available", args[0]))
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "replay-diff: the run failed:", err)
	return exitFailed
}
