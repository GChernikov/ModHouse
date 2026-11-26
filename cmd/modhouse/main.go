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
	go func() {
		<-ctx.Done()
		stop() // the first signal stops the run; a second one ends the process at once
	}()
	code := cli.Execute(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
