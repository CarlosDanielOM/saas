package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"dimacron/checks/lab"
	"dimacron/internal/registry"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "fixture runner accepts no arguments")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := lab.Run(ctx, registry.All())
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
