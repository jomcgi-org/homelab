package discord

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

// fakeStats keeps the arguments of each call.
type fakeStats struct {
	activity []archive.ActivityArgs
	usage    []archive.UsageStatsArgs
	counted  archive.ActivityResult
	used     archive.UsageStatsResult
	err      error
}

func (s *fakeStats) ServerActivity(_ context.Context, a archive.ActivityArgs) (archive.ActivityResult, error) {
	s.activity = append(s.activity, a)
	return s.counted, s.err
}

func (s *fakeStats) BosunUsage(_ context.Context, a archive.UsageStatsArgs) (archive.UsageStatsResult, error) {
	s.usage = append(s.usage, a)
	return s.used, s.err
}

func newStats(t *testing.T) (*toolFixture, *fakeStats) {
	t.Helper()
	f, s := newTools(t), &fakeStats{}
	f.b.Stats = s
	return f, s
}

// The server, the channels and the author are those of the turn.
// invariant: HOME-2681-1
func TestTheStatsReadOnlyTheScopeOfTheTurn(t *testing.T) {
	for name, c := range map[string]struct {
		channel  string
		channels []string
	}{
		"open":    {openA, []string{openA, openA2, threadA}},
		"private": {closedA, []string{closedA, openA2, openA, threadA}},
		"unknown": {missingA, []string{missingA}},
	} {
		f, s := newStats(t)
		f.call(t, c.channel, "server_activity", `{"group_by":"author","from":"2026-11-01","to":"2026-11-02","channel":"`+privThreadA+`","author":"ann","include_bots":true,"limit":3}`)
		f.call(t, c.channel, "bosun_usage", `{"group_by":"user","from":"2026-11-01","to":"2026-11-02","channel":"#general","user":"me","limit":4}`)
		if len(s.activity) != 1 || len(s.usage) != 1 {
			t.Fatalf("%s: calls %+v", name, s)
		}
		a, u := s.activity[0], s.usage[0]
		if a.Server != placeGuildA || !slices.Equal(a.AllowedChannels, c.channels) || !a.Now.Equal(f.b.now()) {
			t.Errorf("%s: server_activity reads %q %q at %s", name, a.Server, a.AllowedChannels, a.Now)
		}
		if a.GroupBy != "author" || a.From != "2026-11-01" || a.To != "2026-11-02" || a.Channel != privThreadA || a.Author != "ann" || !a.IncludeBots || a.Limit != 3 {
			t.Errorf("%s: arguments %+v", name, a)
		}
		if u.Server != placeGuildA || !slices.Equal(u.AllowedChannels, c.channels) || u.AuthorID != "u1" || u.AuthorName != "ann" || !u.Now.Equal(f.b.now()) {
			t.Errorf("%s: bosun_usage reads %+v", name, u)
		}
		if u.GroupBy != "user" || u.From != "2026-11-01" || u.To != "2026-11-02" || u.Channel != "#general" || u.User != "me" || u.Limit != 4 {
			t.Errorf("%s: arguments %+v", name, u)
		}
	}
}

// invariant: HOME-2681-1
func TestAWrongStatsCallReadsNothing(t *testing.T) {
	f, s := newStats(t)
	for name, args := range map[string]string{
		"another server":   `{"group_by":"day","server":"` + placeGuildB + `"}`,
		"own server":       `{"group_by":"day","Server":"` + placeGuildA + `"}`,
		"guild":            `{"group_by":"day","guild_id":"` + placeGuildB + `"}`,
		"allowed channels": `{"group_by":"day","AllowedChannels":["` + closedA + `"]}`,
		"author ID":        `{"group_by":"day","AuthorID":"u2"}`,
		"time":             `{"group_by":"day","Now":"2026-11-01T00:00:00Z"}`,
		"SQL":              `{"group_by":"day","query":"SELECT heron"}`,
		"a wrong type":     `{"group_by":["day"]}`,
		"no JSON":          `heron`,
	} {
		for _, tool := range []string{"server_activity", "bosun_usage"} {
			if got := f.call(t, openA, tool, args); !strings.Contains(got, `{"error":"Invalid arguments`) {
				t.Errorf("%s, %s: %s", tool, name, got)
			}
		}
	}
	if len(s.activity)+len(s.usage) != 0 {
		t.Errorf("the archive was read: %+v", s)
	}

	s.err = &archive.ParamError{Param: "group_by", Message: "must be one of day"}
	if got := f.call(t, openA, "bosun_usage", `{"group_by":"heron"}`); got != `{"error":"Invalid group_by: must be one of day"}` {
		t.Errorf("a wrong group: %s", got)
	}
	s.err = errors.New("dial tcp 192.0.2.1: refused")
	if got := f.call(t, openA, "server_activity", `{"group_by":"day"}`); got != `{"error":"`+errToolFailed.text+`"}` {
		t.Errorf("no database: %s", got)
	}
	if out := f.log.String(); strings.Contains(out, "heron") || !strings.Contains(out, "dial tcp") {
		t.Errorf("the log: %s", out)
	}
}

