package review_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

func TestResolveGoalIssue(t *testing.T) {
	const bot = "jomcgi-factory[bot]"
	policy := review.GatePolicy{HumanApprovers: []string{"Joe"}}
	for _, tc := range []struct {
		name, author, branch, body, commit, want string
	}{
		{"factory branch wins", bot, "factory/home-2511", "Refs HOME-2", "Refs HOME-3", "HOME-2511"},
		{"factory invalid branch", bot, "factory/home-1-extra", "Refs HOME-2", "Refs HOME-3", ""},
		{"factory another project", bot, "factory/else-2", "Refs HOME-2", "", ""},
		{"human description first", "joe", "factory/home-1", "Refs ELSE-1\nRefs HOME-2 and Refs HOME-3", "Refs HOME-4", "HOME-2"},
		{"human commit fallback", "joe", "", "HOME-1", "Refs HOME-5\nRefs HOME-6", "HOME-5"},
		{"no reference", "joe", "", "Closes HOME-1", "Refs OTHER-7", ""},
		{"malformed", "joe", "", "Refs HOME-01", "Refs HOME-4x", ""},
		{"other author", "visitor", "factory/home-1", "Refs HOME-2", "Refs HOME-3", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := review.PullRequest{Author: tc.author, HeadRef: tc.branch, Body: tc.body, Title: "Refs HOME-7"}
			commits := []review.Commit{{Message: "Refs ELSE-9"}, {Message: tc.commit}}
			if got := review.ResolveGoalIssue(pr, commits, policy); got != tc.want {
				t.Fatalf("key = %q, want %q", got, tc.want)
			}
			if tc.want == "" {
				goal, findings, err := review.ReadGoal(t.Context(), nil, pr, commits, policy)
				if err != nil || goal != nil || len(findings) != 0 {
					t.Fatalf("ineligible PR requested evidence: %v, %v, %v", goal, findings, err)
				}
			}
		})
	}
}

func TestReadGoal(t *testing.T) {
	const private = "PRIVATE-INPUT-591"
	const readable = `{"id":101,"identifier":"HOME-1","title":"Spike: PRIVATE-INPUT-591","trustedText":true,
		"description":"Done when\n- first\n\nAreas: x\n\n<!-- factory-subtask: a-1 -->",
		"checklists":[{"title":"Done when","items":[{"content":"second","done":true}]}]}`
	const unreadable = `{"id":101,"identifier":"HOME-1","description":"**Done when**\n- <b>PRIVATE-INPUT-591</b>"}`
	for _, tc := range []struct {
		name       string
		status     int
		body, want string
	}{
		{"description and checklist", 200, readable, "turn"},
		{"missing", 404, private, "HOME-1:goal:issue"},
		{"unreadable", 200, unreadable, "HOME-1:goal:list"},
		{"no list", 200, `{"id":101,"identifier":"HOME-1","description":"No list."}`, "skip"},
		{"unavailable", 503, private, "outage"},
		{"wrong issue", 200, `{"id":1,"identifier":"HOME-999"}`, "outage"},
		{"bad JSON", 200, private, "outage"},
		{"forbidden", 403, private, "outage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/projects/HOME/issues/1" || r.Header.Get("X-API-Key") != "reader" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			tracker := &review.HTTPGoalTracker{BaseURL: server.URL + "/", APIKey: "reader", HTTPClient: server.Client()}
			pr := review.PullRequest{Author: "jomcgi-factory[bot]", HeadRef: "factory/home-1"}
			goal, findings, err := review.ReadGoal(t.Context(), tracker, pr, nil, review.GatePolicy{})
			if strings.Contains(fmt.Sprint(findings, err), private) {
				t.Fatal("private issue text in a finding or error")
			}
			if tc.want == "outage" {
				if !review.IsOutage(err) || goal != nil || len(findings) != 0 {
					t.Fatalf("expected outage, got %v, %v, %v", goal, findings, err)
				}
				return
			}
			if err != nil || (goal != nil) != (tc.want == "turn") {
				t.Fatalf("goal = %+v, err = %v", goal, err)
			}
			switch tc.want {
			case "turn":
				if goal.Key != "HOME-1" || goal.TrustedText || !slices.Equal(goal.Lines, []string{"first", "second"}) || len(findings) != 0 {
					t.Fatalf("read goal = %+v, %v", goal, findings)
				}
			case "skip":
				if len(findings) != 0 {
					t.Fatal(findings)
				}
			default:
				if len(findings) != 1 || findings[0].ID != tc.want || findings[0].Severity != review.SeverityMedium || !findings[0].IsBlocking() {
					t.Errorf("got %+v, want blocking %s", findings, tc.want)
				}
			}
		})
	}
}

