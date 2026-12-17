// Command cases runs the registered black-box dimacron worker cases against
// /app/cron. QA cases register themselves in init through dimacron/checks/lab;
// lab.Run requires all 31 registrations exactly once, at least one real
// /app/cron --once launch per worker, isolation cleanup, and single-line
// sanitized result attribution compatible with checks/verify.sh.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"dimacron/checks/lab"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := lab.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
