package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/store"
	"github.com/jomcgi/homelab/projects/factory/v2/outcome"
)

var errReleaseUnavailable = errors.New("Argo CD release unavailable")

type outcomeHandler func(*http.Request) (any, error)

func outcomePost[T any](apply func(*http.Request, T) (any, error)) outcomeHandler {
	return func(r *http.Request) (any, error) {
		var body T
		if err := decodeStrictJSON(nil, r, 4<<20, &body); err != nil {
			return nil, store.ErrInvalidInput
		}
		return apply(r, body)
	}
}

func (s *Server) registerOutcomeRoutes(internal func(http.HandlerFunc) http.Handler) {
	register := func(pattern string, handle outcomeHandler) {
		s.mux.Handle(pattern, internal(func(w http.ResponseWriter, r *http.Request) {
			value, err := handle(r)
			switch {
			case errors.Is(err, errReleaseUnavailable):
				writeJSONError(w, http.StatusServiceUnavailable, "release_unavailable")
			case errors.Is(err, store.ErrInvalidInput):
				writeJSONError(w, 400, "invalid_request")
			case errors.Is(err, store.ErrConflict):
				writeJSONError(w, 409, "conflict")
			case err != nil:
				s.logger.Error("outcome request failed", "route", pattern, "err", err)
				writeJSONError(w, 500, "internal_error")
			default:
				writeJSON(w, 200, value)
			}
		}))
	}
	db := s.store
	const base = "/internal/v1/outcome/"
	register("GET "+base+"argo-release", func(r *http.Request) (any, error) {
		if s.argoReleases == nil {
			return nil, errReleaseUnavailable
		}
		return s.argoReleases(r.Context())
	})
	register("POST "+base+"merges", outcomePost(func(r *http.Request, b outcome.MergeBatch) (any, error) { return nil, db.SyncMerges(r.Context(), b) }))
	register("GET "+base+"escape-scans/next", func(r *http.Request) (any, error) {
		now := time.Now().UTC()
		if raw := r.URL.Query().Get("now"); raw != "" {
			var err error
			now, err = time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				return nil, store.ErrInvalidInput
			}
		}
		return db.NextDueScan(r.Context(), now)
	})
	const scan = "POST " + base + "escape-scans/{node_id}/"
	register(scan+"bound", outcomePost(func(r *http.Request, b outcome.ScanBound) (any, error) {
		return nil, db.BoundScan(r.Context(), r.PathValue("node_id"), b)
	}))
	register(scan+"commit", outcomePost(func(r *http.Request, b outcome.ScanPage) (any, error) {
		return nil, db.CommitScan(r.Context(), r.PathValue("node_id"), b)
	}))
	register(scan+"failure", outcomePost(func(r *http.Request, b outcome.ScanFailure) (any, error) {
		return nil, db.FailScan(r.Context(), r.PathValue("node_id"), b)
	}))
	register("GET "+base+"summary", func(r *http.Request) (any, error) {
		return db.OutcomeSummary(r.Context(), time.Now().UTC())
	})
	const fixes = base + "fix-verdicts"
	register("POST "+fixes, outcomePost(func(r *http.Request, b outcome.FixRecord) (any, error) { return nil, db.FileFix(r.Context(), b) }))
	register("GET "+fixes, func(r *http.Request) (any, error) {
		q := r.URL.Query()
		var due *time.Time
		if q.Has("due_before") {
			t, err := time.Parse(time.RFC3339Nano, q.Get("due_before"))
			if err != nil {
				return nil, store.ErrInvalidInput
			}
			due = &t
		}
		limit := 500
		if q.Has("limit") {
			limit, _ = strconv.Atoi(q.Get("limit"))
		}
		return db.ListFixes(r.Context(), q.Get("project"), q.Get("fingerprint"), due, limit)
	})
	const fix = "GET " + fixes + "/{issue_key}/"
	register(fix+"merged-pr", func(r *http.Request) (any, error) { return db.FindMergedPR(r.Context(), r.PathValue("issue_key")) })
	register(fix+"reverted", func(r *http.Request) (any, error) {
		pr, err := strconv.Atoi(r.URL.Query().Get("pr_number"))
		if err != nil || pr <= 0 {
			return nil, store.ErrInvalidInput
		}
		return db.IsPRReverted(r.Context(), pr)
	})
	register(fix+"settlement", func(r *http.Request) (any, error) { return db.Settlement(r.Context(), r.PathValue("issue_key")) })
	register("GET "+base+"metrics/measure", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		from, err := time.Parse(time.RFC3339Nano, q.Get("from"))
		if err != nil {
			return nil, store.ErrInvalidInput
		}
		to, err := time.Parse(time.RFC3339Nano, q.Get("to"))
		if err != nil {
			return nil, store.ErrInvalidInput
		}
		if q.Get("project") != "HOME" {
			return nil, store.ErrInvalidInput
		}
		if err := db.CollectUsage(r.Context(), q.Get("metric"), from, to, s.objects.Get); err != nil {
			return nil, err
		}
		return db.MeasureMetric(r.Context(), q.Get("project"), q.Get("metric"), from, to)
	})
	register("POST "+fixes+"/{issue_key}/transition", outcomePost(func(r *http.Request, t outcome.Transition) (any, error) {
		return db.TransitionFix(r.Context(), r.PathValue("issue_key"), t)
	}))
	register("GET /internal/v1/passes/{pass_name}/state", func(r *http.Request) (any, error) { return db.GetPassState(r.Context(), r.PathValue("pass_name")) })
	register("POST /internal/v1/passes/runs", outcomePost(func(r *http.Request, b outcome.PassRun) (any, error) { return db.RecordPassRun(r.Context(), b) }))
	register("GET /internal/v1/passes/runs/{turn_id}/receipt", func(r *http.Request) (any, error) { return db.GetPassRun(r.Context(), r.PathValue("turn_id")) })
}

