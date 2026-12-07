// Package acceptance reads the reviewed criteria mounted with a service's configuration.
package acceptance

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	checks, _ := LoadWithDigest(config, role, log)
	return checks
}

// MissingPolicy identifies an absent optional policy file.
const MissingPolicy = "missing"

// LoadWithDigest identifies the policy bytes used to evaluate a run.
// An absent file returns MissingPolicy. Other read failures return an empty digest.
func LoadWithDigest(config fs.FS, role string, log *slog.Logger) ([]Criterion, string) {
	data, err := fs.ReadFile(config, role+".acceptance.txt")
	if err != nil {
		log.Warn("role acceptance file unavailable", "role", role, "error", err)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, MissingPolicy
		}
		return nil, ""
	}
	var checks []Criterion
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		id, check, ok := strings.Cut(line, " ")
		if ok {
			checks = append(checks, Criterion{id, check})
		}
	}
	sum := sha256.Sum256(data)
	return checks, hex.EncodeToString(sum[:])
}

// Judge requires a verdict for each loaded criterion. Only IDs from the
// mounted configuration enter the result.
func Judge(checks []Criterion, verdict func(Criterion) string) (map[string]string, bool) {
	var result map[string]string
	complete := true
	for _, c := range checks {
		v := verdict(c)
		if v != "met" && v != "not_met" {
			v = "unclear"
			complete = false
		}
		if result == nil {
			result = make(map[string]string)
		}
		result[c.ID] = v
	}
	return result, complete
}
