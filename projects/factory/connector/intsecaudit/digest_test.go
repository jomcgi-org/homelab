package intsecaudit

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

// fakeKeyLine is an environment line with a fake key, joined at run time so
// the source holds no literal assignment for secret scanners.
var fakeKeyLine = strings.Join([]string{"ANTHROPIC", "API", "KEY"}, "_") + "=" + "sk-" + "ant-fake"

func TestSessionDigestIsBoundedInertAndWithholdsSecrets(t *testing.T) {
	big := strings.Repeat("x", 5000)
	var artifacts []*kagent.Artifact
	for i := range 12 {
		artifacts = append(artifacts, claudeTask(fmt.Sprintf("run %d %s", i, big), big+"\nEND")...)
	}
	artifacts = append(artifacts,
		&kagent.Artifact{Parts: []kagent.Part{{
			Data: map[string]any{"id": "e1", "name": "Bash", "response": map[string]any{
				"isError": true,
				"result": []any{map[string]any{"type": "text", "text": fakeKeyLine + "\nAuthorization: Bearer abc\n" +
					"export HOME_X=1\nping @joe\u202e\u200b done\ntokens: ghp_abc"}},
			}},
			Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolResponse},
		}}},
		&kagent.Artifact{Parts: []kagent.Part{{Text: "final\twords"}}},
	)
	task := &kagent.Task{
		Status:    kagent.TaskStatus{State: kagent.StateFailed, Message: &kagent.Message{Parts: []kagent.Part{{Text: "Claude execution failed"}}}},
		Artifacts: artifacts,
	}
	got := SessionDigest(task)
	if len(got) > maxDigest {
		t.Errorf("digest is %d bytes", len(got))
	}
	for _, bad := range []string{"sk-ant", "Bearer", "HOME_X", "ghp_", "@", "\u202e", "\u200b", "\t"} {
		if strings.Contains(got, bad) {
			t.Errorf("digest holds %q:\n%s", bad, got)
		}
	}
	for _, want := range []string{
		"last 8 of 50 events",
		"    state: failed\n",
		"    status message: Claude execution failed\n",
		"    49. tool result Bash (error): ping (at)joe done [4 lines withheld]\n",
		"    50. text: final words\n",
		"xxx | END\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("digest lacks %q:\n%s", want, got)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n")[1:] {
		if line != "" && !strings.HasPrefix(line, "    ") {
			t.Errorf("line is not indented: %q", line)
		}
	}
	if SessionDigest(nil) != "" {
		t.Error("a nil task has a digest")
	}
}

// TestFieldWithholdsEachCredentialShape checks one line per pattern. The
// fixtures are joined at run time so the source holds no literal secret.
func TestFieldWithholdsEachCredentialShape(t *testing.T) {
	j := func(parts ...string) string { return strings.Join(parts, "") }
	for name, line := range map[string]string{
		"jwt":              j("ey", "JhbGciOiJIUzI1NiJ9", ".", "ey", "JzdWIiOiJ4In0", ".sig"),
		"base64 json":      j("data: ey", "JhdXRocyI6eyJyZWdpc3RyeSI6"),
		"url credentials":  j("https://", "user:", "pw", "@host/x"),
		"postgres url":     j("postgres://", "app:", "pw", "@db:5432/x"),
		"lowercase env":    j("http_proxy", "=http://proxy:3128"),
		"declare -x":       j("declare -x ", "HOME_X", "=\"1\""),
		"declare -x bare":  j("declare -x ", "HOME_X"),
		"base64 pem":       j("tls.key: ", "LS0t", "LS1CRUdJTg=="),
		"sk prefix":        j("key sk-", "proj-", "abc123"),
		"slack prefix":     j("xox", "b-", "123-456"),
		"gitlab prefix":    j("glpat", "-", "abcdef"),
		"1password prefix": j("ops", "_", "abcdef"),
	} {
		got := field("before\n"+line+"\nafter", false)
		if got != "before | after [1 lines withheld]" {
			t.Errorf("%s: field = %q", name, got)
		}
	}
}

func TestSessionDigestCleansTheState(t *testing.T) {
	got := SessionDigest(&kagent.Task{Status: kagent.TaskStatus{State: "TASK_STATE_X‮@y\nz"}})
	if !strings.Contains(got, "    state: x(at)y | z\n") {
		t.Errorf("digest:\n%s", got)
	}
}

func TestAnswerSkipsThoughtParts(t *testing.T) {
	task := &kagent.Task{Artifacts: []*kagent.Artifact{{Parts: []kagent.Part{
		{Text: "thinking about it", Metadata: map[string]any{thoughtKey: true}},
		{Text: "INTSEC-EXIT 0"},
	}}}}
	if got := Answer(task); got != "INTSEC-EXIT 0" {
		t.Errorf("Answer = %q", got)
	}
	task.Artifacts[0].Parts = task.Artifacts[0].Parts[:1]
	if got := Answer(task); got != "" {
		t.Errorf("thought-only Answer = %q", got)
	}
}
