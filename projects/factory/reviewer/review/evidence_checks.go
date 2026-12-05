package review

import (
	"context"
	"log/slog"
	"sort"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

type evidenceContext struct {
	round   int
	commits Commits
	engine  *Engine
	binding *Binding
	pr      github.PullRequest
	inputs  *inputs
	report  *Report
	prior   []Finding
	goalKey string
	log     *slog.Logger
}

type evidenceCheck struct {
	order int
	run   func(context.Context, evidenceContext) string
}

type evidencePhase []evidenceCheck

var beforeScope, afterScope evidencePhase

// register runs during package initialization. Lower orders run first.
func (phase *evidencePhase) register(order int, run func(context.Context, evidenceContext) string) {
	for _, check := range *phase {
		if check.order == order {
			panic("duplicate evidence check order")
		}
	}
	*phase = append(*phase, evidenceCheck{order, run})
	sort.Slice(*phase, func(i, j int) bool { return (*phase)[i].order < (*phase)[j].order })
}

func (phase evidencePhase) run(ctx context.Context, c evidenceContext) string {
	for _, check := range phase {
		if reason := check.run(ctx, c); reason != "" {
			return reason
		}
	}
	return ""
}
