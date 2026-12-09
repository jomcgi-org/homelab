package protocol

import "testing"

func TestValidateSessionID(t *testing.T) {
	valid := []string{"abc-123", "550e8400-e29b-41d4-a716-446655440000", "sess_1.2"}
	for _, id := range valid {
		if err := ValidateSessionID(id); err != nil {
			t.Errorf("ValidateSessionID(%q) unexpected error: %v", id, err)
		}
	}
	invalid := []string{"", "../etc/passwd", "a/b", "a..b", "-leading", "space here"}
	for _, id := range invalid {
		if err := ValidateSessionID(id); err == nil {
			t.Errorf("ValidateSessionID(%q) expected error, got nil", id)
		}
	}
}

func TestActorName(t *testing.T) {
	got := ActorName("550E8400-E29B")
	if got != "session-550e8400-e29b" {
		t.Fatalf("ActorName = %q, want session-550e8400-e29b", got)
	}
}

func TestParseAgentID(t *testing.T) {
	ns, name, err := ParseAgentID("discord-explorer/explorer")
	if err != nil {
		t.Fatalf("ParseAgentID unexpected error: %v", err)
	}
	if ns != "discord-explorer" || name != "explorer" {
		t.Fatalf("got (%q, %q)", ns, name)
	}
	for _, bad := range []string{"", "no-slash", "/name", "ns/", "../ns/name", "ns/a/b"} {
		if _, _, err := ParseAgentID(bad); err == nil {
			t.Errorf("ParseAgentID(%q) expected error", bad)
		}
	}
}
