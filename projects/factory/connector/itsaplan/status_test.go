package itsaplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNeedsYouUsesCoordinatorAndFiltersJoeWithoutDelegate(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancel      bool
		reads       int
		lastHandoff int64
	}{{"missing feed", false, 8, 712}, {"expired feed budget", true, 7, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			feedCtx, cancelFeeds := context.WithCancel(context.Background())
			defer cancelFeeds()
			var reads int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads++
				if r.Method != "GET" || r.Header.Get("x-api-key") != "coordinator-key" {
					t.Errorf("unexpected method or identity")
				}
				switch r.URL.Path {
				case "/projects/HOME":
					_, _ = w.Write([]byte(`{"columns":[{"id":1,"stateType":"unstarted"},{"id":2,"stateType":"completed"},{"id":3,"stateType":"canceled"},{"id":4,"stateType":"backlog"},{"id":5,"stateType":"started"}],"assignees":[{"userId":"joe-id","username":"joe","kind":"member"},{"userId":"bot-id","username":"joe","kind":"agent"}]}`))
				case "/projects/HOME/issues":
					q := r.URL.Query()
					if q.Get("assigneeUserId") != "joe-id" || q.Get("limit") != "500" || q.Get("includeArchived") != "false" || q.Has("delegateUserId") {
						t.Errorf("query = %v", q)
					}
					_, _ = w.Write([]byte(`[
				{"id":20,"identifier":"HOME-20","title":"Decision","priority":"high","createdAt":"2026-11-14T12:00:00Z","columnId":1,"assigneeUserId":"joe-id","delegateUserId":null,"description":"must not survive"},
				{"id":21,"columnId":1,"assigneeUserId":"joe-id","delegateUserId":"coder"},
				{"id":22,"columnId":1,"assigneeUserId":"other"},
				{"id":23,"columnId":2,"assigneeUserId":"joe-id"},
				{"id":24,"columnId":3,"assigneeUserId":"joe-id"},
				{"id":25,"columnId":1,"assigneeUserId":"joe-id","archived":true},
				{"id":26,"columnId":99,"assigneeUserId":"joe-id"},
				{"id":27,"columnId":1,"assigneeUserId":null},
				{"id":28,"identifier":"HOME-28","columnId":4,"assigneeUserId":"joe-id","delegateUserId":null},
				{"id":29,"identifier":"HOME-29","columnId":5,"assigneeUserId":"joe-id","delegateUserId":null},
				{"id":30,"identifier":"HOME-30","columnId":5,"assigneeUserId":"joe-id","delegateUserId":null}
			]`))
				case "/issues/29/feed":
					if tc.cancel {
						cancelFeeds()
					}
					w.WriteHeader(404)
				case "/issues/20/feed", "/issues/30/feed":
					fmt.Fprintf(w, `{"items":[{"kind":"activity","action":"delegate","payload":{"from":{"id":"bot-id"}},"id":712,"issueId":%s}]}`, strings.Split(r.URL.Path, "/")[2])
				case "/issues/20", "/issues/29", "/issues/30":
					n := strings.TrimPrefix(r.URL.Path, "/issues/")
					fmt.Fprintf(w, `{"identifier":"HOME-%s","columnId":1,"assigneeUserId":"joe-id","description":"## Choices\n1. Ship (Recommended)\n2. Wait"}`, n)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, Coordinator: "coord", Keys: map[string]string{"coord": "coordinator-key"}}
			issues, err := c.NeedsYou(context.Background(), feedCtx, "HOME", "joe")
			if err != nil || len(issues) != 3 || reads != tc.reads || issues[1].HandoffID != 0 || issues[2].HandoffID != tc.lastHandoff || issues[0].HandoffID != 712 {
				t.Fatalf("issues = %+v, reads = %d, err = %v", issues, reads, err)
			}
			if len(issues[0].Choices) != 2 || issues[0].Choices[0] != "Ship" || issues[0].ID != 20 || issues[1].ID != 29 || issues[2].ID != 30 {
				t.Fatalf("wrong issue filter: %+v", issues)
			}
			data, _ := json.Marshal(issues[0])
			var fields map[string]any
			_ = json.Unmarshal(data, &fields)
			if _, ok := fields["description"]; ok {
				t.Fatal("description retained")
			}
		})
	}
}

