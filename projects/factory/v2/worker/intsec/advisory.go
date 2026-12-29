// invariant: FACT-6
// RFC 2 WAKE-6 keeps area advisories in private inboxes.
package intsec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// AreaAdvisoryMessenger receives only validated topic keys and a HOME reference.
type AreaAdvisoryMessenger interface {
	NotifyAreas(ctx context.Context, areas []string, key string) error
}

var (
	areaKey = regexp.MustCompile(`^[a-zA-Z0-9_-]+(/[a-zA-Z0-9_-]+)?$`)
	homeKey = regexp.MustCompile(`^HOME-[1-9][0-9]{0,18}$`)
)

const (
	advisoryStart = "Review the hardening work in "
	advisoryEnd   = " before changing this area. Keep this notice private."
)

func (a *ApplyActivities) sendAdvisory(ctx context.Context, f Finding, key string) {
	// Never interpolate the finding, model output, or private tracker text.
	if !homeKey.MatchString(key) {
		return
	}
	message := advisoryStart + key + advisoryEnd
	if ValidateNeutralHomeTicket("Review component hardening", message, f) != nil {
		return
	}
	areas := findingAreas(f)
	if len(areas) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = a.Advisories.NotifyAreas(ctx, areas, key)
}

// Match review.MeshAreaRule and its eight-topic limit. The sync record may
// contain one location or a list of affected manifests.
func findingAreas(f Finding) []string {
	type record struct{ Location, File, Manifest, Path, Prefix string }
	var records []record
	if json.Unmarshal(f.Data, &records) != nil {
		var one record
		if json.Unmarshal(f.Data, &one) != nil {
			return nil
		}
		records = []record{one}
	}
	var areas []string
	for _, r := range records {
		for _, input := range []struct {
			raw    string
			prefix bool
		}{
			{r.Location, false}, {r.File, false}, {r.Manifest, false}, {r.Path, false}, {r.Prefix, true},
		} {
			raw := input.raw
			file, _, _ := strings.Cut(raw, ":")
			if !fs.ValidPath(file) || strings.Contains(file, `\`) {
				continue
			}
			parts := strings.Split(file, "/")
			if !input.prefix {
				parts = parts[:len(parts)-1]
			}
			if len(parts) == 0 {
				continue
			}
			area := strings.Join(parts[:min(2, len(parts))], "/")
			if slices.Contains(areas, area) || !neutralArea(area, f) {
				continue
			}
			areas = append(areas, area)
			if len(areas) == 8 {
				return areas
			}
		}
	}
	return areas
}

func neutralArea(area string, f Finding) bool {
	return areaKey.MatchString(area) && !secretTokenRE.MatchString(area) &&
		ValidateNeutralTitle("Review "+area, f) == nil
}

// MCPAdvisoryMessenger uses the intsec actor's mesh egress. Substrate replaces
// the placeholder with an actor JWT. The mesh sets the security-audit alias.
type MCPAdvisoryMessenger struct {
	URL    string
	Client *http.Client
}

func (m *MCPAdvisoryMessenger) NotifyAreas(ctx context.Context, areas []string, key string) error {
	if !homeKey.MatchString(key) {
		return errors.New("invalid advisory reference")
	}
	message := advisoryStart + key + advisoryEnd
	for _, area := range areas {
		if !neutralArea(area, Finding{}) {
			return errors.New("invalid area")
		}
	}
	if err := m.call(ctx, "attach", map[string]any{}, nil); err != nil {
		return err
	}
	seen := map[string]bool{}
	var firstErr error
	for _, area := range areas {
		topic := map[string]string{"kind": "area", "key": area}
		var result struct {
			Peers []struct {
				ID    string `json:"actor_id"`
				Zone  string `json:"zone"`
				State string `json:"state"`
			} `json:"peers"`
		}
		if err := m.call(ctx, "peers", map[string]any{"topic": topic}, &result); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, p := range result.Peers {
			if p.ID == "" || seen[p.ID] {
				continue
			}
			switch p.Zone {
			case "coder", "orchestrator", "factory_orchestrator":
			default:
				continue
			}
			// Current peers omits state and returns only discoverable sessions.
			switch p.State {
			case "", "attached", "active", "parked":
			default:
				continue
			}
			seen[p.ID] = true
			if err := m.call(ctx, "notify", map[string]any{"target": p.ID, "payload": message, "topic": topic}, nil); err != nil && firstErr == nil {
				firstErr = err
			}
			if len(seen) == 32 {
				return firstErr
			}
		}
	}
	return firstErr
}

func (m *MCPAdvisoryMessenger) call(ctx context.Context, name string, args map[string]any, out any) error {
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.URL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mesh-Authorization", "Bearer actor-jwt")
	client := m.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var rpc struct {
		Error  json.RawMessage `json:"error"`
		Result *struct {
			IsError bool            `json:"isError"`
			Content json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&rpc) != nil || rpc.Error != nil || rpc.Result == nil || rpc.Result.IsError {
		return errors.New("mesh advisory call failed")
	}
	if out != nil {
		return json.Unmarshal(rpc.Result.Content, out)
	}
	return nil
}
