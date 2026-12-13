package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunRejectsInvalidConfiguration(t *testing.T) {
	required := []string{
		"DISCORD_POLICY_FILE", "DISCORD_TOKEN_FILE", "HINDSIGHT_URL", "HINDSIGHT_KEY_FILE",
		"KAGENT_URL", "KAGENT_GRPC", "KAGENT_TOKEN_FILE", "KAGENT_AGENT", "HEALTH_ADDR",
	}
	for _, key := range required {
		t.Setenv(key, "placeholder")
	}
	path := filepath.Join(t.TempDir(), "policy.json")
	t.Setenv("DISCORD_POLICY_FILE", path)
	for _, key := range required {
		t.Run("missing_"+key, func(t *testing.T) {
			t.Setenv(key, "")
			if err := run(slog.Default()); err == nil || err.Error() != key+" is not set" {
				t.Fatalf("missing %s: got %v", key, err)
			}
		})
	}
	if err := run(slog.Default()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing policy: got %v", err)
	}
	for _, tc := range []struct{ name, policy, want string }{
		{"truncated", "{", "policy:"},
		{"missing limits", "{}", "userLimit:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.policy), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(slog.Default()); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("got %v, want error starting with %q", err, tc.want)
			}
		})
	}

	const policy = `{"userLimit":{"count":1,"window":"1s"},"guildLimit":{"count":1,"window":"1s"},"globalLimit":{"count":1,"window":"1s"}}`
	if err := os.WriteFile(path, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"agent", "/agent", "namespace/"} {
		t.Run("agent_"+agent, func(t *testing.T) {
			t.Setenv("KAGENT_AGENT", agent)
			if err := run(slog.Default()); err == nil || !strings.Contains(err.Error(), "is not namespace/name") {
				t.Fatalf("agent %q: got %v", agent, err)
			}
		})
	}
}

func TestDurationEnv(t *testing.T) {
	const key = "DISCORD_DRAIN_TIMEOUT"
	for _, tc := range []struct {
		input   string
		want    time.Duration
		invalid bool
	}{
		{"", time.Minute, false},
		{"0s", 0, false},
		{"1ns", time.Nanosecond, false},
		{"5", 0, true},
		{"9223372036854775808ns", 0, true},
	} {
		t.Run(tc.input, func(t *testing.T) {
			t.Setenv(key, tc.input)
			got, err := durationEnv(key, time.Minute)
			if got != tc.want || (err != nil) != tc.invalid || (err != nil && !strings.HasPrefix(err.Error(), key+":")) {
				t.Fatalf("durationEnv(%q) = %v, %v", tc.input, got, err)
			}
		})
	}
}

func TestFileValueRereadsMountedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "value")
	read := fileValue(path)
	if got, err := read(); got != "" || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: got %q, %v", got, err)
	}
	for _, tc := range []struct{ content, want string }{
		{" first\n", "first"},
		{" \t\n", ""},
		{"second\n", "second"},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := read()
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("after writing %q: got %q, %v", tc.content, got, err)
		}
	}
}
