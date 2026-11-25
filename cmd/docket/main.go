// Command docket is herdr-docket v2: tasks worked by coding agents in herdr.
package main

import (
	"context"
	"os"
	"os/signal"

	"github.com/DnzzL/herdr-docket/internal/cli"
)

// Version is stamped by the release build; "dev" for local builds.
var Version = "dev"

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		os.Stdout.WriteString(Version + "\n")
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
