// Command docket is herdr-docket v2: tasks worked by coding agents in herdr.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/DnzzL/herdr-docket/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