func TestTheStatsSchemasAreStrict(t *testing.T) {
	for name, c := range map[string]struct {
		schema json.RawMessage
		groups []string
		args   any
	}{
		"server_activity": {activitySchema, archive.ActivityGroups, archive.ActivityArgs{
			GroupBy: "x", From: "x", To: "x", Channel: "x", Author: "x", IncludeBots: true, Limit: 1, Server: "x", AllowedChannels: []string{"x"},
		}},
		"bosun_usage": {usageSchema, archive.UsageGroups, archive.UsageStatsArgs{
			GroupBy: "x", From: "x", To: "x", Channel: "x", User: "x", Limit: 1, Server: "x", AllowedChannels: []string{"x"}, AuthorID: "x", AuthorName: "x",
		}},
	} {
		var schema struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
			Required   []string `json:"required"`
			Additional *bool    `json:"additionalProperties"`
		}
		if err := json.Unmarshal(c.schema, &schema); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if schema.Additional == nil || *schema.Additional || !slices.Equal(schema.Required, []string{"group_by"}) || !slices.Equal(schema.Properties["group_by"].Enum, c.groups) {
			t.Errorf("%s: %s", name, c.schema)
		}
		// The schema has each argument that the call reads, and no other.
		var args map[string]any
		text, _ := json.Marshal(c.args)
		if err := json.Unmarshal(text, &args); err != nil {
			t.Fatal(err)
		}
		for arg := range args {
			if _, ok := schema.Properties[arg]; !ok {
				t.Errorf("%s does not name %s", name, arg)
			}
		}
		if len(args) != len(schema.Properties) || args["server"] != nil {
			t.Errorf("%s: %d arguments, %d in the schema", name, len(args), len(schema.Properties))
		}
	}
}

// A channel that the archive has no name for gets the one that the gateway sent.
// invariant: HOME-2681-1
func TestTheStatsNameOnlyChannelsOfTheScope(t *testing.T) {
	f, s := newStats(t)
	for id, name := range map[string]string{openA2: "chat", closedA: "secret"} {
		f.b.Places.Apply("CHANNEL_UPDATE", json.RawMessage(`{"id":"`+id+`","guild_id":"`+placeGuildA+`","name":"`+name+`","type":0}`))
	}
	s.counted.Rows = []archive.ActivityRow{
		{Bucket: "#old", ChannelID: openA2}, {Bucket: openA2, ChannelID: openA2}, {Bucket: missingA, ChannelID: missingA}, {Bucket: closedA, ChannelID: closedA}, {Bucket: openA2},
	}
	for _, r := range s.counted.Rows {
		s.used.Rows = append(s.used.Rows, archive.UsageRow{Bucket: r.Bucket, ChannelID: r.ChannelID})
	}
	turn := toolTurn{guildID: placeGuildA, channelID: openA, authorID: "u1", scope: RecallScope{channels: []string{openA, openA2, missingA}}}
	ctx := withToolTurn(t.Context(), turn)
	want := []string{"#old", "#chat", missingA, closedA, openA2}
	for _, tool := range []string{"server_activity", "bosun_usage"} {
		out, refused := f.b.turnTools(ctx).call(ctx, tool, `{"group_by":"channel"}`)
		if refused != nil {
			t.Fatal(refused)
		}
		text, _ := json.Marshal(out)
		var got struct {
			Rows []struct {
				Bucket string `json:"bucket"`
			} `json:"rows"`
		}
		if err := json.Unmarshal(text, &got); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range got.Rows {
			names = append(names, r.Bucket)
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s: %q, want %q", tool, names, want)
		}
	}
	// Filtering bosun_usage by a gateway Place name resolves only allowed channels.
	s.usage = nil
	if _, refused := f.b.turnTools(ctx).call(ctx, "bosun_usage", `{"group_by":"kind","channel":"#CHAT"}`); refused != nil {
		t.Fatal(refused)
	}
	if _, refused := f.b.turnTools(ctx).call(ctx, "bosun_usage", `{"group_by":"kind","channel":"#secret"}`); refused != nil {
		t.Fatal(refused)
	}
	if len(s.usage) != 2 || !slices.Equal(s.usage[0].ExtraChannels, []string{openA2}) || len(s.usage[1].ExtraChannels) != 0 {
		t.Errorf("ExtraChannels = %+v, want [%s] and []", s.usage, openA2)
	}
}