func TestNeedsYouCachesDetailsByUpdatedAt(t *testing.T) {
	updatedAt := "2026-12-08T10:00:00.000Z"
	desc := "## Choices\n1. Ship (Recommended)\n2. Wait"
	handoffID := int64(712)
	includeSecond := true
	detailReads, feedReads := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			_, _ = w.Write([]byte(`{"columns":[{"id":1,"stateType":"unstarted"},{"id":4,"stateType":"backlog"},{"id":5,"stateType":"started"}],"assignees":[{"userId":"joe-id","username":"joe","kind":"member"},{"userId":"bot-id","username":"coder","kind":"agent"}]}`))
		case "/projects/HOME/issues":
			list := fmt.Sprintf(`[{"id":20,"identifier":"HOME-20","title":"Decision","columnId":1,"assigneeUserId":"joe-id","delegateUserId":null,"updatedAt":%q}`, updatedAt)
			if includeSecond {
				list += `,{ "id":21,"identifier":"HOME-21","title":"Plain","columnId":5,"assigneeUserId":"joe-id","delegateUserId":null,"updatedAt":"2026-12-08T09:00:00.000Z"}`
			}
			list += `]`
			_, _ = w.Write([]byte(list))
		case "/issues/20":
			detailReads++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"identifier": "HOME-20", "columnId": 1, "assigneeUserId": "joe-id", "description": desc,
			})
		case "/issues/21":
			detailReads++
			_, _ = w.Write([]byte(`{"identifier":"HOME-21","columnId":5,"assigneeUserId":"joe-id","description":"No choices here"}`))
		case "/issues/20/feed":
			feedReads++
			fmt.Fprintf(w, `{"items":[{"kind":"activity","action":"delegate","payload":{"from":{"id":"bot-id"}},"id":%d,"issueId":20}]}`, handoffID)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, Coordinator: "coord", Keys: map[string]string{"coord": "coordinator-key"}, NeedsYouCache: &NeedsYouCache{}}

	// Cold call with canceled feedCtx populates choices cache without resolving handoff.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	issues, err := c.NeedsYou(context.Background(), canceled, "HOME", "joe")
	if err != nil || len(issues) != 2 || detailReads != 2 || feedReads != 0 || issues[0].HandoffID != 0 || len(issues[0].Choices) != 2 {
		t.Fatalf("cold call: issues=%+v detailReads=%d feedReads=%d err=%v", issues, detailReads, feedReads, err)
	}

	// Second call skips GetIssue for both issues and resolves the previously skipped feed once.
	issues, err = c.NeedsYou(context.Background(), context.Background(), "HOME", "joe")
	if err != nil || len(issues) != 2 || detailReads != 2 || feedReads != 1 || issues[0].HandoffID != 712 || issues[0].Choices[0] != "Ship" {
		t.Fatalf("handoff fill call: issues=%+v detailReads=%d feedReads=%d err=%v", issues, detailReads, feedReads, err)
	}

	// Third call with unchanged updatedAt makes zero GetIssue or feed requests.
	issues, err = c.NeedsYou(context.Background(), context.Background(), "HOME", "joe")
	if err != nil || len(issues) != 2 || detailReads != 2 || feedReads != 1 || issues[0].HandoffID != 712 {
		t.Fatalf("warm call: issues=%+v detailReads=%d feedReads=%d err=%v", issues, detailReads, feedReads, err)
	}

	// Changing updatedAt invalidates only the edited issue and refreshes its choices and handoff.
	updatedAt = "2026-12-08T10:05:00.000Z"
	desc = "## Choices\n1. Hold (Recommended)\n2. Ship"
	handoffID = 713
	includeSecond = false
	issues, err = c.NeedsYou(context.Background(), context.Background(), "HOME", "joe")
	if err != nil || len(issues) != 1 || detailReads != 3 || feedReads != 2 || issues[0].HandoffID != 713 || issues[0].Choices[0] != "Hold" {
		t.Fatalf("edited call: issues=%+v detailReads=%d feedReads=%d err=%v", issues, detailReads, feedReads, err)
	}

	// Removed issue was pruned from cache, so re-adding it fetches its detail again.
	includeSecond = true
	issues, err = c.NeedsYou(context.Background(), context.Background(), "HOME", "joe")
	if err != nil || len(issues) != 2 || detailReads != 4 || feedReads != 2 {
		t.Fatalf("re-added call: issues=%+v detailReads=%d feedReads=%d err=%v", issues, detailReads, feedReads, err)
	}
}