// ParseArgoRelease reads a multi-source Argo CD Application: the chart
// source's revision is the chart version and the source with a git ref is
// the values revision. Each history entry names its own sources.
func ParseArgoRelease(raw []byte) (*outcome.ArgoRelease, error) {
	type source struct {
		Chart string `json:"chart"`
		Ref   string `json:"ref"`
	}
	var app struct {
		Spec struct {
			Sources []source `json:"sources"`
		} `json:"spec"`
		Status struct {
			Sync struct {
				Status string `json:"status"`
			} `json:"sync"`
			Health struct {
				Status string `json:"status"`
			} `json:"health"`
			History []struct {
				Revisions  []string  `json:"revisions"`
				Sources    []source  `json:"sources"`
				DeployedAt time.Time `json:"deployedAt"`
			} `json:"history"`
		} `json:"status"`
	}
	if err := json.Unmarshal(raw, &app); err != nil {
		return nil, err
	}
	rel := &outcome.ArgoRelease{Synced: app.Status.Sync.Status == "Synced", Healthy: app.Status.Health.Status == "Healthy"}
	for _, h := range app.Status.History {
		sources := h.Sources
		if len(sources) == 0 {
			sources = app.Spec.Sources
		}
		if len(sources) != len(h.Revisions) {
			continue
		}
		var d outcome.ArgoDeployment
		for i, s := range sources {
			switch {
			case s.Chart != "":
				d.Chart = h.Revisions[i]
			case s.Ref != "":
				d.Revision = h.Revisions[i]
			}
		}
		if d.Chart == "" || d.Revision == "" || h.DeployedAt.IsZero() {
			continue
		}
		d.DeployedAt = h.DeployedAt
		rel.History = append(rel.History, d)
	}
	sort.SliceStable(rel.History, func(i, j int) bool { return rel.History[i].DeployedAt.Before(rel.History[j].DeployedAt) })
	return rel, nil
}
