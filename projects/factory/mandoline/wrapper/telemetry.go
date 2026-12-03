package wrapper

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"syscall"
)

// MaxTelemetryBytes caps the JSONL log. At the cap the log moves to
// <path>.1, which replaces any older copy.
const MaxTelemetryBytes = 5 << 20

// record is one telemetry line. It holds enums, counts and flag names only:
// never source, symbols, paths, flag values or prompt text.
type record struct {
	TS               string   `json:"ts"`
	MandolineVersion string   `json:"mandoline_version"`
	ActorRole        string   `json:"actor_role"`
	Mode             string   `json:"mode"`
	Subcommand       string   `json:"subcommand"`
	RawCmdToken      string   `json:"raw_cmd_token,omitempty"`
	FlagNames        []string `json:"flag_names"`
	TargetExt        string   `json:"target_ext"`
	ExitCode         int      `json:"exit_code"`
	ErrorClass       string   `json:"error_class"`
	DurationMS       int64    `json:"duration_ms"`
	StdoutBytes      int64    `json:"stdout_bytes"`
	StderrBytes      int64    `json:"stderr_bytes"`
	EmptyResult      bool     `json:"empty_result"`
}

// log appends one line. It ignores every error, never follows a symlink,
// and never blocks on a FIFO or a file another user owns.
func (w Wrapper) log(rec record) {
	if w.TelemetryPath == "" {
		return
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')
	if info, err := os.Lstat(w.TelemetryPath); err == nil && info.Mode().IsRegular() &&
		info.Size()+int64(len(line)) > MaxTelemetryBytes {
		_ = os.Rename(w.TelemetryPath, w.TelemetryPath+".1")
	}
	f, err := os.OpenFile(w.TelemetryPath,
		os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Getuid() {
		return
	}
	_, _ = f.Write(line)
}

// Top-level JSON fields that hold a command's results.
var resultFields = []string{
	"results", "matches", "findings", "callers", "callees", "paths", "flows",
	"entries", "items", "nodes", "entryPoints", "slices", "methods", "sinks",
}

// empty reports a successful call that found nothing: no output, an empty
// JSON value, JSON whose result fields are all empty, or Mandoline's text
// for no results.
func empty(p *probe) bool {
	if p.n > probeLimit {
		return false
	}
	out := bytes.TrimSpace(p.buf.Bytes())
	switch string(out) {
	case "", "[]", "{}", "null":
		return true
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(out, &doc) == nil {
		found := false
		for _, field := range resultFields {
			raw, ok := doc[field]
			if !ok {
				continue
			}
			found = true
			switch strings.TrimSpace(string(raw)) {
			case "[]", "{}", "null", "0":
			default:
				return false
			}
		}
		return found
	}
	first, _, _ := strings.Cut(string(out), "\n")
	first = strings.ToLower(first)
	return strings.HasPrefix(first, "no results") || strings.HasPrefix(first, "no matches") ||
		strings.Contains(first, "0 results")
}
