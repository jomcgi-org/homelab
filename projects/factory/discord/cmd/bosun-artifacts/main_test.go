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

func TestABadLimitStopsTheService(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// With no storage setting, good limits stop at the next setting.
	t.Setenv("AWS_ENDPOINT_URL", "")
	names := []string{"SERVER_MAX_MIB", "SERVER_MAX_FILES", "PRIVATE_MAX_MIB", "PRIVATE_MAX_FILES"}
	for _, name := range names {
		t.Setenv(name, "1")
	}
	if err := run(log); err == nil || strings.Contains(err.Error(), "_MAX_") {
		t.Errorf("good limits: %v", err)
	}
	for _, name := range names {
		for _, value := range []string{"", "0", "-1", "1.5", "1e3", " 1", "many", "2147483648"} {
			t.Setenv(name, value)
			if err := run(log); err == nil || !strings.HasPrefix(err.Error(), name+" ") {
				t.Errorf("%s %q: %v", name, value, err)
			}
		}
		t.Setenv(name, "2147483647")
	}
	if got, err := limit("SERVER"); err != nil || got.Bytes != 2147483647<<20 || got.Files != 2147483647 {
		t.Errorf("limit %+v, %v", got, err)
	}
}

func TestAGateWithNoAddressStopsTheService(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// With no storage setting, a good gate setting stops at the next setting.
	t.Setenv("AWS_ENDPOINT_URL", "")
	for _, c := range []struct{ mode, address, stops string }{
		{"", "", ""},
		{"off", "", ""},
		{"block", "http://gate:8080", ""},
		{"block", "", "GATE_URL"},
		{"block", "gate:8080", "GATE_URL"},
		{"warn", "http://gate:8080", "GATE_MODE"},
	} {
		t.Setenv("GATE_MODE", c.mode)
		t.Setenv("GATE_URL", c.address)
		err := run(log)
		if err == nil || strings.Contains(err.Error(), "GATE_") != (c.stops != "") || !strings.Contains(err.Error(), c.stops) {
			t.Errorf("GATE_MODE %q, GATE_URL %q: %v", c.mode, c.address, err)
		}
	}
}
