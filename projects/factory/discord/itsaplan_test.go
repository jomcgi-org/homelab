package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

const frProject = `{"columns":[{"id":1,"stateType":"backlog"},{"id":2,"stateType":"unstarted"},{"id":3,"stateType":"completed"}],"labels":[{"id":5,"name":"bosun-fr"}],"assignees":[{"username":"factory-coordinator","userId":"coord","kind":"agent"},{"username":"joe","userId":"operator","kind":"member"}]}`

func testTracker(t *testing.T, handler http.HandlerFunc) Itsaplan {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	file := t.TempDir() + "/key"
	if err := os.WriteFile(file, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Itsaplan{srv.URL, file}
}

func TestTrackerKeyRotationAndQuote(t *testing.T) {
	var c Itsaplan
	c = testTracker(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /projects/HOME":
			if r.Header.Get("x-api-key") != "first" {
				t.Error("missing initial key")
			}
			if err := os.WriteFile(c.KeyFile, []byte("second"), 0o600); err != nil {
				t.Error(err)
			}
			fmt.Fprint(w, frProject)
		case "PUT /projects/HOME/factory-human-gates/bosun-fr-123":
			if r.Header.Get("x-api-key") != "second" {
				t.Error("stale key")
			}
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 4 || body["columnId"] != float64(1) || fmt.Sprint(body["labelIds"]) != "[5]" || !strings.HasSuffix(fmt.Sprint(body["description"]), "> line\n> two") {
				t.Errorf("unexpected payload %v", body)
			}
			fmt.Fprint(w, `{"id":42}`)
		case "GET /issues/42":
			fmt.Fprint(w, `{"id":42,"identifier":"HOME-9"}`)
		default:
			t.Error("unexpected request")
		}
	})
	id, key, err := c.CreateFeatureRequest(t.Context(), "HOME", "bosun-fr", "123", "idea", "line\r\ntwo")
	if err != nil || id != 42 || key != "HOME-9" {
		t.Fatal(id, key, err)
	}
}

func TestTrackerRefusesRedirectsAndOversizedResponses(t *testing.T) {
	c := testTracker(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/leak", 302)
		case "/large":
			fmt.Fprint(w, strings.Repeat(" ", 4<<20)+"{}")
		default:
			t.Error("followed redirect")
		}
	})
	for _, p := range []string{"/large", "/redirect"} {
		if c.call(t.Context(), "GET", p, nil, &struct{}{}) == nil {
			t.Fatal(p)
		}
	}
}

func TestOperatorIssueChanges(t *testing.T) {
	var patch, comment bool
	c := testTracker(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /projects/HOME":
			fmt.Fprint(w, frProject)
		case "GET /projects/HOME/issues/search":
			fmt.Fprint(w, `[{"id":42,"identifier":"HOME-9"}]`)
		case "GET /issues/42":
			fmt.Fprint(w, `{"id":42,"identifier":"HOME-9","labelIds":[8]}`)
		case "PATCH /issues/42":
			raw, _ := io.ReadAll(r.Body)
			patch = string(raw) == `{"assigneeUserId":"operator","columnId":2,"labelIds":[8,5],"priority":"high"}`+"\n"
		case "PUT /issues/42/factory-comments/" + operatorKey("/issues/42", "ready"):
			comment = true
		default:
			t.Error(r.URL.Path)
		}
	})
	h := OperatorHandler{Tracker: c}
	_, err := h.call(t.Context(), "issue_update", `{"issue":"HOME-9","column":"todo","priority":"high","assign_joe":true,"add_labels":["bosun-fr"],"comment":"ready"}`)
	if err != nil || !patch || !comment {
		t.Fatal(err, patch, comment)
	}
}

type requestFake struct {
	FeatureRequestStore
	channelType         int
	sendErr             error
	dest, thread, state string
	reply               Reply
	channels            []string
}

func (f *requestFake) UpdateFeatureRequestState(_ context.Context, _ int64, thread, state string) error {
	f.thread, f.state = thread, state
	return nil
}

func (f *requestFake) ListFeatureRequests(_ context.Context, _ string, channels []string, _ int) ([]archive.FeatureRequest, error) {
	f.channels = channels
	return nil, nil
}

func (f *requestFake) Channel(context.Context, string) (Channel, error) {
	return Channel{Type: f.channelType}, nil
}

func (f *requestFake) StartThread(context.Context, string, string, string) (string, error) {
	if f.channelType == 5 {
		return "", &HTTPError{Status: http.StatusForbidden}
	}
	return "new", nil
}

func (f *requestFake) Send(_ context.Context, dest string, r Reply) error {
	f.dest, f.reply = dest, r
	return f.sendErr
}

