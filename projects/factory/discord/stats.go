package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// Stats of an OpenRouter turn (HOME-2808): server_activity counts the messages of
// the archive, and bosun_usage what Bosun's paid turns used. Both read only the
// channels that the turn recalls, in the turn's own server. Neither says what all
// servers together spent.

// StatsReader reads the stats of a server (archive.Store).
type StatsReader interface {
	ServerActivity(ctx context.Context, a archive.ActivityArgs) (archive.ActivityResult, error)
	BosunUsage(ctx context.Context, a archive.UsageStatsArgs) (archive.UsageStatsResult, error)
}

// The arguments that both tools have, without the last brace.
const statsWindowSchema = `"from":{"type":"string","description":"Start, RFC 3339 or a UTC date YYYY-MM-DD. Default: 30 days before to."},` +
	`"to":{"type":"string","description":"End, RFC 3339 or a UTC date (that day included). Default: now."},` +
	`"channel":{"type":"string","description":"Only this channel: an ID (its threads included) or a #name."},`

func groupBySchema(groups []string, description string) string {
	names, _ := json.Marshal(groups)
	text, _ := json.Marshal(description)
	return fmt.Sprintf(`"group_by":{"type":"string","enum":%s,"description":%s},`, names, text)
}

var (
	activitySchema = json.RawMessage(`{"type":"object","properties":{` +
		groupBySchema(archive.ActivityGroups, "What one row is. hour is the hour of the day and week starts on Monday, both UTC.") + statsWindowSchema +
		`"author":{"type":"string","description":"Only this author: an ID or a part of the name."},` +
		`"include_bots":{"type":"boolean","description":"Count messages of bots too. Default: false."},` +
		`"limit":{"type":"integer","minimum":1,"maximum":367,"description":"Most rows. channel and author: default 30, at most 100. day: 367, week: 54, hour: 24, weekday: 7. Days and weeks keep the newest."}},` +
		`"required":["group_by"],"additionalProperties":false}`)
	usageSchema = json.RawMessage(`{"type":"object","properties":{` +
		groupBySchema(archive.UsageGroups, "What one row is. hour is the hour of the day and week starts on Monday, both UTC. kind is turn or research.") + statsWindowSchema +
		`"user":{"type":"string","description":"Only this member: me (the author), an ID or a part of the name."},` +
		`"limit":{"type":"integer","minimum":1,"maximum":100,"description":"Most rows. channel, user, model and kind: default 30, at most 100. day: 91, week: 14, hour: 24. Days and weeks keep the newest."}},` +
		`"required":["group_by"],"additionalProperties":false}`)
)

// authorUsage is the author's last 24 hours beside the cost limit of a user.
type authorUsage struct {
	archive.AuthorSpend
	LimitMicros int64   `json:"user_cost_limit_micros,omitempty"`
	LimitUSD    float64 `json:"user_cost_limit_usd,omitempty"`
	LimitWindow string  `json:"user_cost_limit_window,omitempty"`
	// Pct is the percentage of the limit. An exempt author has none.
	Pct *float64 `json:"user_cost_pct,omitempty"`
	// Exempt says that the cost limit of a user does not bind the author.
	Exempt bool `json:"exempt"`
}

// usageAnswer is the archive's answer with more of the author.
type usageAnswer struct {
	archive.UsageStatsResult
	Author24h authorUsage `json:"author_24h"`
}

