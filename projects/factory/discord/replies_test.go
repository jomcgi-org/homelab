package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRequestRepliesAnswerOnceInAllowedServers(t *testing.T) {
	var mu sync.Mutex
	var posts []Reply
	var sent []string
	discordAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/users/@me":
			w.Write([]byte(`{"id":"9"}`))
		case r.URL.Path == "/channels/700" && r.Method == "GET":
			w.Write([]byte(`{"id":"700","guild_id":"100"}`))
		case r.URL.Path == "/channels/702" && r.Method == "GET":
			w.WriteHeader(404) // A deleted thread.
		case r.URL.Path == "/channels/701" && r.Method == "GET":
			w.Write([]byte(`{"id":"701","guild_id":"999"}`))
		case r.URL.Path == "/channels/700/messages" && r.Method == "GET":
			msgs := []HistoryMessage{}
			for i, p := range posts {
				m := HistoryMessage{Message: Message{ID: snowflakeAt(time.Now(), i+1), Author: User{ID: "9", Bot: true}}}
				for _, c := range p.Components {
					m.Components = append(m.Components, Component{Type: c.Type, Content: c.Content})
				}
				msgs = append([]HistoryMessage{m}, msgs...)
			}
			json.NewEncoder(w).Encode(msgs)
		case r.URL.Path == "/channels/700/messages" && r.Method == "POST":
			var p Reply
			json.NewDecoder(r.Body).Decode(&p)
			posts = append(posts, p)
		default:
			t.Errorf("unexpected Discord call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer discordAPI.Close()
	ackFails := true
	requestsAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/replies":
			w.Write([]byte(`{"replies":[
				{"request_id":1,"guild_id":"100","channel_id":"700","message_id":"800","title":"Add a status page","state":"done",
				 "ticket_url":"https://factory-plan.jomcgi.dev/factory/issue/HOME-950","prs":[{"url":"https://github.com/jomcgi-org/homelab/pull/8820","merged":true}]},
				{"request_id":2,"guild_id":"999","channel_id":"701","message_id":"801","title":"x","state":"done","prs":[]},
				{"request_id":3,"guild_id":"100","channel_id":"701","message_id":"802","title":"y","state":"done","prs":[]},
				{"request_id":4,"guild_id":"100","channel_id":"702","message_id":"803","title":"z","state":"done","prs":[]}]}`))
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/replies/"):
			if ackFails {
				ackFails = false
				w.WriteHeader(503)
				return
			}
			sent = append(sent, r.URL.Path)
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer requestsAPI.Close()
	q := &RequestReplies{
		URL: requestsAPI.URL, REST: &REST{Base: discordAPI.URL, Token: func() (string, error) { return "bosun", nil }},
		Allowed: func(g string) bool { return g == "100" },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	// The first acknowledgement is lost; the next poll does not post again.
	if err := q.Poll(context.Background()); err == nil {
		t.Fatal("lost acknowledgement not reported")
	}
	if err := q.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(posts))
	}
	p := posts[0]
	if p.MessageReference == nil || p.MessageReference.MessageID != "800" || p.MessageReference.FailIfNotExists ||
		p.Components[0].Content != "Request done: Add a status page\nTicket: https://factory-plan.jomcgi.dev/factory/issue/HOME-950\nPR (merged): https://github.com/jomcgi-org/homelab/pull/8820" ||
		len(p.AllowedMentions.Parse) != 0 || p.AllowedMentions.RepliedUser {
		t.Fatalf("post = %+v", p)
	}
	// The skipped requests are recorded too, so they leave the list; a
	// deleted channel does not hold the later replies.
	if strings.Join(sent, " ") != "/replies/1/sent /replies/2/sent /replies/3/sent /replies/4/sent" {
		t.Fatalf("sent = %v", sent)
	}
}

func TestRequestRepliesRetryBlockedWindow(t *testing.T) {
	for _, blocked := range []int{1, 20} {
		t.Run(strconv.Itoa(blocked), func(t *testing.T) {
			sent := map[int]bool{}
			posts := map[string]int{}
			recovered := false
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/replies":
					after, _ := strconv.Atoi(r.URL.Query().Get("after"))
					var rows []RequestReply
					next := 0
					for id := after + 1; id <= blocked+1; id++ {
						if sent[id] {
							continue
						}
						channel := strconv.Itoa(id)
						rows = append(rows, RequestReply{ID: int64(id), Guild: "100", Channel: channel, Message: channel})
						if len(rows) == 20 {
							next = id
							break
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"replies": rows, "next": next})
				case strings.HasPrefix(r.URL.Path, "/replies/"):
					var id int
					fmt.Sscanf(r.URL.Path, "/replies/%d/sent", &id)
					sent[id] = true
				case r.URL.Path == "/users/@me":
					io.WriteString(w, `{"id":"9"}`)
				default:
					parts := strings.Split(r.URL.Path, "/")
					channel := parts[2]
					id, _ := strconv.Atoi(channel)
					if !recovered && id <= blocked && (id%2 == 1 && len(parts) == 3 || id%2 == 0 && r.Method == "POST") {
						w.WriteHeader(403)
					} else if len(parts) == 3 {
						io.WriteString(w, `{"guild_id":"100"}`)
					} else if r.Method == "GET" {
						io.WriteString(w, "[]")
					} else {
						posts[channel]++
					}
				}
			}))
			defer api.Close()
			q := RequestReplies{URL: api.URL, REST: &REST{Base: api.URL, Token: func() (string, error) { return "test", nil }}, Allowed: func(g string) bool { return g == "100" }, Log: slog.Default()}
			poll := func() {
				t.Helper()
				if err := q.Poll(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			poll()
			if blocked == 20 {
				poll()
			}
			if len(sent) != 1 || !sent[blocked+1] || posts[strconv.Itoa(blocked+1)] != 1 {
				t.Fatalf("before recovery: sent=%v posts=%v", sent, posts)
			}
			recovered = true
			poll()
			poll()
			for id := 1; id <= blocked+1; id++ {
				if !sent[id] || posts[strconv.Itoa(id)] != 1 {
					t.Fatalf("after recovery: sent=%v posts=%v", sent, posts)
				}
			}
		})
	}
}