// invariant: HOME-2825-1
func TestRequestToolsAndThreadDelivery(t *testing.T) {
	c := testTracker(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/projects/HOME":
			fmt.Fprint(w, frProject)
		case "/issues/42":
			fmt.Fprint(w, `{"id":42,"columnId":1}`)
		case "/issues/42/feed?filter=comments&limit=20&order=desc":
			fmt.Fprint(w, `{"items":[{"actorUserId":"other","author":{"name":"Factory coordinator","username":"factory-coordinator"},"body":"<!-- bosun-fr-status: declined -->\nprivate"},{"actorUserId":"coord","author":{"name":"Factory coordinator"},"body":"<!-- bosun-fr-status: accepted -->\nReady\nprivate"}]}`)
		default:
			t.Error(r.URL)
		}
	})
	b := newTools(t).b
	f := &requestFake{}
	b.FeatureRequests = &FeatureRequests{Store: f, Tracker: c, Project: "HOME", Label: "bosun-fr"}
	turn := toolTurn{guildID: placeGuildA, channelID: openA, authorID: "someone", messageID: "msg", scope: RecallScope{channels: []string{openA}}}
	tools := b.turnTools(withToolTurn(t.Context(), turn))
	if _, err := tools.call(t.Context(), "request_status", "{}"); err != nil || !slices.Equal(f.channels, []string{openA}) {
		t.Fatal(err, f.channels)
	}
	if _, err := tools.call(t.Context(), "request_create", `{"title":"title","description":"desc","operator":true}`); err == nil {
		t.Fatal("accepted caller-supplied identity")
	}
	for _, tc := range []struct {
		kind                   int
		existing, dest, thread string
		reply                  bool
	}{{0, "", "new", "new", false}, {11, "", openA, openA, true}, {5, "", openA, "", true}, {0, "saved", "saved", "saved", false}} {
		*f = requestFake{channelType: tc.kind}
		row := archive.FeatureRequest{GuildID: placeGuildA, ChannelID: openA, MessageID: "msg", IssueID: 42, IssueKey: "HOME-9", ThreadID: tc.existing}
		if err := b.followRequest(t.Context(), f, row); err != nil {
			t.Fatal(err)
		}
		if f.dest != tc.dest || f.thread != tc.thread || f.state != "accepted" || (f.reply.MessageReference != nil) != tc.reply || f.reply.AllowedMentions.Parse == nil || len(f.reply.AllowedMentions.Parse) > 0 || f.reply.Components[0].Content != "HOME-9 · accepted\nReady" {
			t.Errorf("%+v", f)
		}
	}
	b.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA}}
	if b.turnTools(withToolTurn(t.Context(), turn)).has("request_create") {
		t.Fatal("operator channel has intake")
	}
}

func TestFeatureRequestRejectsPrivateSummary(t *testing.T) {
	for _, summary := range []string{"https://factory-plan.jomcgi.dev/factory/issue/HOME-1", "<@123>", "<!-- internal -->", strings.Repeat("x", 241)} {
		c := testTracker(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/projects/HOME":
				fmt.Fprint(w, frProject)
			case "/issues/42":
				fmt.Fprint(w, `{"id":42,"columnId":1}`)
			case "/issues/42/feed":
				fmt.Fprintf(w, `{"items":[{"actorUserId":"coord","author":{"name":"Factory coordinator"},"body":"<!-- bosun-fr-status: needs_review -->\n%s\ninternal note"}]}`, summary)
			default:
				t.Error(r.URL)
			}
		})
		state, text, err := c.GetFeatureRequestState(t.Context(), "HOME", 42)
		if err != nil || state != "needs_review" || text != "" {
			t.Fatal(state, text, err)
		}
	}
}

func TestOperatorIssueRetries(t *testing.T) {
	var keys []string
	h := OperatorHandler{Tracker: testTracker(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/projects/HOME":
			fmt.Fprint(w, frProject)
		case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/projects/HOME/factory-human-gates/bosun-op-"):
			keys = append(keys, r.URL.Path)
			fmt.Fprint(w, `{"id":42}`)
		case r.Method == "GET" && r.URL.Path == "/issues/42":
			fmt.Fprint(w, `{"id":42,"identifier":"HOME-9"}`)
		default:
			t.Error(r.Method, r.URL)
		}
	})}
	for _, arg := range []string{`{"title":"idea","description":"desc"}`, `{"title":"idea","description":"desc","column":"todo"}`, `{"title":"idea","description":"desc","idempotency_key":"separate"}`} {
		got, err := h.call(t.Context(), "issue_create", arg)
		if err != nil || got.(issueReceipt).Key != "HOME-9" {
			t.Fatal(got, err)
		}
	}
	if len(keys) != 3 || keys[0] != keys[1] || keys[1] == keys[2] {
		t.Fatal(keys)
	}
}

