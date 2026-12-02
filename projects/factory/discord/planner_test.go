package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestPrivatePlannerRoute(t *testing.T) {
	creates, posts := 0, 0
	thread := plannerThread{ID: "42", Parent: "10", Type: 12}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /channels/10/threads":
			var req struct {
				Type      int
				Invitable bool
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Type != 12 || req.Invitable {
				t.Error("expected an invite-only private thread")
			}
			creates++
			_ = json.NewEncoder(w).Encode(thread)
		case "GET /channels/42":
			_ = json.NewEncoder(w).Encode(thread)
		case "PUT /channels/42/thread-members/20":
			w.WriteHeader(204)
		case "POST /channels/42/messages":
			var req struct {
				Content  string
				Mentions struct{ Users, Parse []string } `json:"allowed_mentions"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Content != "<@20>\n1. item\nquestion?" || len(req.Mentions.Users) != 1 || req.Mentions.Users[0] != "20" || len(req.Mentions.Parse) != 0 {
				t.Error("unexpected planner message")
			}
			posts++
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	rest := &REST{Base: srv.URL, Token: key}
	dir := t.TempDir()
	if _, err := NewPlannerAdapter(rest, "10", "20", filepath.Join(dir, "missing")); err == nil {
		t.Fatal("accepted missing state directory")
	}
	if _, err := NewPlannerAdapter(rest, "", "20", dir); err == nil {
		t.Fatal("accepted empty destination")
	}
	a, err := NewPlannerAdapter(rest, "10", "20", dir)
	if err != nil {
		t.Fatal(err)
	}
	post := func() (string, error) {
		return a.Post(context.Background(), "run", []string{"item"}, []string{"question?"})
	}
	for range 2 {
		a, err = NewPlannerAdapter(rest, "10", "20", dir)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := post(); id != "42" || err != nil {
			t.Fatalf("post = %q, %v", id, err)
		}
	}
	// A gateway reply can arrive after restart before the planner posts again.
	a, err = NewPlannerAdapter(rest, "10", "20", dir)
	if err != nil {
		t.Fatal(err)
	}
	m := Message{ID: "70", Author: User{ID: "20"}, ChannelID: "42", Content: "continue"}
	for range 2 {
		if e, ok := a.Reply(m); !ok || e != (PlannerContinuation{"discord:70", "run", "continue"}) {
			t.Fatal(e, ok)
		}
	}
	for _, bad := range []Message{
		{ID: m.ID, Content: m.Content, Author: User{ID: "21"}, ChannelID: "42"},
		{ID: m.ID, Content: m.Content, Author: m.Author, ChannelID: "10"},
		{ID: m.ID, Content: m.Content, Author: m.Author, ChannelID: "42", WebhookID: "9"},
	} {
		if _, ok := a.Reply(bad); ok {
			t.Fatal("accepted foreign reply")
		}
	}
	thread.Type = 11
	if _, err := post(); err == nil {
		t.Fatal("accepted public thread")
	}
	thread.Type = 12
	thread.Parent = "11"
	if _, err := post(); err == nil {
		t.Fatal("accepted different parent")
	}
	if creates != 1 || posts != 2 {
		t.Fatal(creates, posts)
	}
}
