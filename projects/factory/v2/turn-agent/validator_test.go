package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateSessionJSONL_CleanClaude(t *testing.T) {
	transcript := strings.Join([]string{
		`{"type":"user","version":"2.1.329","message":{"role":"user","content":"fix bug"}}`,
		`{"type":"assistant","version":"2.1.329","message":{"role":"assistant","usage":{"input_tokens":1000,"cache_read_input_tokens":4000,"context_window":200000},"content":[{"type":"tool_use","id":"toolu_01","name":"Read","input":{"file_path":"main.go"}}]}}`,
		`{"type":"user","version":"2.1.329","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01","content":"package main"}]}}`,
		`{"type":"assistant","version":"2.1.329","message":{"role":"assistant","usage":{"input_tokens":1200,"cache_read_input_tokens":4200,"context_window":200000},"content":[{"type":"text","text":"Done."}]}}`,
	}, "\n") + "\n"

	res := ValidateSessionJSONL([]byte(transcript), ValidationOptions{
		CLI:                "claude",
		SourcePath:         "/work/cli-config/claude/projects/-workspace/sess-1.jsonl",
		ExpectedCLIVersion: "2.1.329",
	})
	if !res.Valid {
		t.Fatalf("expected valid claude transcript, got reasons: %v", res.Reasons)
	}
	if res.Turns != 2 {
		t.Fatalf("expected 2 turns, got %d", res.Turns)
	}
	if res.DetectedCLIVersion != "2.1.329" {
		t.Fatalf("expected version 2.1.329, got %q", res.DetectedCLIVersion)
	}
	if len(res.GzippedData) == 0 || res.GzipBytes != len(res.GzippedData) {
		t.Fatalf("expected non-empty gzipped session data")
	}
}

func TestValidateSessionJSONL_CleanCodex(t *testing.T) {
	transcript := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"codex-1","cli_version":"0.169.1"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"call_1","arguments":"{\"cmd\":\"go test\"}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_1","output":"PASS"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"All tests pass."}]}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":200000,"last_token_usage":{"input_tokens":5000,"cached_input_tokens":45000}}}}`,
	}, "\n") + "\n"

	res := ValidateSessionJSONL([]byte(transcript), ValidationOptions{
		CLI:                "codex",
		SourcePath:         "/work/cli-config/codex/sessions/2026/12/13/rollout-2026-12-13-codex-1.jsonl",
		ExpectedCLIVersion: "0.169.1",
	})
	if !res.Valid {
		t.Fatalf("expected valid codex transcript, got reasons: %v", res.Reasons)
	}
	if res.Turns != 1 {
		t.Fatalf("expected 1 turn, got %d", res.Turns)
	}
	if res.DetectedCLIVersion != "0.169.1" {
		t.Fatalf("expected version 0.169.1, got %q", res.DetectedCLIVersion)
	}
	if res.ContextUtilization < 0.24 || res.ContextUtilization > 0.26 {
		t.Fatalf("expected ~0.25 utilization, got %f", res.ContextUtilization)
	}
}

