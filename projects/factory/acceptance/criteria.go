// Package acceptance reads the reviewed criteria mounted with a service's configuration.
package acceptance

import (
	"io/fs"
	"log/slog"
	"strings"
)

type Criterion struct {
	ID    string
	Check string
}

// Load reads one role file. A deployment without it keeps checking the issue.
func Load(config fs.FS, role string, log *slog.Logger) []Criterion {
	data, err := fs.ReadFile(config, role+".acceptance.txt")
	if err != nil {
		log.Warn("role acceptance file unavailable", "role", role, "error", err)
		return nil
	}
	var checks []Criterion
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		id, check, ok := strings.Cut(line, " ")
		if ok {
			checks = append(checks, Criterion{id, check})
		}
	}
	return checks
}
