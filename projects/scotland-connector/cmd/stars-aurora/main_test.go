package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/aurora"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
)

func TestOfflineProducer(t *testing.T) {
	in, err := fixture.AuroraInputs()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "input.json")
	if err = os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = run(p, "", "", false, &out); err != nil {
		t.Fatal(err)
	}
	s, err := aurora.Parse(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if a := aurora.Assess(s, 58, -4, s.NOAA.ForecastAt, fixture.AuroraNow); a.Verdict != "go" {
		t.Fatal(a)
	}
	if err = run(p, "", "", true, &out); err == nil {
		t.Fatal("conflicting modes")
	}
	if err = run("", "", "", false, &out); err == nil {
		t.Fatal("missing input")
	}
}

func TestOfflineNOAAFeedWithoutKp(t *testing.T) {
	// OVATION supplies local cell intensity. These feeds omit planetary Kp.
	in, err := fixture.AuroraInputs()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, cells, verdict string
	}{
		{"zero intensity", "[[356,58,0]]", "no"},
		{"below marginal", "[[356,58,9]]", "no"},
		{"at marginal", "[[356,58,10]]", "marginal"},
		{"below go", "[[356,58,29]]", "marginal"},
		{"at go", "[[356,58,30]]", "go"},
		{"maximum", "[[356,58,100]]", "go"},
		{"no local cell", "[[0,0,100]]", "unknown"},
		{"no cells", "[]", ""},
		{"missing intensity", "[[356,58]]", ""},
		{"above maximum", "[[356,58,101]]", ""},
		{"duplicate location", "[[356,58,10],[356,58,30]]", ""},
		{"wrong wire type", "[[356,58,\"30\"]]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in.NOAA = json.RawMessage(strings.Replace(fixture.AuroraNOAA, "[[356,58,50]]", tc.cells, 1))
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(t.TempDir(), "input.json")
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = run(p, "", "", false, &out)
			if tc.verdict == "" {
				if err == nil || out.Len() != 0 {
					t.Fatalf("invalid feed produced %d bytes, err = %v", out.Len(), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s, err := aurora.Parse(out.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			got := aurora.Assess(s, 58, -4, s.NOAA.ForecastAt, fixture.AuroraNow)
			if got.Verdict != tc.verdict {
				t.Errorf("verdict = %q, want %q", got.Verdict, tc.verdict)
			}
		})
	}
}