func TestValidateSessionJSONL_OpenToolUseFallback(t *testing.T) {
	claudeOpen := strings.Join([]string{
		`{"type":"assistant","version":"2.1.329","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_open","name":"Bash","input":{"command":"sleep 60"}}]}}`,
	}, "\n") + "\n"

	res := ValidateSessionJSONL([]byte(claudeOpen), ValidationOptions{
		CLI:                "claude",
		ExpectedCLIVersion: "2.1.329",
	})
	if res.Valid {
		t.Fatalf("expected invalid result for open Claude tool_use")
	}
	if len(res.OpenToolCalls) != 1 || !strings.Contains(res.OpenToolCalls[0], "toolu_open") {
		t.Fatalf("expected open tool call toolu_open, got %v", res.OpenToolCalls)
	}

	codexOpen := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"codex-2","cli_version":"0.169.1"}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"call_unmatched","arguments":"{}"}}`,
	}, "\n") + "\n"

	res2 := ValidateSessionJSONL([]byte(codexOpen), ValidationOptions{
		CLI:                "codex",
		ExpectedCLIVersion: "0.169.1",
	})
	if res2.Valid {
		t.Fatalf("expected invalid result for open Codex function_call")
	}
	if len(res2.OpenToolCalls) != 1 || !strings.Contains(res2.OpenToolCalls[0], "call_unmatched") {
		t.Fatalf("expected open tool call call_unmatched, got %v", res2.OpenToolCalls)
	}
}

func TestValidateSessionJSONL_CorruptTrailingJSON(t *testing.T) {
	corrupt := "{\"type\":\"assistant\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"ok\"}]}}\n{\"type\":\"assistant\",\"trunc"
	res := ValidateSessionJSONL([]byte(corrupt), ValidationOptions{CLI: "claude"})
	if res.Valid {
		t.Fatalf("expected invalid result for truncated trailing JSON")
	}
	if !strings.Contains(strings.Join(res.Reasons, "; "), "corrupt JSON") {
		t.Fatalf("expected corrupt JSON reason, got %v", res.Reasons)
	}
}

func TestValidateSessionJSONL_RawSizeCap(t *testing.T) {
	// Construct a valid JSON line slightly larger than 16 MiB.
	var buf bytes.Buffer
	line := `{"type":"user","text":"` + strings.Repeat("a", 64*1024) + `"}` + "\n"
	for buf.Len() <= MaxSessionRawBytes {
		buf.WriteString(line)
	}
	res := ValidateSessionJSONL(buf.Bytes(), ValidationOptions{CLI: "claude"})
	if res.Valid {
		t.Fatalf("expected invalid result when raw size exceeds 16 MiB")
	}
	if !strings.Contains(strings.Join(res.Reasons, "; "), "raw session size") {
		t.Fatalf("expected raw size cap reason, got %v", res.Reasons)
	}
}

func TestValidateSessionJSONL_GzipSizeCap(t *testing.T) {
	// Deterministic incompressible payload < 16 MiB raw, > 2 MiB gzipped.
	rng := rand.New(rand.NewSource(42))
	rawBytes := make([]byte, 2400*1024)
	if _, err := rng.Read(rawBytes); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(rawBytes) // ~3.2 MiB raw, > 2.2 MiB gzipped
	line := fmt.Sprintf(`{"type":"user","blob":%q}`+"\n", encoded)
	if len(line) >= MaxSessionRawBytes {
		t.Fatalf("test setup error: raw size %d should be < 16 MiB", len(line))
	}

	res := ValidateSessionJSONL([]byte(line), ValidationOptions{CLI: "claude"})
	if res.Valid {
		t.Fatalf("expected invalid result when gzipped size exceeds 2 MiB (got gz=%d)", res.GzipBytes)
	}
	if !strings.Contains(strings.Join(res.Reasons, "; "), "gzipped session size") {
		t.Fatalf("expected gzipped size cap reason, got %v", res.Reasons)
	}
}

func TestValidateSessionJSONL_TurnCap(t *testing.T) {
	buildTurns := func(n int) []byte {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"turn %d"}]}}`+"\n", i+1)
		}
		return []byte(b.String())
	}

	okRes := ValidateSessionJSONL(buildTurns(20), ValidationOptions{CLI: "claude"})
	if !okRes.Valid {
		t.Fatalf("expected 20 turns to pass, got %v", okRes.Reasons)
	}

	failRes := ValidateSessionJSONL(buildTurns(21), ValidationOptions{CLI: "claude"})
	if failRes.Valid {
		t.Fatalf("expected 21 turns to fail turn cap")
	}
	if !strings.Contains(strings.Join(failRes.Reasons, "; "), "turn count 21 exceeds cap 20") {
		t.Fatalf("unexpected reasons: %v", failRes.Reasons)
	}
}

func TestValidateSessionJSONL_ContextUtilizationCap(t *testing.T) {
	below := `{"type":"assistant","message":{"role":"assistant","usage":{"input_tokens":159000,"context_window":200000},"content":[{"type":"text","text":"ok"}]}}` + "\n"
	if res := ValidateSessionJSONL([]byte(below), ValidationOptions{CLI: "claude"}); !res.Valid {
		t.Fatalf("expected 79.5%% utilization to pass, got %v", res.Reasons)
	}

	atCap := `{"type":"assistant","message":{"role":"assistant","usage":{"input_tokens":160000,"context_window":200000},"content":[{"type":"text","text":"ok"}]}}` + "\n"
	res := ValidateSessionJSONL([]byte(atCap), ValidationOptions{CLI: "claude"})
	if res.Valid {
		t.Fatalf("expected 80.0%% utilization to fail")
	}
	if !strings.Contains(strings.Join(res.Reasons, "; "), "context utilization") {
		t.Fatalf("unexpected reasons: %v", res.Reasons)
	}

	codexHigh := `{"type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":100000,"last_token_usage":{"input_tokens":10000,"cached_input_tokens":75000}}}}` + "\n"
	resCodex := ValidateSessionJSONL([]byte(codexHigh), ValidationOptions{CLI: "codex"})
	if resCodex.Valid {
		t.Fatalf("expected 85%% Codex utilization to fail")
	}
}

