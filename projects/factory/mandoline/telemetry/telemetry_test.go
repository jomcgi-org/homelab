package telemetry

import "testing"

func TestValidate(t *testing.T) {
	ok := Event{Role: "coder", Subcommand: "find", Outcome: "ok", Lang: "go", DurationMS: 5, StdoutBytes: 10}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]func(*Event){
		"role":       func(e *Event) { e.Role = "root" },
		"subcommand": func(e *Event) { e.Subcommand = "MySecretFunction" },
		"outcome":    func(e *Event) { e.Outcome = "fine" },
		"lang":       func(e *Event) { e.Lang = "internal/payments/charge.go" },
		"duration":   func(e *Event) { e.DurationMS = -1 },
		"bytes":      func(e *Event) { e.StdoutBytes = -1 },
		"empty":      func(e *Event) { e.EmptyResult = true },
	} {
		e := ok
		bad(&e)
		if e.Validate() == nil {
			t.Errorf("%s: accepted %+v", name, e)
		}
	}
}

func TestValidateDurationBounds(t *testing.T) {
	for _, tc := range []struct {
		ms    int64
		valid bool
	}{
		{0, true},
		{86_400_000, true},
		{86_400_001, false},
	} {
		e := Event{Role: "unknown", Subcommand: "unknown", Outcome: "ok", Lang: "none", DurationMS: tc.ms}
		if err := e.Validate(); (err == nil) != tc.valid {
			t.Errorf("duration_ms=%d: Validate() = %v, want valid=%t", tc.ms, err, tc.valid)
		}
	}
}

func TestValidateEmptyResultWithWarning(t *testing.T) {
	e := Event{Role: "reviewer", Subcommand: "find", Outcome: "empty_result", Lang: "go", EmptyResult: true, Warning: true, Scoped: true}
	if err := e.Validate(); err != nil {
		t.Fatalf("empty scoped search with a warning: %v", err)
	}
}
