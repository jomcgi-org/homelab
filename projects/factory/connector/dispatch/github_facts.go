package dispatch

import "context"

// githubFactBatch bounds the facts one tick reads; the rest wait a tick.
const githubFactBatch = 1000

// wakeFromGitHubFacts makes owned PRs that new GitHub webhook facts name
// due for this tick's delivery and human-gate polls (HOME-1096). Those
// polls read GitHub as before, so a stale or repeated fact costs at most
// one poll and acts on nothing by itself.
func (e *Engine) wakeFromGitHubFacts(ctx context.Context) error {
	if !e.cfg.GitHubFacts {
		return nil
	}
	now := e.cfg.Now()
	for range 4 {
		w, err := e.st.WakeFromGitHubFacts(ctx, now.Add(-e.cfg.ReviewPoll), githubFactBatch)
		if err != nil {
			return err
		}
		e.m.GitHubFacts.Add(float64(w.Facts))
		e.m.GitHubWoken.Add(float64(w.PRs))
		for _, at := range w.Received {
			e.m.GitHubEventLag.Observe(now.Sub(at).Seconds())
		}
		if !w.More() {
			return nil
		}
	}
	return nil
}
