// Command modhouse is the modhouse CLI.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/gchernikov/modhouse/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Execute(ctx, cli.NewRootCommand())
	stop()
	os.Exit(code)
}
