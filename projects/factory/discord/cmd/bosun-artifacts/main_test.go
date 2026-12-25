package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestAnUnknownLintModeStopsTheService(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// With no storage setting, a known mode stops at the next setting.
	t.Setenv("AWS_ENDPOINT_URL", "")
	for mode, stopped := range map[string]bool{"strict": true, "block": false, "": false} {
		t.Setenv("LINT_MODE", mode)
		err := run(log)
		if err == nil || strings.Contains(err.Error(), "LINT_MODE") != stopped {
			t.Errorf("LINT_MODE %q: %v", mode, err)
		}
	}
}
