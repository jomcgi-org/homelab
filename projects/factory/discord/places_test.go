package discord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Guild and channel events keep the cache current; an outage keeps it.
func TestPlacesFollowGuildAndChannelEvents(t *testing.T) {
	p := &Places{}
	apply := func(event, data string) { p.Apply(event, json.RawMessage(data)) }
	apply("GUILD_CREATE", `{"id":"g","name":"lab","description":"old","member_count":4,"channels":[{"id":"c","name":"general","type":0}]}`)
	apply("GUILD_UPDATE", `{"id":"g","name":"homelab","description":null}`)
	apply("THREAD_CREATE", `{"id":"t","guild_id":"g","name":"plan","type":11,"parent_id":"c"}`)
	apply("CHANNEL_UPDATE", `{"id":"c","guild_id":"g","name":"lobby","type":0}`)
	apply("CHANNEL_CREATE", `{"id":"x","guild_id":"other","name":"ignored","type":0}`)
	want := Place{Server: Server{Name: "homelab", MemberCount: 4}, Channel: ChannelPlace{Name: "plan", Parent: "lobby"}}
	if got := p.Lookup("g", "t"); got != want {
		t.Errorf("thread place = %+v, want %+v", got, want)
	}
	apply("THREAD_DELETE", `{"id":"t","guild_id":"g","type":11,"parent_id":"c"}`)
	if got := p.Lookup("g", "t").Channel; got != (ChannelPlace{}) {
		t.Errorf("deleted thread = %+v", got)
	}
	apply("GUILD_DELETE", `{"id":"g","unavailable":true}`)
	if p.Lookup("g", "c").Server.Name != "homelab" {
		t.Error("an outage dropped the server")
	}
	apply("GUILD_DELETE", `{"id":"g"}`)
	if got := p.Lookup("g", "c"); got != (Place{}) {
		t.Errorf("a removed server is still cached: %+v", got)
	}
}

func TestPlacesSnapshotAndServeNames(t *testing.T) {
	p := &Places{}
	p.Apply("GUILD_CREATE", json.RawMessage(`{
		"id":"g1",
		"name":"Homelab",
		"channels":[{"id":"c1","name":"general","type":0}],
		"threads":[{"id":"t1","name":"deploy-notes","type":11,"parent_id":"c1"}],
		"roles":[{"id":"r1","name":"secret-role"}]
	}`))
	w := httptest.NewRecorder()
	p.ServeNames(w, httptest.NewRequest(http.MethodGet, "/places", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var snap PlacesSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	g := snap.Guilds["g1"]
	if g.Name != "Homelab" {
		t.Fatalf("guild name = %q, want Homelab", g.Name)
	}
	if g.Channels["c1"] != "general" || g.Channels["t1"] != "general / deploy-notes" {
		t.Fatalf("channels = %#v", g.Channels)
	}
}