// addStatsTools lets a turn read the stats of the channels that it may recall.
// The server, the channels and the author come from the turn, never from an
// argument.
// invariant: HOME-2681-1
func (b *Bridge) addStatsTools(t *turnTools, turn toolTurn) {
	if b.Stats == nil {
		return
	}
	allowed := turn.scope.allowedChannels()
	if g := b.Config.Guilds[turn.guildID]; g.Ingest || g.History {
		t.add("server_activity",
			"Count the messages of this Discord server for each day, week, hour, weekday, channel or author. Use it for how active the server, a channel or a member is. "+
				"It reads only the channels that this conversation can read, and gives numbers and names, no message text.",
			activitySchema,
			func(ctx context.Context, args string) (any, error) {
				var a archive.ActivityArgs
				if err := decodeArgs(args, &a); err != nil {
					return nil, err
				}
				a.Server, a.AllowedChannels, a.Now = turn.guildID, allowed, b.now()
				out, err := b.Stats.ServerActivity(ctx, a)
				if err != nil {
					return nil, err
				}
				for i := range out.Rows {
					out.Rows[i].Bucket = b.statsChannelName(turn, out.Rows[i].Bucket, out.Rows[i].ChannelID)
				}
				return out, nil
			})
	}
	t.add("bosun_usage",
		"Add up Bosun's paid turns, tokens and cost in this Discord server for each day, week, hour, channel, user, model or kind of turn, for the last 90 days. "+
			"author_24h is what the author used in the last 24 hours. It reads only the channels that this conversation can read, so the real total can be higher.",
		usageSchema,
		func(ctx context.Context, args string) (any, error) {
			var a archive.UsageStatsArgs
			if err := decodeArgs(args, &a); err != nil {
				return nil, err
			}
			a.Server, a.AllowedChannels, a.AuthorID, a.AuthorName, a.Now = turn.guildID, allowed, turn.authorID, turn.authorName, b.now()
			a.ExtraChannels = b.statsMatchingChannels(turn, a.Channel)
			out, err := b.Stats.BosunUsage(ctx, a)
			if err != nil {
				return nil, err
			}
			for i := range out.Rows {
				out.Rows[i].Bucket = b.statsChannelName(turn, out.Rows[i].Bucket, out.Rows[i].ChannelID)
			}
			return usageAnswer{out, authorQuota(out.Author24h, b.Config.UserCostLimit, turn.operator)}, nil
		})
}

// statsChannelName names a channel that the archive had no name for. Only a
// channel that the turn may read gets one.
// invariant: HOME-2681-1
func (b *Bridge) statsChannelName(turn toolTurn, bucket, channelID string) string {
	if channelID == "" || bucket != channelID || !slices.Contains(turn.scope.allowedChannels(), channelID) {
		return bucket
	}
	if name := b.Places.Lookup(turn.guildID, channelID).Channel.Name; name != "" {
		return "#" + name
	}
	return bucket
}

// statsMatchingChannels finds allowed channels whose gateway Place name matches
// a channel name filter, so bosun_usage can filter channels with no archived
// messages. Only channels in the turn's scope are checked.
// invariant: HOME-2681-1
func (b *Bridge) statsMatchingChannels(turn toolTurn, channel string) []string {
	c := strings.TrimPrefix(strings.TrimSpace(channel), "#")
	if c == "" {
		return nil
	}
	var ids []string
	for _, id := range turn.scope.allowedChannels() {
		if name := b.Places.Lookup(turn.guildID, id).Channel.Name; name != "" && strings.EqualFold(name, c) {
			ids = append(ids, id)
		}
	}
	return ids
}

// authorQuota puts the cost limit of a user beside what the author spent. The
// spend is of 24 hours, so a limit with another window gets no percentage. The
// global limit is not here: its spend is of all servers.
func authorQuota(spent archive.AuthorSpend, limit CostLimit, operator bool) authorUsage {
	u := authorUsage{AuthorSpend: spent, Exempt: operator}
	if limit.Micros <= 0 {
		return u
	}
	u.LimitMicros, u.LimitUSD, u.LimitWindow = limit.Micros, float64(limit.Micros)/1e6, limit.Window.String()
	if limit.Window%time.Hour == 0 {
		u.LimitWindow = fmt.Sprintf("%dh", limit.Window/time.Hour)
	}
	if !operator && limit.Window == 24*time.Hour {
		pct := math.Round(float64(spent.CostMicros)/float64(limit.Micros)*100*1000) / 1000
		u.Pct = &pct
	}
	return u
}
