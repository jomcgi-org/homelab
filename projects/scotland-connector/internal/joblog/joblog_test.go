package joblog

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/exec"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("JOBLOG_CHILD") == "" {
		os.Exit(m.Run())
	}
	Main("writer", func(args []string) error {
		log.Print("progress")
		if args[0] == "refresh" {
			return errors.Join(errors.New("put latest.json: 503"), errors.New("second"))
		}
		return nil
	})
}

func TestFailureHasALevel(t *testing.T) {
	type line struct{ Level, Msg, Err string }
	progress := line{Level: "INFO", Msg: "progress"}
	for mode, want := range map[string][]line{
		"prune":   {progress},
		"refresh": {progress, {"ERROR", "writer refresh failed", "put latest.json: 503\nsecond"}},
	} {
		cmd := exec.Command(os.Args[0])
		cmd.Args = []string{"/opt/app", mode}
		cmd.Env = append(os.Environ(), "JOBLOG_CHILD=true")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); cmd.ProcessState.ExitCode() != len(want)-1 {
			t.Errorf("%s: %v, want status %d", mode, err, len(want)-1)
		}
		lines := bytes.Split(bytes.TrimSuffix(stderr.Bytes(), []byte("\n")), []byte("\n"))
		if len(lines) != len(want) {
			t.Fatalf("%s: %d lines, want %d:\n%s", mode, len(lines), len(want), stderr.Bytes())
		}
		for i, text := range lines {
			var got line
			if err := json.Unmarshal(text, &got); err != nil || got != want[i] {
				t.Errorf("%s: %s, want %+v (%v)", mode, text, want[i], err)
			}
		}
	}
}
