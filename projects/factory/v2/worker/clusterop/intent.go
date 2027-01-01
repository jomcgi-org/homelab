package clusterop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

// WriteIntents is the durable record of outside writes in factory-artifacts.
type WriteIntents interface {
	GetWorkItemState(ctx context.Context, workItemKey string) (author.WorkItemStateRecord, error)
	ReserveWriteIntent(ctx context.Context, workItemKey string, req author.ReserveIntentRequest) (author.WriteIntentRecord, bool, error)
	SettleWriteIntent(ctx context.Context, workItemKey, intentID string, req author.SettleIntentRequest) (author.WriteIntentRecord, error)
}

// The kinds of the write intents.
const (
	intentCheck   = "capacity_check"
	intentComment = "capacity_comment"
)

// intentLease is how long the owner of a reserved intent can still write. It is
// longer than reviewBudget, which bounds the owner.
const intentLease = 2 * time.Minute

// errWriteInFlight says that another attempt may write the same thing now.
var errWriteInFlight = errors.New("another attempt has reserved this write")

// digest names a text in an intent ID.
func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:6])
}

// keyedWrite is one write on GitHub that must not happen twice.
type keyedWrite struct {
	// key names the pull request. id names the action, the head and the answer.
	key, kind, id string
	// find looks on GitHub for the write of an intent, made by our own App.
	find func(ctx context.Context, intentID string) (externalID string, found bool, err error)
	// write gives GitHub the intent ID too, so that find sees it.
	write func(ctx context.Context, intentID string) (externalID string, err error)
}

// writeOnce reserves an intent, writes, and settles the intent. An intent that is
// reserved already can have a write with a lost answer, so it looks for the write
// first. Without one, it tries again only after the lease of the first owner.
func writeOnce(ctx context.Context, intents WriteIntents, now time.Time, w keyedWrite) error {
	state, err := intents.GetWorkItemState(ctx, w.key)
	if err != nil && !errors.Is(err, conflict.ErrNotFound) {
		return fmt.Errorf("read the write intents: %w", err)
	}
	ended := map[string]bool{}
	for _, i := range state.Intents {
		ended[i.IntentID] = i.Status == author.IntentStatusAborted
	}
	id := w.id
	for n := 2; ended[id]; n++ {
		id = fmt.Sprintf("%s:%d", w.id, n)
	}
	intent, created, err := intents.ReserveWriteIntent(ctx, w.key, author.ReserveIntentRequest{IntentID: id, ActionKind: w.kind, PayloadDigest: digest(id)})
	if err != nil {
		return fmt.Errorf("reserve %s: %w", w.kind, err)
	}
	settle := func(status, externalID string) error {
		if _, err := intents.SettleWriteIntent(ctx, w.key, id, author.SettleIntentRequest{Status: status, ExternalID: externalID}); err != nil {
			return fmt.Errorf("settle %s: %w", w.kind, err)
		}
		return nil
	}
	if !created {
		if intent.Status != author.IntentStatusReserved {
			return nil
		}
		externalID, found, err := w.find(ctx, id)
		switch {
		case err != nil:
			return err
		case found:
			return settle(author.IntentStatusSettled, externalID)
		case now.Sub(intent.CreatedAt) < intentLease:
			return errWriteInFlight
		}
		if err := settle(author.IntentStatusAborted, ""); err != nil {
			return err
		}
		return writeOnce(ctx, intents, now, w)
	}
	externalID, err := w.write(ctx, id)
	if err != nil {
		if errors.Is(err, conflict.ErrRefused) || errors.Is(err, conflict.ErrForbidden) {
			// GitHub wrote nothing, so the next attempt needs no lease.
			return errors.Join(err, settle(author.IntentStatusAborted, ""))
		}
		return err // the answer can be lost, so the intent stays reserved
	}
	return settle(author.IntentStatusSettled, externalID)
}
