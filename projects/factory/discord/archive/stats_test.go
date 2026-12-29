package archive

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	hiddenID = "1501965852042331003" // A private channel.
	samID    = "1501965852042339998"
	alexID   = "1501965852042339997"
	ghostID  = "1501965852042339996" // Writes only in the private channel.
	farID    = "1501965852042339995" // A member of the other server.
	helperID = "1501965852042339994" // A bot.
)

// statsNow is Friday 2026-11-20 at noon.
var statsNow = day.Add(12 * time.Hour)

var openChannels = []string{general, thread, random}

// seedStats writes messages over nine days, in open channels, in a private one
// and in another server.
func seedStats(t *testing.T, s *Store) {
	t.Helper()
	authors := map[string]string{"joe": joe, "sam (Sammy)": samID, "sam (Samuel)": samID, "alex": alexID, "ghost": ghostID, "far": farID, "helper": helperID}
	names := map[string]string{general: "general", thread: "plans", random: "random", hiddenID: "secret-plans"}
	var rows []Row
	add := func(minutes int, server, channel, author string) {
		r := Row{
			ID: id(minutes), GuildID: server, ChannelID: channel, ChannelName: names[channel], AuthorID: authors[author], AuthorName: author,
			AuthorBot: author == "helper", SentAt: day.Add(time.Duration(minutes) * time.Minute), Content: "text",
		}
		if channel == thread {
			r.ThreadParentID = general
		}
		rows = append(rows, r)
	}
	const d = 24 * 60
	add(-8*d+60, guild, general, "joe")         // Thursday 12, 01:00
	add(-8*d+61, guild, general, "sam (Sammy)") // Thursday 12, 01:01
	add(-4*d+60, guild, random, "joe")          // Monday 16, 01:00
	add(-1, guild, general, "joe")              // Thursday 19, 23:59
	add(0, guild, general, "joe")               // Friday 20, 00:00
	add(1, guild, thread, "sam (Samuel)")       // Friday 20, 00:01
	add(2, guild, general, "helper")            // A bot.
	add(3, guild, general, "alex")              // Deleted below.
	add(4, guild, hiddenID, "ghost")            // Private.
	add(5, guild, hiddenID, "joe")              // Private.
	add(6, other, general, "far")               // The same channel ID in another server.
	add(7, other, random, "joe")                // Another server.
	add(-400*d, guild, general, "alex")         // Too old.
	if err := s.Upsert(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(t.Context(), guild, general, []string{id(3)}); err != nil {
		t.Fatal(err)
	}
}

func activityRows(r ActivityResult) string {
	var out []string
	for _, row := range r.Rows {
		s := fmt.Sprintf("%s=%d", row.Bucket, row.Messages)
		if row.ActiveDays != 0 {
			s += fmt.Sprintf("/%dd", row.ActiveDays)
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// invariant: HOME-2681-1
func TestServerActivityCountsTheAllowedChannelsInEachGroup(t *testing.T) {
	s, _, _ := setup(t)
	seedStats(t, s)
	for name, c := range map[string]struct {
		args   ActivityArgs
		want   string
		totals ActivityTotals
		cut    bool
	}{
		"day":     {ActivityArgs{GroupBy: "day"}, "2026-11-12=2 2026-11-16=1 2026-11-19=1 2026-11-20=2", ActivityTotals{6, 2, 3}, false},
		"week":    {ActivityArgs{GroupBy: "week"}, "2026-11-09=2 2026-11-16=4", ActivityTotals{6, 2, 3}, false},
		"hour":    {ActivityArgs{GroupBy: "hour"}, "00=2 01=3 23=1", ActivityTotals{6, 2, 3}, false},
		"weekday": {ActivityArgs{GroupBy: "weekday"}, "Mon=1 Thu=3 Fri=2", ActivityTotals{6, 2, 3}, false},
		"channel": {ActivityArgs{GroupBy: "channel"}, "#general=4 #plans=1 #random=1", ActivityTotals{6, 2, 3}, false},
		// The newest name of a member counts.
		"author":          {ActivityArgs{GroupBy: "author"}, "joe=4/4d sam (Samuel)=2/2d", ActivityTotals{6, 2, 3}, false},
		"bots too":        {ActivityArgs{GroupBy: "author", IncludeBots: true}, "joe=4/4d sam (Samuel)=2/2d helper=1/1d", ActivityTotals{7, 3, 3}, false},
		"the newest days": {ActivityArgs{GroupBy: "day", Limit: 2}, "2026-11-19=1 2026-11-20=2", ActivityTotals{6, 2, 3}, true},
		"the top channel": {ActivityArgs{GroupBy: "channel", Limit: 1}, "#general=4", ActivityTotals{6, 2, 3}, true},
		"exactly full":    {ActivityArgs{GroupBy: "channel", Limit: 3}, "#general=4 #plans=1 #random=1", ActivityTotals{6, 2, 3}, false},
		"from a date":     {ActivityArgs{GroupBy: "day", From: "2026-11-16"}, "2026-11-16=1 2026-11-19=1 2026-11-20=2", ActivityTotals{4, 2, 3}, false},
		// The end day is included.
		"to a date":            {ActivityArgs{GroupBy: "day", To: "2026-11-19"}, "2026-11-12=2 2026-11-16=1 2026-11-19=1", ActivityTotals{4, 2, 2}, false},
		"to a time":            {ActivityArgs{GroupBy: "day", From: "2026-11-19", To: "2026-11-20T00:00:00Z"}, "2026-11-19=1", ActivityTotals{1, 1, 1}, false},
		"a channel name":       {ActivityArgs{GroupBy: "author", Channel: "#General"}, "joe=3/3d sam (Sammy)=1/1d", ActivityTotals{4, 2, 1}, false},
		"a channel ID":         {ActivityArgs{GroupBy: "channel", Channel: general}, "#general=4 #plans=1", ActivityTotals{5, 2, 2}, false},
		"an author name":       {ActivityArgs{GroupBy: "channel", Author: "@SAM"}, "#general=1 #plans=1", ActivityTotals{2, 1, 2}, false},
		"an author ID":         {ActivityArgs{GroupBy: "channel", Author: joe}, "#general=3 #random=1", ActivityTotals{4, 1, 2}, false},
		"a wildcard":           {ActivityArgs{GroupBy: "channel", Author: "%"}, "", ActivityTotals{}, false},
		"a deleted message":    {ActivityArgs{GroupBy: "author", Author: "alex"}, "", ActivityTotals{}, false},
		"a private channel":    {ActivityArgs{GroupBy: "day", Channel: hiddenID}, "", ActivityTotals{}, false},
		"its name":             {ActivityArgs{GroupBy: "day", Channel: "#secret-plans"}, "", ActivityTotals{}, false},
		"its member":           {ActivityArgs{GroupBy: "author", Author: "ghost"}, "", ActivityTotals{}, false},
		"a member of another":  {ActivityArgs{GroupBy: "author", Author: farID}, "", ActivityTotals{}, false},
		"only the own channel": {ActivityArgs{GroupBy: "author", AllowedChannels: []string{hiddenID}}, "ghost=1/1d joe=1/1d", ActivityTotals{2, 2, 1}, false},
		"no channel":           {ActivityArgs{GroupBy: "day", AllowedChannels: []string{}}, "", ActivityTotals{}, false},
		"no channel ID":        {ActivityArgs{GroupBy: "day", AllowedChannels: []string{"", "x"}}, "", ActivityTotals{}, false},
	} {
		c.args.Server, c.args.Now = guild, statsNow
		if c.args.AllowedChannels == nil {
			c.args.AllowedChannels = openChannels
		}
		got, err := s.ServerActivity(t.Context(), c.args)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if activityRows(got) != c.want || got.Totals != c.totals || got.Truncated != c.cut || got.Rows == nil || got.Note != statsNote {
			t.Errorf("%s: rows %q, totals %+v, truncated %t; want %q, %+v, %t", name, activityRows(got), got.Totals, got.Truncated, c.want, c.totals, c.cut)
		}
		if text, _ := json.Marshal(got); !slices.Contains(c.args.AllowedChannels, hiddenID) &&
			(strings.Contains(string(text), "secret-plans") || strings.Contains(string(text), "ghost") || strings.Contains(string(text), hiddenID)) {
			t.Errorf("%s: the answer names a private place: %s", name, text)
		}
	}
	// A nil list is no list of each channel.
	got, err := s.ServerActivity(t.Context(), ActivityArgs{Server: guild, GroupBy: "day", Now: statsNow})
	if err != nil || len(got.Rows) != 0 || got.Totals.Messages != 0 {
		t.Errorf("without a list: %+v, %v", got, err)
	}
	got, err = s.ServerActivity(t.Context(), ActivityArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "channel", Now: statsNow})
	if err != nil || got.Rows[0].ChannelID != general || got.From != "2026-10-21T12:00:00Z" || got.To != "2026-11-20T12:00:00Z" {
		t.Errorf("%+v, %v", got, err)
	}
	// A server sees its own rows of a channel ID that both have.
	got, err = s.ServerActivity(t.Context(), ActivityArgs{Server: other, AllowedChannels: openChannels, GroupBy: "author", Now: statsNow})
	if err != nil || activityRows(got) != "far=1/1d joe=1/1d" {
		t.Errorf("the other server: %q, %v", activityRows(got), err)
	}
}

func TestAChannelWithoutANameIsItsID(t *testing.T) {
	s, _, _ := setup(t)
	r := row(1, general, "joe", "x")
	r.ChannelName = ""
	if err := s.Upsert(t.Context(), []Row{r}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnUsage(t.Context(), TurnUsage{AttemptID: "a", At: statsNow.Add(-time.Hour), UserID: joe, GuildID: guild, ChannelID: general, MessageID: id(1), CostMicros: 1}); err != nil {
		t.Fatal(err)
	}
	a, err := s.ServerActivity(t.Context(), ActivityArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "channel", Now: statsNow})
	if err != nil || len(a.Rows) != 1 || a.Rows[0].Bucket != general || a.Rows[0].ChannelID != general {
		t.Errorf("activity %+v, %v", a, err)
	}
	u, err := s.BosunUsage(t.Context(), UsageStatsArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "channel", Now: statsNow})
	if err != nil || len(u.Rows) != 1 || u.Rows[0].Bucket != general || u.Rows[0].ChannelID != general {
		t.Errorf("usage %+v, %v", u, err)
	}
}

func TestTheStatsRefuseAWrongArgument(t *testing.T) {
	s, _, _ := setup(t)
	for name, c := range map[string]struct {
		server, group, from, to string
		limit                   int
		param                   string
		usageOnly               bool
	}{
		"no server":        {"", "day", "", "", 0, "server", false},
		"no server ID":     {"x", "day", "", "", 0, "server", false},
		"no group":         {guild, "", "", "", 0, "group_by", false},
		"unknown group":    {guild, "1; DROP TABLE discord_message", "", "", 0, "group_by", false},
		"bad from":         {guild, "day", "yesterday", "", 0, "from", false},
		"bad to":           {guild, "day", "", "now", 0, "to", false},
		"backwards":        {guild, "day", "2026-11-20", "2026-11-18", 0, "from", false},
		"empty window":     {guild, "day", "2026-11-20T00:00:00Z", "2026-11-20T00:00:00Z", 0, "from", false},
		"in the future":    {guild, "day", "2027-01-01", "", 0, "from", false},
		"too long":         {guild, "day", "2025-11-19", "2026-11-20", 0, "from", false},
		"negative limit":   {guild, "channel", "", "", -1, "limit", false},
		"channel limit":    {guild, "channel", "", "", 101, "limit", false},
		"day limit":        {guild, "day", "", "", 368, "limit", false},
		"week limit":       {guild, "week", "", "", 55, "limit", false},
		"hour limit":       {guild, "hour", "", "", 25, "limit", false},
		"over 90 days":     {guild, "day", "2026-08-21", "2026-11-19", 0, "from", true},
		"before retention": {guild, "day", "2026-01-01", "2026-01-31", 0, "from", true},
		"no such group":    {guild, "weekday", "", "", 0, "group_by", true},
		"no author group":  {guild, "author", "", "", 0, "group_by", true},
	} {
		var param *ParamError
		// A wrong call is wrong also when it may read nothing.
		for _, allowed := range [][]string{openChannels, nil} {
			_, err := s.BosunUsage(t.Context(), UsageStatsArgs{Server: c.server, AllowedChannels: allowed, GroupBy: c.group, From: c.from, To: c.to, Limit: c.limit, Now: statsNow})
			if !errors.As(err, &param) || param.Param != c.param {
				t.Errorf("usage, %s: %v", name, err)
			}
			_, err = s.ServerActivity(t.Context(), ActivityArgs{Server: c.server, AllowedChannels: allowed, GroupBy: c.group, From: c.from, To: c.to, Limit: c.limit, Now: statsNow})
			if c.usageOnly {
				if err != nil {
					t.Errorf("activity, %s: %v", name, err)
				}
			} else if !errors.As(err, &param) || param.Param != c.param {
				t.Errorf("activity, %s: %v", name, err)
			}
		}
	}
	// The longest windows.
	if _, err := s.ServerActivity(t.Context(), ActivityArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "day", From: "2025-11-20", To: "2026-11-20", Limit: 367, Now: statsNow}); err != nil {
		t.Error(err)
	}
	if _, err := s.BosunUsage(t.Context(), UsageStatsArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "week", From: "2026-08-23", To: "2026-11-20", Now: statsNow}); err != nil {
		t.Error(err)
	}
	if len(activityGroups) != len(ActivityGroups) || len(usageGroups) != len(UsageGroups) {
		t.Error("a group has no name or no query")
	}
}

