package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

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
	got := ActorName("ate-550E8400-E29B")
	if got != "t3-ate-550e8400-e29b" {
		t.Fatalf("ActorName = %q, want t3-ate-550e8400-e29b", got)
	}
}

func TestShortActorName(t *testing.T) {
	for name, want := range map[string]string{
		"t3-ate-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b":    "t3-ate-01a238bc",
		"t3-ate-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b-12": "t3-ate-01a238bc-12",
		"session-01a238bc-42ec-7cbe-9624-2bc7e50f8c5b":   "session-01a238bc",
		"turn-0123456789abcdef-g2":                       "turn-0123456789abcdef-g2",
		"":                                               "",
	} {
		if got := ShortActorName(name); got != want {
			t.Errorf("ShortActorName(%q) = %q, want %q", name, got, want)
		}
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

func TestIDComponentBoundaries(t *testing.T) {
	for _, tc := range []struct {
		label, component string
		valid            bool
	}{
		{"minimum", "0", true},
		{"maximum", strings.Repeat("A", 128), true},
		{"too long", strings.Repeat("A", 129), false},
		{"internal traversal", "ns..end", false},
		{"trailing newline", "ns\n", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if err := ValidateSessionID(tc.component); (err == nil) != tc.valid {
				t.Errorf("ValidateSessionID error = %v, want valid %v", err, tc.valid)
			}
			for _, parts := range [][2]string{{tc.component, "worker"}, {"agents", tc.component}} {
				id := strings.Join(parts[:], "/")
				ns, name, err := ParseAgentID(id)
				want := parts
				if !tc.valid {
					want = [2]string{}
				}
				if (err == nil) != tc.valid || ns != want[0] || name != want[1] {
					t.Errorf("ParseAgentID(%q) = (%q,%q,%v), want %q, valid %v", id, ns, name, err, want, tc.valid)
				}
			}
		})
	}
}

func TestTurnEventWireCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		want       TurnEvent
		fields     map[string]any
		invalid    bool
	}{
		{name: "new sender adds field", wire: `{"type":"done","stopReason":"cancelled","extra":{"detail":true}}`, want: TurnEvent{Type: EventDone, StopReason: StopCancelled}, fields: map[string]any{"type": "done", "stopReason": "cancelled"}},
		{name: "zero usage", wire: `{"type":"usage","inputTokens":0}`, want: TurnEvent{Type: EventUsage}, fields: map[string]any{"type": "usage"}},
		{name: "incompatible counter type", wire: `{"type":"usage","inputTokens":"42"}`, invalid: true},
		{name: "counter overflow", wire: `{"type":"usage","inputTokens":9223372036854775808}`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var event TurnEvent
			err := json.Unmarshal([]byte(tc.wire), &event)
			if tc.invalid {
				if err == nil {
					t.Fatal("decoded incompatible counter")
				}
				return
			}
			if err != nil || !reflect.DeepEqual(event, tc.want) {
				t.Fatalf("decode = %+v, %v; want %+v", event, err, tc.want)
			}
			data, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(fields, tc.fields) {
				t.Errorf("encoded %s, want fields %v", data, tc.fields)
			}
		})
	}
}
