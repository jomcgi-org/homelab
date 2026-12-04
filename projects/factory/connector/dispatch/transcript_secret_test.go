package dispatch

import (
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
)

func TestSecretReadToolDataMarksJournal(t *testing.T) {
	for _, cmd := range []string{"kubectl get secrets -o yaml", "op read op://vault/item/field", "op item get x", "env", "printenv", "cat .env", "cat /var/run/secrets/token", "ls"} {
		s := transcriptState{}
		task := &kagent.Task{Artifacts: []*kagent.Artifact{{Parts: []kagent.Part{{
			Metadata: map[string]any{kagent.PartTypeKey: kagent.PartToolCall},
			Data:     map[string]any{"args": map[string]any{"command": cmd}},
		}}}}}
		if err := s.appendTask(task); err != nil || s.SecretRead != (cmd != "ls") {
			t.Fatalf("command %q: marker %v, err %v", cmd, s.SecretRead, err)
		}
	}
}
