package discord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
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

// Only a channel that each member can read is open. What the bridge does not
// know is closed.
// invariant: HOME-2580-2
func TestPlacesOpenChannels(t *testing.T) {
	const view, history, connect = 1 << 10, 1 << 16, 1 << 20
	everyone := func(bits int) string {
		return `{"id":"g","name":"@everyone","permissions":"` + strconv.Itoa(bits) + `"}`
	}
	overwrite := func(id string, allow, deny int) string {
		return `{"id":"` + id + `","type":0,"allow":"` + strconv.Itoa(allow) + `","deny":"` + strconv.Itoa(deny) + `"}`
	}
	for _, tc := range []struct {
		name    string
		role    string
		channel string // The JSON after the ID of channel c.
		open    bool
	}{
		{"open", everyone(view | history), `"type":0,"permission_overwrites":[]`, true},
		{"private", everyone(view | history), `"type":0,"permission_overwrites":[` + overwrite("g", 0, view) + `]`, false},
		{"no history", everyone(view | history), `"type":0,"permission_overwrites":[` + overwrite("g", 0, history) + `]`, false},
		{"open in a closed server", everyone(0), `"type":0,"permission_overwrites":[` + overwrite("g", view|history, 0) + `]`, true},
		{"open for one role", everyone(0), `"type":0,"permission_overwrites":[` + overwrite("r", view|history, 0) + `]`, false},
		{"closed for one role", everyone(view | history), `"type":0,"permission_overwrites":[` + overwrite("r", 0, view) + `]`, false},
		{"without history for one member", everyone(view | history), `"type":0,"permission_overwrites":[` + overwrite("u", 0, history) + `]`, false},
		{"one role may not write", everyone(view | history), `"type":0,"permission_overwrites":[` + overwrite("r", 0, 1<<11) + `]`, true},
		{"closed server", everyone(0), `"type":0,"permission_overwrites":[]`, false},
		{"voice", everyone(view | history | connect), `"type":2,"permission_overwrites":[]`, true},
		{"voice without connect", everyone(view | history), `"type":2,"permission_overwrites":[]`, false},
		{"stage without connect", everyone(view | history), `"type":13,"permission_overwrites":[]`, false},
		{"age-restricted", everyone(view | history), `"type":0,"nsfw":true,"permission_overwrites":[]`, false},
		{"no overwrites sent", everyone(view | history), `"type":0`, false},
		{"bad role", `{"id":"g","permissions":"x"}`, `"type":0,"permission_overwrites":[` + overwrite("g", view|history, 0) + `]`, false},
		{"bad overwrite", everyone(view | history), `"type":0,"permission_overwrites":[{"id":"g","allow":"0","deny":"x"}]`, false},
		{"bad allow", everyone(view | history), `"type":0,"permission_overwrites":[{"id":"g","allow":"","deny":"0"}]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Places{}
			p.Apply("READY", nil)
			p.Apply("GUILD_CREATE", json.RawMessage(`{"id":"g","name":"lab",
				"roles":[{"id":"r","name":"mod","permissions":"8"},`+tc.role+`,{"id":"s","name":"all","permissions":"1115136"}],
				"channels":[{"id":"c",`+tc.channel+`}],
				"threads":[{"id":"t","type":11,"parent_id":"c"},{"id":"p","type":12,"parent_id":"c"},
					{"id":"o","type":11,"parent_id":"gone"},{"id":"x","type":11,"parent_id":"x"},{"id":"n","type":10,"parent_id":"c"}]}`))
			want := []string{}
			if tc.open {
				want = []string{"c", "t", "n"}
			}
			if got := p.Snapshot().Guilds["g"].Open; !slices.Equal(got, want) || got == nil {
				t.Errorf("open = %v, want %v", got, want)
			}
		})
	}
}

// Each event that changes who can read a channel changes the list.
func TestPlacesOpenChannelsFollowEvents(t *testing.T) {
	const reads = "66560" // View and history.
	p := &Places{}
	check := func(step string, want ...string) {
		t.Helper()
		if got := p.Snapshot().Guilds["g"].Open; !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("%s: open = %#v, want %#v", step, got, want)
		}
	}
	apply := func(event, data string) { p.Apply(event, json.RawMessage(data)) }
	create := `{"id":"g","name":"lab","roles":[{"id":"g","permissions":"` + reads + `"}],"channels":[
		{"id":"5","type":4},{"id":"8","type":0,"permission_overwrites":[]},{"id":"10","name":"ops","type":0,"parent_id":"5","permission_overwrites":[]}],
		"threads":[{"id":"30","type":11,"parent_id":"8"}]}`
	apply("READY", `{}`)
	p.Learn("g", User{ID: "u", Username: "ann"})
	check("before the server is known")
	apply("GUILD_CREATE", create)
	check("start", "10", "8", "30")
	p.AddThreads("g", []Channel{{ID: "31", Name: "old", Type: 11, ParentID: "10"}, {ID: "32", Type: 12, ParentID: "10"}, {ID: "33", Type: 11, ParentID: "9"}})
	check("archived threads", "10", "8", "31", "30")
	apply("GUILD_CREATE", create)
	check("a new connection keeps them", "10", "8", "31", "30")
	apply("CHANNEL_UPDATE", `{"id":"10","guild_id":"g","name":"ops","type":0,"parent_id":"5","permission_overwrites":[{"id":"g","allow":"0","deny":"1024"}]}`)
	check("a channel closes", "8", "30")
	apply("GUILD_ROLE_UPDATE", `{"guild_id":"g","role":{"id":"r","permissions":"0"}}`)
	check("another role", "8", "30")
	apply("GUILD_ROLE_UPDATE", `{"guild_id":"g","role":{"id":"g","permissions":"0"}}`)
	check("@everyone may read nothing", []string{}...)
	apply("GUILD_UPDATE", `{"id":"g","name":"lab","roles":[{"id":"g","permissions":"`+reads+`"}]}`)
	check("@everyone may read again", "8", "30")
	apply("CHANNEL_DELETE", `{"id":"8","guild_id":"g","type":0}`)
	check("a deleted channel closes its threads", []string{}...)
	apply("GUILD_UPDATE", `{"id":"g","name":"lab"}`)
	check("without the role")

	// A new connection has no channel 8 and 10, so their threads go too.
	apply("GUILD_CREATE", `{"id":"g","name":"lab","channels":[{"id":"5","type":4},{"id":"9","name":"new","type":0}]}`)
	if got := p.Snapshot().Guilds["g"].Channels; len(got) != 1 || got["9"] != "new" {
		t.Errorf("channels = %v", got)
	}
	// Another server than the bridge's gets nothing.
	p.Keep = func(string) bool { return false }
	p.AddThreads("h", []Channel{{ID: "40", Name: "old", Type: 11}})
	if _, ok := p.Snapshot().Guilds["h"]; ok {
		t.Error("threads of a server that is not allowed")
	}
}

// The bridge knows the open channels only while a gateway session sends each
// change.
// invariant: HOME-2580-2
func TestPlacesOpenChannelsNeedASession(t *testing.T) {
	const create = `{"id":"g","name":"lab","roles":[{"id":"g","permissions":"66560"}],"channels":[{"id":"8","type":0,"permission_overwrites":[]}]}`
	const update = `{"id":"g","name":"lab","roles":[{"id":"g","permissions":"66560"}]}`
	const role = `{"guild_id":"g","role":{"id":"g","name":"@everyone","permissions":"66560"}}`
	p := &Places{}
	for i, step := range []struct {
		event, data string
		known       bool
	}{
		{"GUILD_CREATE", create, false},
		{"READY", `{}`, false}, // It sends the servers next.
		{"GUILD_CREATE", create, true},
		{"", "", false}, // The connection ends.
		{"RESUMED", `{}`, true},
		{"GUILD_DELETE", `{"id":"g","unavailable":true}`, false},
		{"GUILD_CREATE", create, true},
		{"", "", false},
		{"READY", `{}`, false},
		// Only GUILD_CREATE has the channels, so no other event is enough.
		{"GUILD_UPDATE", update, false},
		{"GUILD_ROLE_UPDATE", role, false},
		{"CHANNEL_UPDATE", `{"id":"8","guild_id":"g","type":0,"permission_overwrites":[]}`, false},
		{"GUILD_CREATE", create, true},
		{"GUILD_UPDATE", update, true},
		{"GUILD_DELETE", `{"id":"g","unavailable":true}`, false},
		{"GUILD_UPDATE", update, false},
		{"GUILD_ROLE_UPDATE", role, false},
	} {
		if step.event == "" {
			p.disconnected()
		}
		p.Apply(step.event, json.RawMessage(step.data))
		if got := p.Snapshot().Guilds["g"].Open; (got != nil) != step.known || step.known && !slices.Equal(got, []string{"8"}) {
			t.Errorf("step %d %s: open = %#v, want known %t", i, step.event, got, step.known)
		}
	}
	if got := p.Lookup("g", "8").Server.Name; got != "lab" {
		t.Errorf("the server's name is %q, want lab", got)
	}
}

// Many archived threads do not keep a new channel out.
func TestPlacesHoldEachChannel(t *testing.T) {
	p := &Places{}
	var threads []Channel
	for i := range maxPlaceChannels + 1 {
		threads = append(threads, Channel{ID: "t" + strconv.Itoa(i), Name: "old", Type: 11})
	}
	p.AddThreads("g", threads)
	p.Apply("CHANNEL_CREATE", json.RawMessage(`{"id":"c","guild_id":"g","name":"news","type":0}`))
	if got := p.Snapshot().Guilds["g"].Channels; len(got) != maxPlaceChannels+1 || got["c"] != "news" {
		t.Errorf("%d channels and threads, the new channel is %q", len(got), got["c"])
	}
}

// Discord sends no THREAD_DELETE for the threads of a deleted channel, so they go
// with the channel. The channels of a deleted category stay.
// invariant: HOME-2798-2
func TestADeletedChannelTakesItsThreads(t *testing.T) {
	for name, remove := range map[string]func(p *Places, id string){
		"event": func(p *Places, id string) {
			p.Apply("CHANNEL_DELETE", json.RawMessage(`{"id":"`+id+`","guild_id":"g"}`))
		},
		"REST": func(p *Places, id string) { p.markChannelDeleted("g", id) },
	} {
		t.Run(name, func(t *testing.T) {
			p := &Places{}
			check := func(step string, want map[string]channelState) {
				t.Helper()
				for id, state := range want {
					if got := p.channelStateOf("g", id); got != state {
						t.Errorf("%s: channel %s has state %d, want %d", step, id, got, state)
					}
				}
			}
			p.Apply("READY", json.RawMessage(`{}`))
			p.Apply("GUILD_CREATE", json.RawMessage(`{"id":"g","name":"lab","roles":[{"id":"g","permissions":"66560"}],"channels":[
				{"id":"5","type":4,"permission_overwrites":[]},
				{"id":"8","type":0,"parent_id":"5","permission_overwrites":[]},
				{"id":"9","type":0,"parent_id":"5","permission_overwrites":[]}],
				"threads":[{"id":"30","type":11,"parent_id":"8"},{"id":"31","type":12,"parent_id":"8"},{"id":"32","type":11,"parent_id":"9"}]}`))
			remove(p, "8")
			check("channel", map[string]channelState{
				"8": channelStateDeleted, "30": channelStateDeleted, "31": channelStateDeleted,
				"9": channelStateOpen, "32": channelStateOpen, "33": channelStateUncached,
			})
			if _, _, known := p.channelIn("g", "30"); known {
				t.Error("the thread is still cached")
			}

			// A list of archived threads that comes late does not bring one back.
			p.AddThreads("g", []Channel{{ID: "30", Type: 11, ParentID: "8"}, {ID: "33", Type: 11, ParentID: "8"}})
			check("late threads", map[string]channelState{"30": channelStateDeleted, "33": channelStateDeleted})

			remove(p, "5")
			check("category", map[string]channelState{"5": channelStateDeleted, "9": channelStateOpen, "32": channelStateOpen})

			p.Apply("CHANNEL_CREATE", json.RawMessage(`{"id":"8","guild_id":"g","type":0,"permission_overwrites":[]}`))
			p.Apply("THREAD_CREATE", json.RawMessage(`{"id":"30","guild_id":"g","type":11,"parent_id":"8"}`))
			check("created again", map[string]channelState{"8": channelStateOpen, "30": channelStateOpen, "31": channelStateDeleted})
		})
	}
}
