package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCommitDetail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/org/repo/commits/abc" {
			t.Errorf("unexpected request %s", r.URL)
		}
		fmt.Fprint(w, `{"sha":"abc","commit":{"message":"fix: x","committer":{"date":"2026-11-20T10:00:00Z"}},
			"parents":[{"sha":"p1"},{"sha":"p2"}],"files":[{"filename":"a.go","patch":"@@ -1 +1 @@\n-a\n+b","changes":2},{"filename":"bin"}]}`)
	}))
	defer srv.Close()
	client := &Client{BaseURL: srv.URL, Tokens: fixedTokens{}}
	d, err := client.Commit(context.Background(), "org/repo", "abc", func() error { return nil })
	if err != nil || d.Parent != "p1" || len(d.Files) != 2 || d.Files[0].Patch == "" || d.Files[0].Changes != 2 || d.Files[1].Patch != "" || d.Files[1].Changes != 0 || d.Truncated ||
		!d.At.Equal(time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("commit = %+v, %v", d, err)
	}
}

func TestPathCommitsFiltersAndBoundsPages(t *testing.T) {
	since := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	until := since.Add(48 * time.Hour)
	full := func(page int) string {
		var rows []string
		for i := 0; i < MaxListed; i++ {
			rows = append(rows, fmt.Sprintf(`{"sha":"s%d-%d","commit":{"message":"fix: %d","committer":{"date":%q}}}`, page, i, i, since.Add(time.Hour).Format(time.RFC3339)))
		}
		return "[" + strings.Join(rows, ",") + "]"
	}
	t.Run("filters the interval", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("path") != "dir/a.go" || q.Get("sha") != "main" {
				t.Errorf("unexpected request %s", r.URL)
			}
			fmt.Fprintf(w, `[{"sha":"in","commit":{"message":"fix: in","committer":{"date":%q}}},
				{"sha":"out","commit":{"message":"fix: out","committer":{"date":%q}}}]`,
				until.Format(time.RFC3339), until.Add(time.Second).Format(time.RFC3339))
		}))
		defer srv.Close()
		client := &Client{BaseURL: srv.URL, Tokens: fixedTokens{}}
		got, err := client.PathCommits(context.Background(), "org/repo", "main", "dir/a.go", since, until, func(int) error { return nil })
		if err != nil || len(got) != 1 || got[0].SHA != "in" {
			t.Fatalf("commits = %+v, %v", got, err)
		}
	})
	t.Run("too many pages is an error", func(t *testing.T) {
		pages := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pages++
			fmt.Fprint(w, full(pages))
		}))
		defer srv.Close()
		client := &Client{BaseURL: srv.URL, Tokens: fixedTokens{}}
		got, err := client.PathCommits(context.Background(), "org/repo", "main", "a.go", since, until, func(int) error { return nil })
		if err == nil || got != nil || pages != maxPathPages {
			t.Fatalf("pages %d, commits %d, err %v", pages, len(got), err)
		}
	})
}

func TestBlame(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Variables map[string]string `json:"variables"`
		}
		if err := json.Unmarshal(body, &req); err != nil || req.Variables["oid"] != "p1" || req.Variables["path"] != "a.go" || req.Variables["owner"] != "org" {
			t.Errorf("unexpected request %s", body)
		}
		fmt.Fprint(w, `{"data":{"repository":{"object":{"blame":{"ranges":[
			{"startingLine":1,"endingLine":4,"commit":{"oid":"m1"}},{"startingLine":5,"endingLine":5,"commit":{"oid":"m2"}}]}}}}}`)
	}))
	defer srv.Close()
	client := &Client{BaseURL: srv.URL, Tokens: fixedTokens{}}
	got, err := client.Blame(context.Background(), "org/repo", "p1", "a.go", func() error { return nil })
	if err != nil || len(got) != 2 || got[0] != (BlameRange{Start: 1, End: 4, Commit: "m1"}) {
		t.Fatalf("blame = %+v, %v", got, err)
	}
	if _, err := client.Blame(context.Background(), "repo", "p1", "a.go", func() error { return nil }); err == nil {
		t.Fatal("blame without an owner")
	}
}