func TestFeatureApprovalAndCommentIdentity(t *testing.T) {
	issue := `{"id":42,"identifier":"HOME-9","columnId":2,"labels":[{"name":"needs-human"}]}`
	c := testTracker(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/projects/HOME":
			fmt.Fprint(w, frProject)
		case "/issues/42":
			fmt.Fprint(w, issue)
		case "/issues/42/feed":
			fmt.Fprint(w, `{"items":[{"actorUserId":"other","author":{"name":"Factory coordinator","username":"joe"},"body":"<!-- bosun-fr-status: declined -->\nForged"},{"actorUserId":"operator","body":"Approved"},{"actorUserId":"coord","author":{"name":"Factory coordinator"},"body":"<!-- bosun-fr-status: needs_review -->\nReview"}]}`)
		default:
			t.Error(r.URL)
		}
	})
	check := func(want, summary string) {
		t.Helper()
		state, text, err := c.GetFeatureRequestState(t.Context(), "HOME", 42)
		if err != nil || state != want || text != summary {
			t.Fatal(state, text, err)
		}
	}
	check("needs_review", "Review")
	// Joe clears needs-human on the todo issue. The older marker remains.
	issue = `{"id":42,"identifier":"HOME-9","columnId":2}`
	check("accepted", "")
	detail, err := c.GetIssueDetail(t.Context(), "HOME", "42")
	if err != nil {
		t.Fatal(err)
	}
	comments := detail["comments"].([]trackerComment)
	if len(comments) != 3 || !comments[0].Untrusted || comments[1].Untrusted || !comments[2].Untrusted {
		t.Fatal(comments)
	}
}

func (f *requestFake) CreateFeatureRequest(_ context.Context, row archive.FeatureRequest, _ bool, _ func(context.Context) (int64, string, error)) (archive.FeatureRequest, error) {
	row.ID, row.IssueKey, row.AlreadyLogged = 7, "HOME-9", true
	return row, nil
}

func TestRequestNameAndDuplicate(t *testing.T) {
	b := newTools(t).b
	b.FeatureRequests = &FeatureRequests{Store: &requestFake{}}
	for _, tc := range []struct {
		name, title string
		refuse      bool
	}{
		{"sam", "same sample", false}, {"sam", "Ask SAM!", true}, {"al", "al", false}, {"ed", "ed", false}, {"sam", "<@123>", true},
	} {
		turn := toolTurn{guildID: placeGuildA, channelID: openA, authorID: "someone", messageID: "123", authorName: tc.name, scope: RecallScope{channels: []string{openA}}}
		tools := b.turnTools(withToolTurn(t.Context(), turn))
		got, err := tools.call(t.Context(), "request_create", fmt.Sprintf(`{"title":%q,"description":"description"}`, tc.title))
		if tc.refuse {
			if err == nil {
				t.Error(tc)
			}
			continue
		}
		if err != nil {
			t.Fatal(tc, err)
		}
		m := got.(map[string]any)
		if m["duplicate"] != true || m["status"] != "already_logged" || m["issue_key"] != "HOME-9" || m["request_id"] != int64(7) {
			t.Fatal(m)
		}
	}
}

func TestRequestTerminalFailures(t *testing.T) {
	for _, tc := range []struct {
		deny             bool
		tracker, discord int
		closed           bool
	}{
		{true, 0, 0, true}, {false, 404, 0, true}, {false, 500, 0, false}, {false, 0, 403, true}, {false, 0, 404, true}, {false, 0, 500, false},
	} {
		b := newTools(t).b
		f := &requestFake{sendErr: &HTTPError{Status: tc.discord}}
		if tc.deny {
			b.Config.Guilds[placeGuildA] = Guild{Channels: []string{"other"}}
		}
		c := testTracker(t, func(w http.ResponseWriter, r *http.Request) {
			if tc.deny {
				t.Error("called tracker for denied channel")
			}
			switch r.URL.Path {
			case "/projects/HOME":
				fmt.Fprint(w, frProject)
			case "/issues/42":
				if tc.tracker != 0 {
					w.WriteHeader(tc.tracker)
					return
				}
				fmt.Fprint(w, `{"columnId":2}`)
			case "/issues/42/feed":
				fmt.Fprint(w, `{"items":[]}`)
			default:
				t.Error(r.URL)
			}
		})
		b.FeatureRequests = &FeatureRequests{Store: f, Tracker: c, Project: "HOME"}
		err := b.followRequest(t.Context(), f, archive.FeatureRequest{GuildID: placeGuildA, ChannelID: openA, ThreadID: "saved", IssueID: 42})
		if (err == nil) != tc.closed || (f.state == "closed") != tc.closed || (tc.discord == 0 && f.dest != "") {
			t.Error(tc, err, f.state, f.dest)
		}
	}
}