func TestNeedsYouRejectsMissingMemberAndFullListing(t *testing.T) {
	for _, full := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/projects/HOME" {
				if !full {
					_, _ = w.Write([]byte(`{"assignees":[]}`))
					return
				}
				_, _ = w.Write([]byte(`{"assignees":[{"userId":"joe-id","username":"joe","kind":"member"}]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(make([]IssueSummary, 500))
		}))
		c := &Client{BaseURL: srv.URL, Coordinator: "coord", Keys: map[string]string{"coord": "key"}}
		_, err := c.NeedsYou(context.Background(), context.Background(), "HOME", "joe")
		srv.Close()
		if err == nil || errors.Is(err, ErrNotMember) == full {
			t.Fatalf("full=%v: err = %v", full, err)
		}
	}
}

func TestRecentIssueTitlesReadsOneBoundedPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/projects/HOME/issues" || r.Header.Get("x-api-key") != "key" ||
			r.URL.Query().Get("limit") != "500" || r.URL.Query().Get("includeArchived") != "true" {
			t.Error("expected a bounded coordinator read that includes archived issues")
		}
		_, _ = w.Write([]byte(`[{"id":20,"title":"Archived change","archived":true,"description":"private body"}]`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Coordinator: "coord", Keys: map[string]string{"coord": "key"}}
	titles, err := c.RecentIssueTitles(context.Background(), "HOME")
	if err != nil || len(titles) != 1 || titles[20] != "Archived change" {
		t.Fatalf("titles = %v, err = %v", titles, err)
	}
}

func TestChoiceCounts(t *testing.T) {
	desc := "## Choices\n1. First (Recommended)"
	for i := 1; i <= 5; i++ {
		if i > 1 {
			desc += fmt.Sprintf("\n%d. Next", i)
		}
		want := i
		if i == 1 || i == 5 {
			want = 0
		}
		if got := len(parseChoices(desc)); got != want {
			t.Errorf("%d items: got %d", i, got)
		}
	}
	if parseChoices("## Choices\n1. First\n2. Second") != nil {
		t.Fatal("missing recommendation accepted")
	}
}

func TestChoicesFormattedHeading(t *testing.T) {
	if got := parseChoices("## **Choices**\n1. Ship (Recommended)\n2. Hold"); len(got) != 2 {
		t.Fatalf("formatted heading yielded %v", got)
	}
}

func TestChoicesIgnoreCodeAndHTMLBlocks(t *testing.T) {
	for _, valid := range []string{
		"## Choices\n1. Ship (Recommended)\n2. Hold",
		"<!-- note -->\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"<!--\n## Choices\n1. Old (Recommended)\n2. Older\n-->\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"<pre>\nexample\n</pre>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"<div>note</div>\n\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"See:\n<https://example.com>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"<https://example.com>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"Text\n<span class=\"x\">\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"```\n    ```\n## Choices\n1. Old (Recommended)\n2. Older\n```\n## Choices\n1. Ship (Recommended)\n2. Hold",
	} {
		if len(parseChoices(valid)) != 2 {
			t.Fatalf("valid section rejected: %q", valid)
		}
	}
	for _, desc := range []string{
		"Example:\n\n    ## Choices\n    1. Ship (Recommended)\n    2. Hold",
		"Example:\n\n\t## Choices\n\t1. Ship (Recommended)\n\t2. Hold",
		"## Choices\n1. Ship (Recommended)\n2. Hold\n\n    3. Code",
		"Example:\n```\n## Choices\n1. Ship (Recommended)\n2. Hold\n```",
		"<!--\n## Choices\n1. Ship (Recommended)\n2. Hold\n-->",
		"<!-- draft\n## Choices\n1. Ship (Recommended)\n2. Hold -->",
		"## Choices\n1. Ship (Recommended)\n<!-- 2. Hold -->",
		"<pre>\n## Choices\n1. Ship (Recommended)\n2. Hold\n</pre>",
		"<PRE class=x>\n## Choices\n1. Ship (Recommended)\n2. Hold\n</PRE>",
		"<script>\n## Choices\n1. Ship (Recommended)\n2. Hold\n</script>",
		"<details>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"<?x\n## Choices\n1. Ship (Recommended)\n2. Hold\n?>",
		"## Choices\n1. Ship (Recommended)\n<div>2. Hold</div>",
		"Example:\n```\n    ```\n## Choices\n1. Ship (Recommended)\n2. Hold\n```",
		"<span class=\"x\">\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"Title\n---\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"Title\n===\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"#tag\n===\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"Intro\n2. More text\n===\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"- Background\n---\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"---\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"***\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"___\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"Text\n   - \t- - -\n<span>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"</section>\n## Choices\n1. Ship (Recommended)\n2. Hold",
		"## Choices\n1. Ship (Recommended)\n\n   2. Wait",
		"## Choices\n1. Ship (Recommended)\n 2. Wait",
	} {
		if got := parseChoices(desc); got != nil {
			t.Errorf("code block parsed as choices: %q", got)
		}
	}
}

func TestChoicesItemIndentation(t *testing.T) {
	for _, tc := range []struct {
		items string
		want  int
	}{
		{"1. Ship (Recommended)\n2. Hold", 2},
		{"1. Ship (Recommended)\n   2. Hold", 0},
		{"1. Ship (Recommended)\n  2. Hold", 0},
		{" 1. Ship (Recommended)\n   2. Hold", 0},
		{"1.  Ship (Recommended)\n   2. Hold", 0},
	} {
		if got := len(parseChoices("## Choices\n" + tc.items)); got != tc.want {
			t.Errorf("%q: got %d choices, want %d", tc.items, got, tc.want)
		}
	}
}

func TestChoicesRejectComplexItems(t *testing.T) {
	for _, items := range []string{
		"1. Ship (Recommended)\n   - Nested\n2. Hold",
		"1. Ship (Recommended)\n   > Quoted\n2. Hold",
		"1. Ship (Recommended)\nlazy continuation\n2. Hold",
		"1. Ship (Recommended)\n   <div>example</div>\n2. Hold",
		"1. Ship (Recommended)\n2. <span>Hold</span>",
	} {
		if got := parseChoices("## Choices\n" + items); got != nil {
			t.Errorf("%q yielded %q", items, got)
		}
	}
}

func TestChoicesKeepFormattedLabelsInOrder(t *testing.T) {
	got := parseChoices("## Choices\n1. Ship **today** (Recommended)\n2. [Hold](https://example.com)")
	if len(got) != 2 || got[0] != "Ship **today**" || got[1] != "[Hold](https://example.com)" {
		t.Fatalf("unexpected choices %q", got)
	}
}

func TestChoicesRequireVisibleLabels(t *testing.T) {
	for _, items := range []string{
		"1. (**Recommended**) (Recommended)\n2. Hold",
		"1. Ship (Recommended)\n2. Hold (**Recommended**)",
		"1. &#32; (Recommended)\n2. Hold",
		"1. Ship (Recommended)\n2. **&#32;**",
		"1. Ship (Recommended)\n2. **<span>Hold</span>**",
	} {
		if got := parseChoices("## Choices\n" + items); got != nil {
			t.Errorf("%q yielded %q", items, got)
		}
	}
}
