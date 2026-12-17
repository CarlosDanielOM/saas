package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	os.Exit(execute())
}

func execute() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	code, err := runCLI(ctx, os.Args[1:], defaultEntryDeps())
	if err != nil {
		fmt.Fprintf(os.Stderr, "dimacron: %v\n", err)
	}
	return code
}
