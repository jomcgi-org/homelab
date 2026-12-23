package mcp

import (
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/connector"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/fixture"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/httpapi"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/meter"
	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
	"github.com/prometheus/client_golang/prometheus"
)

// REST and MCP give one question one answer: equal data and meta, or a refusal
// that names the same parameter for the same reason. The answers echo the
// question, so a parameter that one transport drops or swaps shows up.
func TestTransportsAgree(t *testing.T) {
	// nil leaves the parameter out. Later values are out of bounds.
	days := []any{nil, "", "2026-10-19", "2026-10-20", "2026-10-21", "2026-11-01", "2026-11-02", "2026-10-18", "20 October"}
	place := map[string][]any{
		"lat": {57.19, 57.3, 54.5, 61.0, 54.49}, "lon": {-3.83, -3.7, -9.0, -0.5, 3.83},
	}
	area := with(place, map[string][]any{"radius_km": {nil, 1.0, 12.34, 30.0, 100.0, 0.5, 101.0, -5.0}, "from": days, "to": days})
	limits := map[string][]any{
		"max_rain_mm_h": {nil, nil, 0.0, 0.05, 2.0, 2.5, 11.0}, "max_wind_kmh": {nil, nil, 30.0, 80.0, 81.0, -1.0},
		"min_temp_c": {nil, nil, -30.0, 7.04, 31.0},
	}
	hills := map[string][]any{"hill_class": {nil, nil, nil, "Munro", "Hill"}, "hill_name": {nil, nil, nil, "Cairn Gorm"}}
	questions := map[string]map[string][]any{
		"aurora":  with(place, map[string][]any{"at": {nil, "", "2026-10-19T22:00:00Z", "2026-10-19T23:00:00+01:00", "2026-10-19", "9999-12-31T23:59:59-01:00"}}),
		"outlook": area,
		"light": with(area, map[string][]any{
			"compact": {nil, true, false}, "kinds": {nil, nil, []string{"golden"}, []string{"milky_way", "blue"}, []string{"blue", "blue"}, []string{"red"}},
		}),
		"plan": with(area, limits, hills, map[string][]any{
			"activities": {nil, []string{"walk"}, []string{"stargaze"}, []string{"stargaze", "walk"}, []string{"ski"}}, "car_free": {nil, nil, true, false},
			"min_duration_h": {nil, nil, 0.5, 3.0, 24.5}, "max_duration_h": {nil, nil, 3.04, 9.0, 0.4},
			"min_length_km": {nil, nil, 0.5, 8.0, 101.0}, "max_length_km": {nil, nil, 7.5, 100.0, 0.0},
			"max_ascent_m": {nil, nil, 1, 600, 3000, 0}, "limit": {nil, 1, 5, 6},
		}),
		"check": with(limits, hills, map[string][]any{"items": {
			[]any{map[string]any{"activity": "walk", "date": "2026-10-20", "walk_name": "cairn gorm"}},
			[]any{map[string]any{"activity": "walk", "date": "2026-10-20", "walk_id": "wh-cairn-gorm"}, map[string]any{"activity": "stargaze", "date": "2026-10-19", "lat": 57.3, "lon": -3.7}},
			[]any{map[string]any{"activity": "walk", "date": "2026-10-20", "walk_name": "no such walk"}},
			[]any{map[string]any{"activity": "stargaze", "date": "2026-10-19", "lat": 51.5, "lon": -0.1}},
			[]any{map[string]any{"activity": "walk", "date": "2026-10-18", "walk_name": "cairn gorm"}},
			[]any{},
			nil,
		}}),
	}
	for _, state := range []string{"loaded", "without hills", "empty"} {
		svc := fixture.Service(state != "empty")
		if state == "without hills" {
			svc.Hills = noHills{}
		}
		m, log := meter.New(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(io.Discard, nil))
		api, err := httpapi.New(svc, m, log, "")
		if err != nil {
			t.Fatal(err)
		}
		h := New(svc, m, log, ServerInfo{Name: "test"}, nil, "", "")
		for _, tool := range slices.Sorted(maps.Keys(questions)) {
			r := rand.New(rand.NewPCG(1, 2))
			answers, refusals := 0, map[string]bool{}
			for range 150 {
				args := map[string]any{}
				for _, name := range slices.Sorted(maps.Keys(questions[tool])) {
					values := questions[tool][name]
					// The last values are refused, and most questions need to pass.
					if v := values[min(r.IntN(len(values)), r.IntN(len(values)))]; v != nil {
						args[name] = v
					}
				}
				rest, restRefusal := askREST(t, api, tool, args)
				mcp, mcpRefusal := askMCP(t, h, tool, args)
				if restRefusal != mcpRefusal || !reflect.DeepEqual(rest, mcp) {
					t.Fatalf("%s %v:\nREST %q %v\nMCP  %q %v", tool, args, restRefusal, rest, mcpRefusal, mcp)
				}
				if rest != nil {
					answers++
				} else {
					refusals[restRefusal] = true
				}
			}
			if state != "empty" && (answers < 20 || len(refusals) < 3) {
				t.Errorf("%s: only %d answers and refusals %v", tool, answers, refusals)
			}
			if asks := tool == "plan" || tool == "check"; asks && state == "without hills" && !refusals[connector.ErrHillsUnavailable.Error()] {
				t.Errorf("%s: no question met the missing hills in %v", tool, refusals)
			}
		}
	}
}

// noHills allows the hill filters before a hill index has loaded.
type noHills struct{}

func (noHills) Current() *walks.HillDataset { return nil }

func with(sets ...map[string][]any) map[string][]any {
	out := map[string][]any{}
	for _, set := range sets {
		maps.Copy(out, set)
	}
	return out
}

// askREST is the REST answer, or the refusal in the words that MCP uses.
func askREST(t *testing.T, h http.Handler, tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/"+tool, nil)
	if tool == "check" {
		body, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		req = httptest.NewRequest(http.MethodPost, "/v1/check", strings.NewReader(string(body)))
	} else {
		q := url.Values{}
		for name, v := range args {
			if list, ok := v.([]string); ok {
				q.Set(name, strings.Join(list, ","))
			} else if s, ok := v.(string); ok {
				q.Set(name, s)
			} else {
				b, _ := json.Marshal(v)
				q.Set(name, string(b))
			}
		}
		req.URL.RawQuery = q.Encode()
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body struct {
		Data  any `json:"data"`
		Meta  any `json:"meta"`
		Error struct{ Code, Param, Message string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s %v: %v in %s", tool, args, err, rec.Body)
	}
	switch rec.Code {
	case http.StatusOK:
		return map[string]any{"data": body.Data, "meta": body.Meta}, ""
	case http.StatusServiceUnavailable:
		if body.Error.Message == "forecast data is loading; retry shortly" {
			return nil, "Forecast data is still loading; retry in a minute."
		}
	}
	if body.Error.Code == "invalid_parameter" {
		return nil, "Invalid " + body.Error.Param + ": " + body.Error.Message
	}
	return nil, body.Error.Message
}

func askMCP(t *testing.T, h http.Handler, tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result := callTool(t, h, tool, string(raw)).Result
	if result["isError"] == true {
		return nil, result["content"].([]any)[0].(map[string]any)["text"].(string)
	}
	return result["structuredContent"].(map[string]any), ""
}
