package discord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestEscalationDelivery(t *testing.T) {
	rev := strings.Repeat("a", 64)
	posts := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			json.NewEncoder(w).Encode(map[string]any{"needsYou": []escalation{{Key: "HOME-1", ChoiceRevision: rev, Choices: []string{"Recommended plan", "Alternate"}}, {Key: "HOME-2"}}})
		case "/users/@me/channels":
			var dm map[string]string
			json.NewDecoder(r.Body).Decode(&dm)
			if dm["recipient_id"] != "123" {
				t.Error("wrong DM recipient")
			}
			w.Write([]byte(`{"id":"999"}`))
		case "/users/@me":
			w.Write([]byte(`{"id":"456"}`))
		case "/channels/999/messages":
			if r.Method == "GET" {
				w.Write([]byte("[]"))
				return
			}
			posts++
			var reply Reply
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil || len(reply.Components) != 3 {
				t.Error("missing choice row")
				return
			}
			buttons := reply.Components[1].Components
			if len(buttons) != 2 || buttons[0].Label != "Recommended plan" || buttons[0].Style != 1 || buttons[1].Label != "Alternate" || buttons[1].CustomID != "pick:HOME-1:"+rev+":2" {
				t.Error("wrong buttons")
			}
			w.Write([]byte(`{"id":"777"}`))
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer api.Close()
	d := Decisions{Base: api.URL, Operator: "123", REST: &REST{Base: api.URL, Token: func() (string, error) { return "bot", nil }}}
	seen := map[string]bool{}
	for range 2 {
		if err := d.poll(t.Context(), seen); err != nil {
			t.Fatal(err)
		}
	}
	if posts != 1 {
		t.Fatalf("got %d DMs", posts)
	}
}

func TestEscalationInteraction(t *testing.T) {
	for _, tc := range []struct {
		name, user string
		status     int
	}{{"other", "other", 0}, {"operator", "joe", 204}, {"already decided", "joe", 409}} {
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
				case "/decide":
					writes++
					var pick struct {
						Key    string
						Choice int
					}
					json.NewDecoder(r.Body).Decode(&pick)
					if r.Method != "POST" || pick.Key != "HOME-1" || pick.Choice != 2 || r.Header.Get("If-Match") != strconv.Quote(rev) || r.Header.Get("Authorization") != "Bearer decide" {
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
			tap := interaction{ID: "1", Token: "test", Channel: "2", User: User{ID: tc.user}}
			tap.Message.ID = "3"
			tap.Message.Components = []ReplyComponent{{Type: 1, Components: []ReplyComponent{{Type: 2}, {Type: 2}}}}
			tap.Data.CustomID = "pick:HOME-1:" + rev + ":2"
			if err := d.handle(t.Context(), tap); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.status == 0 {
				want = 0
			}
			if callbacks != 1 || writes != want || edits != want {
				t.Errorf("callbacks=%d writes=%d edits=%d", callbacks, writes, edits)
			}
		})
	}
}
