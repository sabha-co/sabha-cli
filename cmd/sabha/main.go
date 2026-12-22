// Command sabha connects this computer to a Sabha workspace, so the tasks a
// member asks Claude Code or Codex for there run with their own on it.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/sabha-co/sabha-cli/internal/commands"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	env, err := commands.System()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}

	os.Exit(commands.Execute(ctx, env, os.Args[1:]))
}
