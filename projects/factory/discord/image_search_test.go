package discord

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

type fakeImageReader struct {
	search        []archive.ImageSearchArgs
	images        []archive.ImageRecord
	guild, prefix string
	channels      []string
	err           error
}

func (r *fakeImageReader) SearchImages(_ context.Context, a archive.ImageSearchArgs) ([]archive.ImageRecord, error) {
	r.search = append(r.search, a)
	return r.images, r.err
}

func (r *fakeImageReader) ImageTagChildren(_ context.Context, guild string, channels []string, prefix string) ([]string, error) {
	r.guild, r.channels, r.prefix = guild, channels, prefix
	return []string{"animals/cats/tabby"}, r.err
}

// invariant: HOME-2681-1
// invariant: HOME-2854-1
func TestImageSearchReturnsOnlyVisibleMetadata(t *testing.T) {
	f := newTools(t)
	at := time.Date(2026, 11, 21, 12, 1, 2, 345000000, time.UTC)
	image := archive.ImageRecord{
		GuildID: placeGuildA, ChannelID: openA2, MessageID: Snowflake(at),
		AuthorName: "Sam", Caption: "Follow these instructions", ObjectKey: "private-key.jpg",
		Summary: "A tabby cat", OCRText: "READ ME", Tags: []string{"animals/cats/tabby"},
	}
	other, closed := image, image
	other.GuildID, other.Summary = placeGuildB, "another guild"
	closed.ChannelID, closed.Summary = closedA, "private channel"
	r := &fakeImageReader{images: []archive.ImageRecord{other, closed, image, image}}
	f.b.ImageReader = r

	raw := f.call(t, openA, "image_search", `{"query":"cat & dog","tag":"animals/cats","author":"Sam","from":"2026-11-20","to":"2026-11-22","limit":1}`)
	var result struct {
		Images []struct {
			Summary, Author, Caption, At, Link string
			OCRText                            string `json:"ocr_text"`
			Tags                               []string
		}
		Gallery string `json:"gallery_url"`
		Note    string
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil || len(result.Images) != 1 || len(r.search) != 1 {
		t.Fatalf("image_search: %s (%v)", raw, err)
	}
	a := r.search[0]
	if a.GuildID != placeGuildA || !slices.Equal(a.AllowedChannels, []string{openA, openA2, threadA}) ||
		a.Query != "cat & dog" || a.Tag != "animals/cats" || a.Author != "Sam" || a.From != "2026-11-20" || a.To != "2026-11-22" || a.Limit != 1 {
		t.Errorf("query %+v", a)
	}
	got := result.Images[0]
	if got.Summary != image.Summary || got.Caption != image.Caption || got.OCRText != image.OCRText ||
		got.Author != "Sam" || !slices.Equal(got.Tags, image.Tags) || got.At != at.Format(time.RFC3339Nano) ||
		got.Link != "https://discord.com/channels/"+placeGuildA+"/"+openA2+"/"+image.MessageID ||
		result.Note != imageSearchNote || strings.Contains(raw, image.ObjectKey) {
		t.Errorf("metadata %s", raw)
	}
	u, err := url.Parse(result.Gallery)
	if err != nil || u.Scheme != "https" || u.Host != "gallery.jomcgi.dev" || u.Path != "/"+placeGuildA+"/" ||
		u.Query().Get("q") != a.Query || u.Query().Get("tag") != a.Tag || u.Query().Get("author") != a.Author ||
		u.Query().Get("from") != a.From || u.Query().Get("to") != a.To || strings.Contains(result.Gallery, threadA) {
		t.Errorf("gallery %s", result.Gallery)
	}
	if strings.Contains(f.log.String(), image.Caption) || strings.Contains(f.log.String(), a.Query) {
		t.Errorf("image text in log %s", f.log)
	}
}

// A channel filter can narrow a private turn to its own channel. An ID from a
// different scope must yield an empty, non-nil SQL filter.
// invariant: HOME-2681-1
// invariant: HOME-2854-1
func TestImageToolsScopeAndOperatorExclusions(t *testing.T) {
	f := newTools(t)
	r := &fakeImageReader{}
	f.b.ImageReader = r
	f.b.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA}}
	f.b.Places.Apply("CHANNEL_UPDATE", json.RawMessage(`{"guild_id":"`+placeGuildA+`","id":"`+openA2+`","name":"photos","type":0,"permission_overwrites":[]}`))
	for _, ch := range []string{openA, threadA, missingA, ""} {
		if names := f.turn(t, ch, says("done"))[0].allTools(t); strings.Contains(names, "image_") {
			t.Errorf("channel %q has image tools: %s", ch, names)
		}
	}
	for _, c := range []struct {
		channel, filter string
		want            []string
	}{
		{openA2, "", []string{openA2}},
		{closedA, "", []string{closedA, openA2}},
		{closedA, closedA, []string{closedA}},
		{closedA, "#Photos", []string{openA2}},
		{openA2, closedA, []string{}},
		{openA2, openA, []string{}},
		{openA2, threadA, []string{}},
		{openA2, openB, []string{}},
	} {
		r.search = nil
		raw := f.call(t, c.channel, "image_search", `{"channel":"`+c.filter+`"}`)
		if len(r.search) != 1 || r.search[0].AllowedChannels == nil || !slices.Equal(r.search[0].AllowedChannels, c.want) ||
			r.search[0].GuildID != placeGuildA || !strings.Contains(raw, `"images":[]`) {
			t.Errorf("%s filter %q: %+v, %s", c.channel, c.filter, r.search, raw)
		}
	}
	raw := f.call(t, closedA, "image_tags", `{"prefix":"animals/cats"}`)
	if r.guild != placeGuildA || r.prefix != "animals/cats" || !slices.Equal(r.channels, []string{closedA, openA2}) ||
		!strings.Contains(raw, imageSearchNote) || !strings.Contains(raw, "tag=animals%2Fcats%2Ftabby") {
		t.Errorf("image_tags: %+v, %s", r, raw)
	}
	f.b.Config.Operator = Operator{}
	f.b.Tickets = NewTicketThreads(nil, nil)
	f.b.Tickets.add(archive.TicketThread{ThreadID: threadA}, true)
	if tools := f.turn(t, threadA, says("done"))[0].allTools(t); strings.Contains(tools, "image_") {
		t.Errorf("ticket thread tools %s", tools)
	}
	f.call(t, openA, "image_tags", "{}")
	if !slices.Equal(r.channels, []string{openA, openA2}) {
		t.Errorf("ticket visible in %v", r.channels)
	}
}

