package discord

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func buttonRevision(rev string) string {
	b, _ := hex.DecodeString(rev)
	return base64.RawURLEncoding.EncodeToString(b)
}

func TestEscalationDelivery(t *testing.T) {
	rev := strings.Repeat("a", 64)
	posts, edits := 0, 0
	history := []map[string]any{}
	handoff := int64(1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/decide", "/interactions/1/test/callback":
			w.WriteHeader(http.StatusNoContent)
		case "/status":
			json.NewEncoder(w).Encode(map[string]any{"needsYou": []escalation{{Key: "HOME-1", HandoffID: handoff, ChoiceRevision: rev, Choices: []string{"Recommended plan", strings.Repeat("😀", 5000)}}, {Key: "HOME-2", Choices: []string{"Manual"}}}})
		case "/users/@me/channels":
			var dm map[string]string
			json.NewDecoder(r.Body).Decode(&dm)
			if dm["recipient_id"] != "123" {
				t.Error("wrong DM recipient")
			}
			w.Write([]byte(`{"id":"999"}`))
		case "/users/@me":
			w.Write([]byte(`{"id":"456"}`))
		case "/channels/999/messages", "/channels/999/messages/777":
			if r.Method == "GET" {
				json.NewEncoder(w).Encode(history)
				return
			}

			var reply Reply
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
				t.Error(err)
				return
			}
			if r.Method == "PATCH" && len(reply.Components) == 5 {
				edits++
				history[0]["components"] = reply.Components
				return
			}
			if len(reply.Components) != 4 {
				t.Error("missing choice row")
				return
			}
			if r.Method == "PATCH" && r.URL.Path == "/channels/999/messages/777" {
				edits++
				history[0]["components"] = reply.Components
			} else {
				posts++
				history = append(history, map[string]any{"id": "777", "author": User{ID: "456"}, "components": reply.Components})
			}
			excerpt := reply.Components[1].Content
			if len(excerpt) > 2000 || !strings.Contains(excerpt, "/issue/HOME-1") {
				t.Error("missing bounded linked excerpt")
			}
			buttons := reply.Components[2].Components
			if len(buttons) != 2 || buttons[1].Disabled || buttons[0].Disabled || buttons[0].Label != "Recommended plan" || buttons[0].Style != 1 || buttons[1].Label != "Choice 2" || buttons[1].CustomID != "pick:HOME-1:"+strconv.FormatInt(handoff, 10)+":"+buttonRevision(rev)+":2" {
				t.Error("wrong buttons")
			}
			w.Write([]byte(`{"id":"777"}`))
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer api.Close()
	d := Decisions{Base: api.URL, Operator: "123", REST: &REST{Base: api.URL, Token: func() (string, error) { return "bot", nil }}}
	seen := map[string]string{}
	for range 2 {
		if err := d.poll(t.Context(), seen); err != nil {
			t.Fatal(err)
		}
	}
	rev = strings.Repeat("b", 64)
	if err := d.poll(t.Context(), seen); err != nil {
		t.Fatal(err)
	}
	rev = strings.Repeat("c", 64)
	if err := d.poll(t.Context(), map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if err := d.poll(t.Context(), map[string]string{}); err != nil {
		t.Fatal(err)
	}
	// A stale tap disabled the DM before the issue returned to these choices.
	history[0]["components"].([]ReplyComponent)[2].Components[1].Disabled = true
	if err := d.poll(t.Context(), map[string]string{}); err != nil {
		t.Fatal(err)
	}
	// Accept a decision, then poll the same snapshot with the delivery cache cleared.
	tap := interaction{ID: "1", Token: "test", Channel: "999", User: User{ID: "123"}}
	tap.Message.ID = "777"
	tap.Message.Components = history[0]["components"].([]ReplyComponent)
	tap.Data.CustomID = tap.Message.Components[2].Components[0].CustomID
	d.Token = d.REST.Token
	if err := d.handle(t.Context(), tap); err != nil {
		t.Fatal(err)
	}
	editsAfterDecision := edits
	clear(seen)
	if err := d.poll(t.Context(), seen); err != nil {
		t.Fatal(err)
	}
	if edits != editsAfterDecision {
		t.Fatal("stale poll edited the recorded message")
	}
	components := history[0]["components"].([]ReplyComponent)
	if len(components) != 5 || components[4].Content != "Recorded choice 1." ||
		!components[2].Components[0].Disabled || !components[2].Components[1].Disabled {
		t.Fatal("stale status replaced the recorded decision")
	}
	handoff++
	if err := d.poll(t.Context(), seen); err != nil {
		t.Fatal(err)
	}
	if edits != 4 {
		t.Fatalf("got %d edits", edits)
	}
	if posts != 2 {
		t.Fatalf("got %d DMs", posts)
	}
}

func TestEscalationInteraction(t *testing.T) {
	for _, tc := range []struct {
		name, user string
		status     int
	}{{"other", "other", 0}, {"operator", "joe", 204}, {"already decided", "joe", 409}, {"deleted", "joe", 404}, {"retry", "joe", 502}} {
		t.Run(tc.name, func(t *testing.T) {
			rev := strings.Repeat("b", 64)
			writes, edits, callbacks := 0, 0, 0
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/interactions/1/test/callback":
					callbacks++
					var response struct {
						Type int
						Data struct {
							Flags   int
							Content string
						}
					}
					json.NewDecoder(r.Body).Decode(&response)
					if tc.status == 0 && (response.Type != 4 || response.Data.Content == "" || response.Data.Flags != 64) {
						t.Error("missing private refusal")
					}
					w.WriteHeader(204)
				case "/webhooks/app/test":
					var msg struct {
						Flags   int
						Content string
					}
					json.NewDecoder(r.Body).Decode(&msg)
					if tc.status != 502 || msg.Flags != 64 || msg.Content == "" {
						t.Error("missing private retry message")
					}
					callbacks++
				case "/decide":
					writes++
					var pick struct {
						Key       string
						Choice    int
						HandoffID int64
					}
					json.NewDecoder(r.Body).Decode(&pick)
					if r.Method != "POST" || pick.Key != "HOME-1" || pick.HandoffID != 7 || pick.Choice != 2 || r.Header.Get("If-Match") != strconv.Quote(rev) || r.Header.Get("Authorization") != "Bearer decide" {
						t.Error("wrong decision")
					}
					if tc.status == 0 {
						t.Error("unauthorized write")
						return
					}
					w.WriteHeader(tc.status)
				case "/channels/2/messages/3":
					edits++
					var reply Reply
					json.NewDecoder(r.Body).Decode(&reply)
					if r.Method != "PATCH" || len(reply.Components) != 2 || len(reply.Components[0].Components) != 2 {
						t.Error("invalid edit")
						return
					}
					for _, button := range reply.Components[0].Components {
						if !button.Disabled {
							t.Error("button still active")
						}
					}
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer api.Close()
			d := Decisions{Base: api.URL, Operator: "joe", REST: &REST{Base: api.URL, Token: func() (string, error) { return "bot", nil }}, Token: func() (string, error) { return "decide", nil }}
			tap := interaction{ApplicationID: "app", ID: "1", Token: "test", Channel: "2", User: User{ID: tc.user}}
			tap.Message.ID = "3"
			tap.Message.Components = []ReplyComponent{{Type: 1, Components: []ReplyComponent{{Type: 2}, {Type: 2}}}}
			tap.Data.CustomID = "pick:HOME-1:7:" + buttonRevision(rev) + ":2"
			if err := d.handle(t.Context(), tap); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.status == 0 {
				want = 0
			}
			wantCallbacks, wantEdits := 1, want
			if tc.status == 502 {
				wantCallbacks, wantEdits = 2, 0
			}
			if callbacks != wantCallbacks || writes != want || edits != wantEdits {
				t.Errorf("callbacks=%d writes=%d edits=%d", callbacks, writes, edits)
			}
		})
	}
}