// seedUsage adds paid turns to seedStats.
func seedUsage(t *testing.T, s *Store) {
	t.Helper()
	seedStats(t, s)
	for i, u := range []TurnUsage{
		{At: statsNow.Add(-time.Hour), UserID: joe, GuildID: guild, ChannelID: general, Model: "m1", InputTokens: 100, OutputTokens: 10, CostMicros: 1000},
		{At: statsNow.Add(-2 * time.Hour), UserID: samID, GuildID: guild, ChannelID: thread, Model: "m1", InputTokens: 200, OutputTokens: 20, CostMicros: 2000},
		{At: statsNow.Add(-2 * time.Hour), UserID: joe, GuildID: guild, ChannelID: random, Kind: UsageResearch, Model: "m2", InputTokens: 300, OutputTokens: 30, CostMicros: 40_000},
		{At: statsNow.Add(-4 * 24 * time.Hour), UserID: joe, GuildID: guild, ChannelID: general, InputTokens: 1, OutputTokens: 1, CostMicros: 500},
		{At: statsNow.Add(-40 * 24 * time.Hour), UserID: joe, GuildID: guild, ChannelID: general, Model: "m1", CostMicros: 7},
		// The archive knows this user only from the private channel.
		{At: statsNow.Add(-3 * time.Hour), UserID: ghostID, GuildID: guild, ChannelID: general, Model: "m1", CostMicros: 3},
		// No row below may count for the open channels of the server.
		{At: statsNow.Add(-time.Hour), UserID: joe, GuildID: guild, ChannelID: hiddenID, Model: "hidden-model", CostMicros: 1 << 40},
		{At: statsNow.Add(-time.Hour), UserID: farID, GuildID: guild, Kind: UsagePeerAsk, Model: "peer-model", CostMicros: 1 << 40},
		{At: statsNow.Add(-time.Hour), UserID: joe, GuildID: other, ChannelID: general, Model: "far-model", CostMicros: 1 << 40},
	} {
		u.AttemptID, u.MessageID = fmt.Sprint(i), id(i)
		if err := s.RecordTurnUsage(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
}

func usageRows(r UsageStatsResult) string {
	var out []string
	for _, row := range r.Rows {
		out = append(out, fmt.Sprintf("%s=%d/%d", row.Bucket, row.Turns, row.CostMicros))
	}
	return strings.Join(out, " ")
}

// invariant: HOME-2681-1
func TestBosunUsageAddsUpTheAllowedChannelsInEachGroup(t *testing.T) {
	s, _, _ := setup(t)
	seedUsage(t, s)
	all := UsageTotals{Turns: 5, InputTokens: 601, OutputTokens: 61, CostMicros: 43_503, CostUSD: 0.043503}
	for name, c := range map[string]struct {
		args  UsageStatsArgs
		want  string
		turns int64
		cut   bool
	}{
		"day":     {UsageStatsArgs{GroupBy: "day"}, "2026-11-16=1/500 2026-11-20=4/43003", 5, false},
		"week":    {UsageStatsArgs{GroupBy: "week"}, "2026-11-16=5/43503", 5, false},
		"hour":    {UsageStatsArgs{GroupBy: "hour"}, "09=1/3 10=2/42000 11=1/1000 12=1/500", 5, false},
		"channel": {UsageStatsArgs{GroupBy: "channel"}, "#random=1/40000 #plans=1/2000 #general=3/1503", 5, false},
		// The name of a member of the private channel only is not shown.
		"user":              {UsageStatsArgs{GroupBy: "user"}, "joe=3/41500 sam (Samuel)=1/2000 user:" + ghostID + "=1/3", 5, false},
		"model":             {UsageStatsArgs{GroupBy: "model"}, "m2=1/40000 m1=3/3003 unknown=1/500", 5, false},
		"kind":              {UsageStatsArgs{GroupBy: "kind"}, "research=1/40000 turn=4/3503", 5, false},
		"the top user":      {UsageStatsArgs{GroupBy: "user", Limit: 1}, "joe=3/41500", 5, true},
		"the newest day":    {UsageStatsArgs{GroupBy: "day", Limit: 1}, "2026-11-20=4/43003", 5, true},
		"a longer window":   {UsageStatsArgs{GroupBy: "week", From: "2026-10-01"}, "2026-10-05=1/7 2026-11-16=5/43503", 6, false},
		"a channel name":    {UsageStatsArgs{GroupBy: "user", Channel: "#PLANS"}, "sam (Samuel)=1/2000", 1, false},
		"a channel ID":      {UsageStatsArgs{GroupBy: "channel", Channel: general}, "#plans=1/2000 #general=3/1503", 4, false},
		"me":                {UsageStatsArgs{GroupBy: "channel", User: "Me"}, "#random=1/40000 #general=2/1500", 3, false},
		"a user ID":         {UsageStatsArgs{GroupBy: "kind", User: samID}, "turn=1/2000", 1, false},
		"a user name":       {UsageStatsArgs{GroupBy: "kind", User: "@sammy"}, "turn=1/2000", 1, false},
		"a private channel": {UsageStatsArgs{GroupBy: "day", Channel: hiddenID}, "", 0, false},
		"its name":          {UsageStatsArgs{GroupBy: "day", Channel: "secret-plans"}, "", 0, false},
		// The name says nothing, also when the ID has a visible row.
		"its member":            {UsageStatsArgs{GroupBy: "day", User: "ghost"}, "", 0, false},
		"a user of another":     {UsageStatsArgs{GroupBy: "day", User: farID}, "", 0, false},
		"the name of another":   {UsageStatsArgs{GroupBy: "day", User: "far"}, "", 0, false},
		"a wildcard":            {UsageStatsArgs{GroupBy: "day", User: "_"}, "", 0, false},
		"no channel":            {UsageStatsArgs{GroupBy: "day", AllowedChannels: []string{}}, "", 0, false},
		"an empty channel":      {UsageStatsArgs{GroupBy: "kind", AllowedChannels: []string{""}}, "", 0, false},
		"empty beside a normal": {UsageStatsArgs{GroupBy: "kind", AllowedChannels: []string{"", random}}, "research=1/40000", 1, false},
	} {
		c.args.Server, c.args.Now, c.args.AuthorID, c.args.AuthorName = guild, statsNow, joe, "joe"
		if c.args.AllowedChannels == nil {
			c.args.AllowedChannels = openChannels
		}
		got, err := s.BosunUsage(t.Context(), c.args)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if usageRows(got) != c.want || got.Totals.Turns != c.turns || got.Truncated != c.cut || got.Rows == nil || got.RetentionDays != 90 || got.Note != usageNote {
			t.Errorf("%s: rows %q, %+v; want %q, %d turns, cut %t", name, usageRows(got), got, c.want, c.turns, c.cut)
		}
		if c.turns == 5 && got.Totals != all {
			t.Errorf("%s: totals %+v, want %+v", name, got.Totals, all)
		}
		text, _ := json.Marshal(got)
		for _, private := range []string{"secret-plans", `"ghost`, hiddenID, "hidden-model", "peer-model", "far-model", farID, `"far`} {
			if strings.Contains(string(text), private) {
				t.Errorf("%s: the answer has %q: %s", name, private, text)
			}
		}
		// The own spend covers the open channels only, whatever the filter is.
		if len(c.args.AllowedChannels) == 3 && got.Author24h != (AuthorSpend{Turns: 2, CostMicros: 41_000, CostUSD: 0.041}) {
			t.Errorf("%s: author_24h %+v", name, got.Author24h)
		}
	}

	// In the private channel, its own rows count too.
	got, err := s.BosunUsage(t.Context(), UsageStatsArgs{Server: guild, AllowedChannels: []string{hiddenID, general}, GroupBy: "channel", AuthorID: joe, Now: statsNow})
	if err != nil || usageRows(got) != fmt.Sprintf("#secret-plans=1/%d #general=3/1503", int64(1<<40)) || got.Rows[0].ChannelID != hiddenID {
		t.Errorf("the private channel: %q, %v", usageRows(got), err)
	}
	// The member who asks has a name before the archive knows one.
	got, err = s.BosunUsage(t.Context(), UsageStatsArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "user", User: "Casper", AuthorID: ghostID, AuthorName: "casper", Now: statsNow})
	if err != nil || usageRows(got) != "casper=1/3" || got.Author24h.Turns != 1 {
		t.Errorf("the member who asks: %q, %+v, %v", usageRows(got), got.Author24h, err)
	}
	// A nil list is no list of each channel.
	got, err = s.BosunUsage(t.Context(), UsageStatsArgs{Server: guild, GroupBy: "day", AuthorID: joe, Now: statsNow})
	if err != nil || len(got.Rows) != 0 || got.Totals.Turns != 0 || got.Author24h.Turns != 0 {
		t.Errorf("without a list: %+v, %v", got, err)
	}
}

// A channel filter works for a channel that the archive has no message of,
// both by ID and via bridge-resolved Places IDs (still bounded by AllowedChannels).
func TestUsageOfAChannelWithoutAMessage(t *testing.T) {
	s, _, _ := setup(t)
	for i, u := range []TurnUsage{
		{AttemptID: "a", At: statsNow.Add(-time.Hour), UserID: joe, GuildID: guild, ChannelID: general, MessageID: id(1), CostMicros: 5},
		{AttemptID: "h", At: statsNow.Add(-time.Hour), UserID: joe, GuildID: guild, ChannelID: hiddenID, MessageID: id(2), CostMicros: 99},
	} {
		_ = i
		if err := s.RecordTurnUsage(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	for channel, want := range map[string]string{general: "turn=1/5", random: "", hiddenID: ""} {
		got, err := s.BosunUsage(t.Context(), UsageStatsArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "kind", Channel: channel, Now: statsNow})
		if err != nil || usageRows(got) != want {
			t.Errorf("%s: %q, %v", channel, usageRows(got), err)
		}
	}
	// A #name resolved via ExtraChannels matches allowed channels, never private ones.
	got, err := s.BosunUsage(t.Context(), UsageStatsArgs{
		Server: guild, AllowedChannels: openChannels, GroupBy: "kind",
		Channel: "#general", ExtraChannels: []string{general, hiddenID}, Now: statsNow,
	})
	if err != nil || usageRows(got) != "turn=1/5" {
		t.Errorf("extra allowed+hidden: %q, %v", usageRows(got), err)
	}
	got, err = s.BosunUsage(t.Context(), UsageStatsArgs{
		Server: guild, AllowedChannels: openChannels, GroupBy: "kind",
		Channel: "#secret", ExtraChannels: []string{hiddenID}, Now: statsNow,
	})
	if err != nil || usageRows(got) != "" {
		t.Errorf("extra hidden only: %q, %v", usageRows(got), err)
	}
}

// author_24h counts (now-24h, now] only, excluding exact start and future rows.
func TestAuthor24hTimeBounds(t *testing.T) {
	s, _, _ := setup(t)
	for _, u := range []TurnUsage{
		{AttemptID: "at-start", At: statsNow.Add(-24 * time.Hour), UserID: joe, GuildID: guild, ChannelID: general, MessageID: id(1), CostMicros: 10},
		{AttemptID: "inside", At: statsNow.Add(-time.Hour), UserID: joe, GuildID: guild, ChannelID: general, MessageID: id(2), CostMicros: 20},
		{AttemptID: "at-now", At: statsNow, UserID: joe, GuildID: guild, ChannelID: general, MessageID: id(3), CostMicros: 30},
		{AttemptID: "future", At: statsNow.Add(time.Minute), UserID: joe, GuildID: guild, ChannelID: general, MessageID: id(4), CostMicros: 400},
	} {
		if err := s.RecordTurnUsage(t.Context(), u); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.BosunUsage(t.Context(), UsageStatsArgs{Server: guild, AllowedChannels: openChannels, GroupBy: "day", AuthorID: joe, Now: statsNow})
	if err != nil {
		t.Fatal(err)
	}
	want := AuthorSpend{Turns: 2, CostMicros: 50, CostUSD: 0.00005}
	if got.Author24h != want {
		t.Errorf("author_24h = %+v, want %+v", got.Author24h, want)
	}
}