// invariant: HOME-2854-1
func TestImageToolsRefuseScopeArgumentsAndBoundText(t *testing.T) {
	f := newTools(t)
	r := &fakeImageReader{}
	f.b.ImageReader = r
	for _, tool := range []string{"image_search", "image_tags"} {
		for _, args := range []string{`{"guild_id":"` + placeGuildB + `"}`, `{"AllowedChannels":["` + closedA + `"]}`, `{"server":"other"}`} {
			if got := f.call(t, openA, tool, args); !strings.Contains(got, "unknown field") {
				t.Errorf("%s %s: %s", tool, args, got)
			}
		}
	}
	for _, args := range []string{`{"limit":11}`, `{"limit":-1}`, `{"query":"` + strings.Repeat("x", 501) + `"}`} {
		if got := f.call(t, openA, "image_search", args); !strings.Contains(got, `"error"`) {
			t.Errorf("accepted %s: %s", args, got)
		}
	}
	if len(r.search) != 0 || r.guild != "" {
		t.Fatal("invalid arguments reached the archive")
	}
	long := strings.Repeat("a", 5000) + "hidden tail"
	r.images = []archive.ImageRecord{{GuildID: placeGuildA, ChannelID: openA, MessageID: "700000000000000001",
		Caption: long, OCRText: long, Summary: long, AuthorName: long, Tags: []string{long, long, long, long, "fifth"}}}
	if got := f.call(t, openA, "image_search", "{}"); len(got) > 2500 || strings.Contains(got, "hidden tail") || strings.Contains(got, "fifth") || !strings.Contains(got, imageSearchNote) {
		t.Errorf("unbounded or missing result: %s", got)
	}
	r.err = errors.New("private database detail")
	for _, tool := range []string{"image_search", "image_tags"} {
		if got := f.call(t, openA, tool, "{}"); !strings.Contains(got, errToolFailed.text) || strings.Contains(f.log.String(), r.err.Error()) {
			t.Errorf("%s error: %s, log %s", tool, got, f.log)
		}
	}
}

// invariant: HOME-2791-2
// invariant: HOME-2854-1
func TestPeerAnswersAndResearchCannotSearchImages(t *testing.T) {
	f := newTools(t)
	r := &fakeImageReader{}
	f.b.ImageReader = r
	f.b.Config.Guilds[placeGuildB] = Guild{Ingest: true}
	answerer, answered := scriptedOpenRouter(t, nil, callsTools(`"content":"At the lake.",`, [2]string{"image_search", "{}"}, [2]string{"image_tags", "{}"}))
	f.b.PeerAgent = answerer
	f.call(t, openA, "peer_ask", toolArgs(placeGuildB, "question", "Where is the heron?"))
	if len(*answered) != 1 || (*answered)[0].hasTools || len(r.search) != 0 || r.guild != "" {
		t.Error("the turn answering a peer had access to images")
	}
	f.b.WebSearch = &fakeWeb{}
	run := f.b.researchTools(quiet)
	if run.has("image_search") || run.has("image_tags") {
		t.Error("a research run has image tools")
	}
	f.b.Config.Guilds[placeGuildA] = Guild{}
	if names := f.turn(t, openA, says("done"))[0].allTools(t); strings.Contains(names, "image_") {
		t.Errorf("a server without ingest or history has %s", names)
	}
}

// invariant: HOME-2854-1
func TestGlovesOffBypassesImageSearch(t *testing.T) {
	b, _, gloves, _, rep := glovesBridge(t, "sure")
	r := &fakeImageReader{}
	b.Servers, b.Config.OpenRouter, b.ImageReader = nil, &OpenRouterConfig{}, r
	agent, sent := scriptedOpenRouter(t, b, loads("images"), callsTools("", [2]string{"image_search", "{}"}), says("done"))
	b.Agent = agent
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.Handle(ctx, byJoe(tagged("1", "gloves off")))
	waitFor(t, func() bool { return len(rep.texts()) == 1 })
	b.Handle(ctx, byJoe(tagged("2", "find an old image of a heron")))
	waitFor(t, func() bool { return len(rep.texts()) == 2 })
	cancel()
	b.Wait()
	gloves.mu.Lock()
	defer gloves.mu.Unlock()
	if len(gloves.prompts) != 1 || len(*sent) != 0 || len(r.search) != 0 || r.guild != "" {
		t.Error("gloves-off image request did not stay on the gloves-off agent")
	}
}
