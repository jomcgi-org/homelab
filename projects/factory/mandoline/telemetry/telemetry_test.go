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