func TestRemainingNeedsAnotherOpenIssueInPRBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			fmt.Fprint(w, `{"columns":[{"id":1,"stateType":"started"},{"id":2,"stateType":"completed"},{"id":3,"stateType":"canceled"}]}`)
		case "/projects/HOME/issues/21":
			fmt.Fprint(w, `{"id":121,"identifier":"HOME-21","columnId":1,"archivedAt":null}`)
		case "/projects/HOME/issues/22":
			fmt.Fprint(w, `{"id":122,"identifier":"HOME-22","columnId":2}`)
		case "/projects/HOME/issues/23":
			fmt.Fprint(w, `{"id":123,"identifier":"HOME-23","columnId":3}`)
		case "/projects/HOME/issues/24":
			fmt.Fprint(w, `{"id":124,"identifier":"HOME-24","columnId":1,"archivedAt":"2026-12-22T00:00:00Z"}`)
		case "/projects/HOME/issues/25":
			w.WriteHeader(http.StatusNotFound)
		case "/projects/HOME/issues/26":
			w.WriteHeader(http.StatusBadGateway)
		case "/projects/HOME/issues/28":
			fmt.Fprint(w, `{"id":128,"identifier":"HOME-28","columnId":999}`)
		default:
			t.Errorf("unexpected tracker read %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	tracker := &review.HTTPGoalTracker{BaseURL: server.URL}
	goal := review.Goal{Key: "HOME-1", Lines: []string{"criterion"}}
	for _, tc := range []struct {
		key, body, want string
	}{
		{"HOME-21", "Follow up in [HOME-21](link).", "remaining"},
		{"HOME-21", "See HOME-210.", "not_met"},
		{"HOME-27", "No mention", "not_met"},
		{"HOME-1", "Refs HOME-1", "not_met"},
		{"HOME-22", "HOME-22", "not_met"},
		{"HOME-23", "HOME-23", "not_met"},
		{"HOME-24", "HOME-24", "not_met"},
		{"HOME-25", "HOME-25", "not_met"},
		{"HOME-26", "HOME-26", "outage"},
		{"HOME-28", "HOME-28", "outage"},
	} {
		answer, err := review.ParseGoal(fmt.Sprintf(`{"criteria":[{"criterion":1,"verdict":"remaining","follow_up":%q}]}`, tc.key), 1)
		if err != nil {
			t.Fatal(err)
		}
		in := review.PromptInput{Title: tc.key, Body: tc.body}
		got, err := review.GoalFindings(t.Context(), tracker, goal, in, answer)
		if tc.want == "outage" {
			if !review.IsOutage(err) || len(got) != 0 {
				t.Fatalf("expected outage, got %+v, %v", got, err)
			}
			continue
		}
		if err != nil || len(got) != 1 || got[0].Verdict != tc.want || got[0].IsBlocking() != (tc.want == "not_met") {
			t.Fatalf("%+v: findings = %+v, err = %v", tc, got, err)
		}
		if tc.want == "remaining" && (got[0].Severity != review.SeverityLow || strings.Contains(fmt.Sprint(got), tc.key)) {
			t.Errorf("expected a low finding without the follow-up key: %+v", got)
		}
	}
}
