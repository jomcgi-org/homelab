package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

// Use the test executable because main and flag.ExitOnError set process exit codes.
func TestReviewerCLI(t *testing.T) {
	if os.Getenv("REVIEWER_CLI_TEST_CHILD") == "1" {
		os.Args = append(os.Args[:1], os.Args[3:]...)
		flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
		main()
		return
	}

	for _, tc := range []struct {
		name    string
		args    []string
		code    int
		message string
	}{
		{"help", []string{"-help"}, 0, "-prune-goal-audit"},
		{"unknown", []string{"-unknown"}, 2, "flag provided but not defined"},
		{"invalid boolean", []string{"-prune-goal-audit=maybe"}, 2, "invalid boolean value"},
		{"explicit false loads config", []string{"-prune-goal-audit=false"}, 1, "missing-reviewer-config"},
		{"default loads config", nil, 1, "missing-reviewer-config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestReviewerCLI$", "--"}, tc.args...)...)
			cmd.Env = []string{"REVIEWER_CLI_TEST_CHILD=1", "FACTORY_REVIEWER_CONFIG=" + filepath.Join(t.TempDir(), "missing-reviewer-config")}
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code || !strings.Contains(string(out), tc.message) {
				t.Fatalf("reviewer %v returned %v, output %q; want exit %d containing %q", tc.args, err, out, tc.code, tc.message)
			}
		})
	}
}

func TestRunRejectsInvalidConfig(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	for _, tc := range []struct{ name, content, message string }{
		{"empty", "", ""},
		{"malformed", "brokerURL: [", "config:"},
		{"unknown field", "unexpected: true", "field unexpected not found"},
		{"zero app ID", "brokerURL: http://broker\nkagentURL: http://agent\nappId: 0", "appId is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "reviewer.yaml")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("FACTORY_REVIEWER_CONFIG", path)
			err := run(slog.New(slog.DiscardHandler))
			if tc.content == "" {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("run returned %v, want EOF", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("run returned %v, want %q", err, tc.message)
			}
		})
	}
}

func TestShutdownLogsFailedFinalSnapshot(t *testing.T) {
	cache := new(github.ETagCache)
	cache.Restore([]github.ETagEntry{{Path: "/example", ETag: "version"}})
	// Missing credential files make the write fail before any network request.
	snapshot := review.OpenBucketETagSnapshot(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var logs bytes.Buffer
	keepETags(ctx, snapshot, cache, slog.New(slog.NewJSONHandler(&logs, nil)))
	var record struct{ Level, Msg, Error string }
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record.Level != "WARN" || record.Msg != "github etag cache not saved" || record.Error == "" {
		t.Fatalf("unexpected final snapshot log: %+v", record)
	}
}
