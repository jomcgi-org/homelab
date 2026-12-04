package dispatch

import (
	"context"
	"database/sql"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/store"
)

// githubFactBatch bounds the facts one tick reads; the rest wait a tick.
const githubFactBatch = 1000

// githubFactGap is the least time between two fact-driven polls of one PR,
// so a CI burst costs one poll per gap, not one per tick.
const githubFactGap = 15 * time.Second

// wakeFromGitHubFacts makes owned PRs that new GitHub webhook facts name
// due for this tick's delivery and human-gate polls (HOME-1096). Those
// polls read GitHub as before, so a stale or repeated fact costs at most
// one poll and acts on nothing by itself.
func (e *Engine) wakeFromGitHubFacts(ctx context.Context) error {
	if !e.cfg.GitHubFacts && len(e.cfg.GitHubWakeRepositories) == 0 {
		return nil
	}
	now := e.cfg.Now()
	for range 4 {
		var w store.GitHubFactsWoken
		err := e.w.Tx(ctx, func(tx *sql.Tx) error {
			var err error
			w, err = store.WakeScopedGitHubFacts(ctx, tx, now, e.cfg.ReviewPoll, min(githubFactGap, e.cfg.ReviewPoll), githubFactBatch, e.cfg.GitHubWakeRepositories, e.cfg.GitHubFacts, githubReconcileInterval)
			return err
		})
		if err != nil {
			return err
		}
		e.m.GitHubFacts.Add(float64(w.Facts))
		e.m.GitHubWoken.Add(float64(w.PRs))
		if w.Merged > 0 {
			// A merged PR may close an issue: scan this tick (HOME-1572).
			e.sessionMergeWake = true
		}
		for _, at := range w.Received {
			e.m.GitHubEventLag.Observe(now.Sub(at).Seconds())
		}
		if !w.More() {
			return nil
		}
	}
	return nil
}
