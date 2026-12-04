package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

const receipt = "chore(charts): publish 2 chart version(s)\n\nprojects/factory/chart: 0.349.21 -> 0.350.0\n\n" +
	"Chart-Source-Commit: 7f00756b7d1de572bde51079079fff420e5db370\nChart-Publication-Complete: true\n" +
	"Chart-Published: projects/hikes/chart 0.82.20\nChart-Published: projects/factory/chart 0.350.0\n"

func TestChartPublicationReadsTheReceipt(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/example-org/homelab/commits" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		// The newest commit is a PR that edits Chart.yaml with no receipt.
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"sha": "pr", "commit": map[string]string{"message": "feat(factory): add a dependency\n\nChart-Published: projects/factory/chart 9.9.9"}},
			{"sha": "bot", "commit": map[string]string{"message": receipt}},
		})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: fixedTokens{}}
	p, err := c.ChartPublication(context.Background(), "example-org/homelab", "fd0f815", "projects/factory/chart")
	if err != nil || p == nil {
		t.Fatalf("publication %v, %v", p, err)
	}
	if p.Version != "0.350.0" || p.Source != "7f00756b7d1de572bde51079079fff420e5db370" || p.Commit != "bot" {
		t.Fatalf("publication %+v", p)
	}
	if query != "path=projects%2Ffactory%2Fchart%2FChart.yaml&per_page=20&sha=fd0f815" {
		t.Fatalf("query %q", query)
	}
	if p, err := c.ChartPublication(context.Background(), "example-org/homelab", "fd0f815", "projects/trips/chart"); err != nil || p != nil {
		t.Fatalf("another chart: %v, %v", p, err)
	}
}

func TestParseChartReceiptNeedsCompletePublication(t *testing.T) {
	for name, msg := range map[string]string{
		"no source":     "Chart-Publication-Complete: true\nChart-Published: projects/factory/chart 1.2.3\n",
		"not complete":  "Chart-Source-Commit: 7f00756b7d1de572bde51079079fff420e5db370\nChart-Published: projects/factory/chart 1.2.3\n",
		"bad version":   "Chart-Source-Commit: 7f00756b7d1de572bde51079079fff420e5db370\nChart-Publication-Complete: true\nChart-Published: projects/factory/chart v1\n",
		"short source":  "Chart-Source-Commit: 7f00756\nChart-Publication-Complete: true\nChart-Published: projects/factory/chart 1.2.3\n",
		"another chart": "Chart-Source-Commit: 7f00756b7d1de572bde51079079fff420e5db370\nChart-Publication-Complete: true\nChart-Published: projects/factory/chartx 1.2.3\n",
	} {
		if p := parseChartReceipt(msg, "projects/factory/chart"); p != nil {
			t.Errorf("%s: parsed %+v", name, p)
		}
	}
}
