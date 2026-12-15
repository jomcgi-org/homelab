package observe

import (
	"context"
	"errors"
	"sort"
	"strings"
)

// maxRolloutResources bounds the out-of-sync or unhealthy resources shown.
const maxRolloutResources = 30

// RolloutArgs are rollout_status's arguments.
type RolloutArgs struct {
	App string `json:"app"`
}

// RolloutResult is rollout_status's answer.
type RolloutResult struct {
	App   map[string]any `json:"app"`
	Kargo map[string]any `json:"kargo,omitempty"`
}

// stageAnnotation names the Kargo Stage that may promote to an Argo CD
// Application, as "project:stage".
const stageAnnotation = "kargo.akuity.io/authorized-stage"

// Rollout reads an Argo CD Application's sync, health and last operation,
// and, when a Kargo Stage is authorized for it, that Stage and its current
// Freight.
func (r *Reader) Rollout(ctx context.Context, a RolloutArgs) (RolloutResult, error) {
	if !ValidName(a.App) {
		return RolloutResult{}, &ParamError{"app", "is not an Argo CD Application name"}
	}
	var app map[string]any
	if err := r.Kube.Get(ctx, Kinds["applications"].Path(r.ArgoCDNS, a.App), nil, &app); err != nil {
		if !r.restricted && errors.Is(err, ErrNotFound) {
			return RolloutResult{}, &ParamError{"app", "no Argo CD Application " + a.App + " in " + r.ArgoCDNS}
		}
		return RolloutResult{}, err
	}
	spec, status := mapAt(app, "spec"), mapAt(app, "status")
	destination := asString(mapAt(spec, "destination")["namespace"])
	if r.restricted && !(a.App == "software-factory" && (destination == "factory" || destination == "kagent")) {
		if err := r.Namespaces.Check(destination); err != nil {
			return RolloutResult{}, ErrNotFound
		}
	}
	sync, health, op := mapAt(status, "sync"), mapAt(status, "health"), mapAt(status, "operationState")
	out := map[string]any{
		"name":         a.App,
		"sync":         sync["status"],
		"revision":     sync["revision"],
		"revisions":    sync["revisions"],
		"health":       health["status"],
		"reconciledAt": status["reconciledAt"],
	}
	if !r.restricted {
		out["healthDetail"] = health["message"]
		out["images"] = mapAt(status, "summary")["images"]
		var sources []map[string]any
		srcs := listAt(spec, "sources")
		if s := mapAt(spec, "source"); s != nil {
			srcs = append(srcs, s)
		}
		for _, s := range srcs {
			m, _ := s.(map[string]any)
			src := map[string]any{"repoURL": m["repoURL"], "targetRevision": m["targetRevision"]}
			for _, f := range []string{"chart", "path", "ref"} {
				if v, ok := m[f]; ok {
					src[f] = v
				}
			}
			sources = append(sources, src)
		}
		out["sources"] = sources
		if op != nil {
			out["lastOperation"] = map[string]any{
				"phase":      op["phase"],
				"message":    op["message"],
				"startedAt":  op["startedAt"],
				"finishedAt": op["finishedAt"],
				"revision":   mapAt(op, "syncResult")["revision"],
			}
		}
		var conds []string
		for _, c := range listAt(status, "conditions") {
			m, _ := c.(map[string]any)
			conds = append(conds, strings.TrimSpace(asString(m["type"])+": "+asString(m["message"])))
		}
		if len(conds) > 0 {
			out["conditions"] = conds
		}
	}
	// Resources that are not Synced and Healthy.
	var bad []map[string]any
	total := 0
	for _, res := range listAt(status, "resources") {
		m, _ := res.(map[string]any)
		// Child Applications live in Argo CD even when their destinations are excluded.
		if r.restricted && (m["kind"] == "Application" || !r.Namespaces[asString(m["namespace"])]) {
			continue
		}
		total++
		hs := asString(mapAt(m, "health")["status"])
		if asString(m["status"]) == "Synced" && (hs == "" || hs == "Healthy") {
			continue
		}
		if len(bad) == maxRolloutResources {
			out["notReadyTruncated"] = true
			continue
		}
		bad = append(bad, map[string]any{
			"kind":      m["kind"],
			"namespace": m["namespace"],
			"name":      m["name"],
			"sync":      m["status"],
			"health":    hs,
			"message":   mapAt(m, "health")["message"],
		})
	}
	out["resources"] = total
	if len(bad) > 0 {
		out["notReady"] = bad
	}
	result := RolloutResult{App: dropNil(out)}

	if stage := asString(mapAt(mapAt(app, "metadata"), "annotations")[stageAnnotation]); stage != "" && !r.restricted {
		result.Kargo = r.stage(ctx, stage)
	}
	result.App = RedactValue(result.App).(map[string]any)
	if result.Kargo != nil {
		result.Kargo = RedactValue(result.Kargo).(map[string]any)
	}
	return result, nil
}

// stage reads the Kargo Stage named "project:stage" and its current
// Freight. A failure is reported in the answer: the Application's state
// is still useful.
func (r *Reader) stage(ctx context.Context, ref string) map[string]any {
	project, name, ok := strings.Cut(ref, ":")
	out := map[string]any{"stage": ref}
	if !ok || !ValidName(project) || !ValidName(name) {
		out["error"] = "the authorized-stage annotation is not project:stage"
		return out
	}
	if err := r.Namespaces.Check(project); err != nil {
		out["error"] = "Kargo project " + project + " is not in the namespace allowlist"
		return out
	}
	var st map[string]any
	if err := r.Kube.Get(ctx, Kinds["stages"].Path(project, name), nil, &st); err != nil {
		out["error"] = err.Error()
		return out
	}
	status := mapAt(st, "status")
	out["health"] = mapAt(status, "health")["status"]
	if conds := conditions(status); len(conds) > 0 {
		out["conditions"] = conds
	}
	if lp := mapAt(status, "lastPromotion"); lp != nil {
		out["lastPromotion"] = map[string]any{
			"name":       lp["name"],
			"finishedAt": lp["finishedAt"],
			"phase":      mapAt(lp, "status")["phase"],
			"message":    mapAt(lp, "status")["message"],
		}
	}
	// Kargo v1 keeps the current Freight first in freightHistory, keyed by
	// Warehouse.
	freight := ""
	if fh := listAt(status, "freightHistory"); len(fh) > 0 {
		first, _ := fh[0].(map[string]any)
		for _, f := range mapAt(first, "items") {
			if m, ok := f.(map[string]any); ok {
				freight = asString(m["name"])
				break
			}
		}
	}
	if freight == "" || !ValidName(freight) {
		return dropNil(out)
	}
	var fr map[string]any
	if err := r.Kube.Get(ctx, Kinds["freight"].Path(project, freight), nil, &fr); err != nil {
		out["freightError"] = err.Error()
		return dropNil(out)
	}
	f := map[string]any{
		"name":    freight,
		"alias":   fr["alias"],
		"origin":  mapAt(fr, "origin")["name"],
		"commits": fr["commits"],
		"images":  fr["images"],
		"charts":  fr["charts"],
	}
	var verified []string
	for s := range mapAt(mapAt(fr, "status"), "verifiedIn") {
		verified = append(verified, s)
	}
	if len(verified) > 0 {
		sort.Strings(verified)
		f["verifiedIn"] = verified
	}
	out["freight"] = dropNil(f)
	return dropNil(out)
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func dropNil(m map[string]any) map[string]any {
	for k, v := range m {
		if v == nil {
			delete(m, k)
		}
	}
	return m
}