func TestTheAuthorSeesTheOwnCostLimitAndNoGlobalSpend(t *testing.T) {
	const spent = `"turns":3,"cost_micros":12345,"cost_usd":0.012345`
	for name, c := range map[string]struct {
		limit    CostLimit
		operator bool
		want     string
	}{
		"a member": {
			CostLimit{100_000, 24 * time.Hour},
			false,
			`{` + spent + `,"user_cost_limit_micros":100000,"user_cost_limit_usd":0.1,"user_cost_limit_window":"24h","user_cost_pct":12.345,"exempt":false}`,
		},
		"rounded": {
			CostLimit{70_000, 24 * time.Hour},
			false,
			`{` + spent + `,"user_cost_limit_micros":70000,"user_cost_limit_usd":0.07,"user_cost_limit_window":"24h","user_cost_pct":17.636,"exempt":false}`,
		},
		"Joe": {
			CostLimit{100_000, 24 * time.Hour},
			true,
			`{` + spent + `,"user_cost_limit_micros":100000,"user_cost_limit_usd":0.1,"user_cost_limit_window":"24h","exempt":true}`,
		},
		// The spend of 24 hours is no part of a limit for 90 minutes.
		"another window": {
			CostLimit{100_000, 90 * time.Minute},
			false,
			`{` + spent + `,"user_cost_limit_micros":100000,"user_cost_limit_usd":0.1,"user_cost_limit_window":"1h30m0s","exempt":false}`,
		},
		"no limit": {CostLimit{}, false, `{` + spent + `,"exempt":false}`},
	} {
		f, s := newStats(t)
		f.b.Config.UserCostLimit = c.limit
		// What all servers spent, and its limit.
		f.b.Config.GlobalCostLimit = CostLimit{987_654, 24 * time.Hour}
		f.b.Costs = NewCostLimiter(f.b.Config, nil, quiet)
		f.b.Costs.Settle(t.Context(), cost(f.b.now(), "u2", "0", 555_555))
		s.used = archive.UsageStatsResult{GroupBy: "day", Rows: []archive.UsageRow{}, Author24h: archive.AuthorSpend{Turns: 3, CostMicros: 12_345, CostUSD: 0.012345}}
		ctx := withToolTurn(t.Context(), toolTurn{
			guildID: placeGuildA, channelID: openA, authorID: "u1", operator: c.operator, scope: RecallScope{channels: []string{openA}},
		})
		out, refused := f.b.turnTools(ctx).call(ctx, "bosun_usage", `{"group_by":"day"}`)
		if refused != nil {
			t.Fatal(refused)
		}
		text, _ := json.Marshal(out)
		var got map[string]json.RawMessage
		if err := json.Unmarshal(text, &got); err != nil {
			t.Fatal(err)
		}
		if string(got["author_24h"]) != c.want || strings.Count(string(text), `"author_24h"`) != 1 {
			t.Errorf("%s: %s, want %s", name, got["author_24h"], c.want)
		}
		if s := string(text); strings.Contains(s, "global") || strings.Contains(s, "987654") || strings.Contains(s, "555555") {
			t.Errorf("%s: the answer has the global spend: %s", name, s)
		}
	}
}

// The log has the name of the tool, and nothing of the arguments or the answer.
func TestTheLogHasNoTextOfTheStats(t *testing.T) {
	f, s := newStats(t)
	s.counted.Rows = []archive.ActivityRow{{Bucket: "heron-name", Messages: 4242}}
	s.used.Rows = []archive.UsageRow{{Bucket: "heron-name", UsageTotals: archive.UsageTotals{CostMicros: 4242}}}
	for tool, filter := range map[string]string{"server_activity": "author", "bosun_usage": "user"} {
		if got := f.call(t, openA, tool, `{"group_by":"`+filter+`","`+filter+`":"heron-filter"}`); !strings.Contains(got, "heron-name") {
			t.Errorf("%s: %s", tool, got)
		}
		if out := f.log.String(); strings.Contains(out, "heron") || strings.Contains(out, "4242") || !strings.Contains(out, "tool="+tool) {
			t.Errorf("%s: the log is %s", tool, out)
		}
	}
}