func TestValidateSessionJSONL_CLIVersionMismatch(t *testing.T) {
	claudeOld := `{"type":"assistant","version":"2.1.300","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}` + "\n"
	res := ValidateSessionJSONL([]byte(claudeOld), ValidationOptions{
		CLI:                "claude",
		ExpectedCLIVersion: "2.1.329",
	})
	if res.Valid {
		t.Fatalf("expected CLI version mismatch to fail")
	}
	if !strings.Contains(strings.Join(res.Reasons, "; "), "CLI version mismatch") {
		t.Fatalf("unexpected reasons: %v", res.Reasons)
	}

	// Observed version fallback when JSONL omits version field.
	noVer := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}` + "\n"
	resObs := ValidateSessionJSONL([]byte(noVer), ValidationOptions{
		CLI:                "claude",
		ExpectedCLIVersion: "2.1.329",
		ObservedCLIVersion: "2.1.346",
	})
	if resObs.Valid {
		t.Fatalf("expected observed CLI version mismatch to fail")
	}
}

func TestForbiddenSessionFilesExcluded(t *testing.T) {
	forbidden := []string{
		"state_5.sqlite",
		"logs_0.sqlite",
		"logs_0.sqlite-wal",
		"logs_0.sqlite-shm",
		".credentials.json",
		"auth.json",
		"state.db",
	}
	for _, name := range forbidden {
		if !IsForbiddenSessionFile(name) {
			t.Fatalf("expected %q to be forbidden", name)
		}
		res := ValidateSessionJSONL([]byte(`{"type":"user"}`+"\n"), ValidationOptions{
			CLI:        "codex",
			SourcePath: "/work/cli-config/codex/" + name,
		})
		if res.Valid {
			t.Fatalf("expected forbidden source %q to fail validation", name)
		}
	}

	// FindNativeSessionFile must ignore SQLite & credential files and pick only .jsonl.
	tmp := t.TempDir()
	sessDir := filepath.Join(tmp, "sessions", "2026", "12", "13")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{
		filepath.Join(tmp, "state_5.sqlite"),
		filepath.Join(tmp, "auth.json"),
		filepath.Join(sessDir, "logs_1.sqlite"),
		filepath.Join(sessDir, "rollout-2026-12-13T00-00-00-abc.jsonl"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found, err := FindNativeSessionFile(tmp, "codex", "/workspace", "abc")
	if err != nil {
		t.Fatalf("FindNativeSessionFile failed: %v", err)
	}
	if !strings.HasSuffix(found, "rollout-2026-12-13T00-00-00-abc.jsonl") {
		t.Fatalf("expected .jsonl file, got %q", found)
	}
}

func TestBuildHandoffBrief_DeterministicAndBounded(t *testing.T) {
	info := HandoffInfo{
		TurnID:          "turn-123",
		Role:            "coder",
		CLI:             "claude",
		BaseSHA:         "1111111",
		HeadSHA:         "2222222",
		Reasons:         []string{"unmatched open tool_use at tail: toolu_99(Bash)"},
		GitStatus:       strings.Repeat("M pkg/file.go\n", 2000),
		GitDiffStat:     strings.Repeat(" pkg/file.go | 10 +++++-----\n", 2000),
		LastToolOutputs: []string{"[toolu_01] go test ./... PASS", "[toolu_02] git status clean"},
	}
	a := BuildHandoffBrief(info)
	b := BuildHandoffBrief(info)
	if !bytes.Equal(a, b) {
		t.Fatalf("handoff brief is not deterministic")
	}
	if len(a) > MaxHandoffBriefBytes {
		t.Fatalf("handoff brief length %d exceeds 32 KiB cap (%d)", len(a), MaxHandoffBriefBytes)
	}
	text := string(a)
	for _, want := range []string{"turn-123", "unmatched open tool_use", "Git Status", "Git Diff Stat", "go test ./... PASS"} {
		if !strings.Contains(text, want) {
			t.Fatalf("handoff brief missing %q", want)
		}
	}
}
