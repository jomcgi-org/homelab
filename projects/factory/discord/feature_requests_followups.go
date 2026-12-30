package discord

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

type RequestDiscord interface {
	Channel(context.Context, string) (Channel, error)
	StartThread(context.Context, string, string, string) (string, error)
	Send(context.Context, string, Reply) error
}

func frThreadName(title string) string { return clipRunes(title, maxThreadName-1) }

func (b *Bridge) RunFeatureRequests(ctx context.Context, rest RequestDiscord) {
	ticker := time.NewTicker(2 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f := b.FeatureRequests
			rows, err := f.Store.OpenFeatureRequests(ctx, slices.Collect(maps.Keys(b.Config.Guilds)))
			if err != nil {
				b.Log.Warn("feature request scan failed")
				continue
			}
			for _, r := range rows {
				if ctx.Err() != nil {
					return
				}
				if err := b.followRequest(ctx, rest, r); err != nil {
					b.Log.Warn("feature request follow-up failed", "request", r.ID)
				}
			}
		}
	}
}

// invariant: HOME-2825-1
// invariant: HOME-2838-1
func (b *Bridge) followRequest(ctx context.Context, rest RequestDiscord, r archive.FeatureRequest) error {
	f := b.FeatureRequests
	thread, replyTo := r.ThreadID, ""
	closeRequest := func() error { return f.Store.UpdateFeatureRequestState(ctx, r.ID, thread, "closed") }
	if reason := b.latePostRefused(ctx, r.GuildID, r.ChannelID); reason != "" {
		if reason == refusedUnchecked {
			return nil
		}
		return closeRequest()
	}
	state, summary, err := f.Tracker.GetFeatureRequestState(ctx, f.Project, r.IssueID)
	if errors.Is(err, errIssueGone) {
		return closeRequest()
	}
	if err != nil || state == "pending" || state == r.LastState {
		return err
	}
	// A cancellation looks like a decline in HOME. Wait for any edit to
	// finish, then check the local state before starting a thread or posting.
	if r.LastState == "pending" {
		lock := f.editLock(r.GuildID)
		lock.Lock()
		current, err := f.Store.GetFeatureRequest(ctx, r.ID, r.GuildID, []string{r.ChannelID})
		lock.Unlock()
		if errors.Is(err, archive.ErrNotFound) {
			return nil
		}
		if err != nil || current.LastState != "pending" {
			return err
		}
		r.Title = current.Title
	}
	if thread == "" {
		ch, err := rest.Channel(ctx, r.ChannelID)
		if channelGone(err) {
			return closeRequest()
		}
		if err != nil {
			return err
		}
		if b.Config.Operator.covers(r.GuildID, r.ChannelID, ch.ParentID) {
			return closeRequest()
		}
		if threadTypes[ch.Type] {
			thread, replyTo = r.ChannelID, r.MessageID
		} else {
			thread, err = rest.StartThread(ctx, r.ChannelID, r.MessageID, frThreadName(r.Title))
			if err != nil || thread == "" {
				thread, replyTo = "", r.MessageID
			} else {
				// Save the new destination before sending so that retries reuse it.
				if err := f.Store.UpdateFeatureRequestState(ctx, r.ID, thread, r.LastState); err != nil {
					return err
				}
			}
		}
	}
	dest := thread
	if dest == "" {
		dest = r.ChannelID
	}
	if b.Config.Operator.covers(r.GuildID, dest, r.ChannelID) {
		return closeRequest()
	}
	text := r.IssueKey + " · " + state
	if summary != "" {
		text += "\n" + summary
	}
	reply := NewReply(text, replyTo)
	// A lost HTTP response or failed state write can cause a retry.
	nonce := sha256.Sum256([]byte(fmt.Sprintf("fr:%d:%s", r.ID, state)))
	reply.Nonce, reply.EnforceNonce = hex.EncodeToString(nonce[:12]), true
	if err := rest.Send(ctx, dest, reply); err != nil {
		if channelGone(err) {
			return closeRequest()
		}
		return err
	}
	return f.Store.UpdateFeatureRequestState(ctx, r.ID, thread, state)
}
