// Package joblog runs the command of a batch Job.
package joblog

import (
	"log/slog"
	"os"
	"strings"
)

// Main runs the command of a writer and ends the process with status 1 when it
// fails. The cluster's log agent exports a line only for its level, so each line
// is JSON with a level. A line of the log package gets INFO, which stays on the
// node.
func Main(writer string, command func(args []string) error) {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := command(os.Args[1:]); err != nil {
		slog.Error(strings.Join(append([]string{writer}, os.Args[1:]...), " ")+" failed", "err", err)
		os.Exit(1)
	}
}
