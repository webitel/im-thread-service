package main

import (
	"log/slog"
	"os"

	"github.com/webitel/im-thread-service/cmd"
)

//go:generate mockery

func main() {
	os.Exit(run())
}

// run executes the CLI and returns the process exit code. A failed command
// must exit non-zero: deploy jobs gate the server on a successful migrate, and
// systemd restarts the server only on failure.
func run() int {
	if err := cmd.Run(); err != nil {
		slog.Error("running cmd", "error", err)

		return 1
	}

	return 0
}
