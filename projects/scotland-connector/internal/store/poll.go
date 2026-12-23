package store

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/r2"
)

// recovered is how many good refreshes in a row end an outage. A store that is
// half down lets some refreshes through.
const recovered = 5

// poll refreshes a snapshot now and then each interval until ctx ends. One
// refresh can take one interval. While it fails, the last good copy serves.
//
// An outage gets a line when it starts, one for each hour that it lasts and one
// when it ends. A line for each try hid the other warnings: 97% of the log was
// about one snapshot that nothing publishes. When such a snapshot arrives and
// the store refuses it, the reason gets its line at once.
func poll(ctx context.Context, log *slog.Logger, snapshot string, interval time.Duration, refresh func(context.Context) error) {
	var since, logged time.Time
	var absent bool // The last line said that the snapshot does not exist.
	var good int
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		rctx, cancel := context.WithTimeout(ctx, interval)
		err := refresh(rctx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		switch now := time.Now(); {
		case err != nil:
			good = 0
			if since.IsZero() {
				since = now
			}
			missing := errors.Is(err, r2.ErrNotFound)
			if now.Sub(logged) >= time.Hour || absent && !missing {
				logged, absent = now, missing
				log.Warn(snapshot+" snapshot refresh failed", "failing_since", since, "err", err)
			}
		case !since.IsZero():
			if good++; good == recovered {
				// The log agent drops a line below this level.
				log.Warn(snapshot+" snapshot refresh works again", "failing_since", since)
				since, logged = time.Time{}, time.Time{}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
