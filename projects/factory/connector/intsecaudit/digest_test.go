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
