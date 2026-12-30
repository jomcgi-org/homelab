package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// fakeWeb answers each search with sources, or with one page, and keeps its query.
type fakeWeb struct {
	sources []WebSource
	queries []string
	results []int
	err     error
}

func (w *fakeWeb) Search(_ context.Context, query string, maxResults int) (WebSearchResult, error) {
	w.queries, w.results = append(w.queries, query), append(w.results, maxResults)
	if w.err != nil {
		return WebSearchResult{}, w.err
	}
	sources := w.sources
	if sources == nil {
		sources = []WebSource{{Title: "Herons", URL: "https://example.test/heron"}}
	}
	return WebSearchResult{Summary: "Herons nest in spring.", Sources: sources}, nil
}

// citation is one annotation of a response.
func citation(kind, link, title, content string) string {
	raw, _ := json.Marshal(map[string]any{"type": kind, "url_citation": map[string]any{
		"url": link, "title": title, "content": content, "start_index": 0, "end_index": 5,
	}})
	return string(raw)
}

// found is the response to a search.
func found(summary, usage string, citations ...string) string {
	text, _ := json.Marshal(summary)
	return `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":` + string(text) +
		`,"annotations":[` + strings.Join(citations, ",") + `]}}]` + usage + `}`
}

const searchUsage = `,"usage":{"prompt_tokens":2000,"completion_tokens":100,"cost":0.0072}`

func searchWithRecord(a *OpenRouterAgent, query string, n int) (WebSearchResult, *turnRecord, error) {
	record := &turnRecord{}
	out, err := a.Search(context.WithValue(context.Background(), turnRecordKey{}, record), query, n)
	return out, record, err
}

// invariant: HOME-2799-1
// invariant: HOME-2799-2
// invariant: HOME-2799-4
func TestASearchSendsOnlyItsQueryAndCountsItsCost(t *testing.T) {
	var got map[string]any
	a := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, found(" They nest in spring. ", searchUsage, citation("url_citation", "https://example.test/heron", "Herons", "In\n spring.")))
	})
	// The search does not use the tools or the prompt of the agent.
	a.Tools = &Bridge{Config: Config{OpenRouter: &OpenRouterConfig{Peers: true, WebSearch: true}}, WebSearch: &fakeWeb{}, Log: quiet}
	out, record, err := searchWithRecord(a, "when do herons nest", 5)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model": "qwen/qwen4-35b-a3b",
		"messages": []any{
			map[string]any{"role": "system", "content": webSearchPrompt},
			map[string]any{"role": "user", "content": "when do herons nest"},
		},
		"max_tokens": 1024.0,
		"reasoning":  map[string]any{"enabled": false},
		"provider": map[string]any{
			"only": []any{"primeintellect/flex"}, "allow_fallbacks": false, "data_collection": "deny",
		},
		"plugins": []any{map[string]any{"id": "web", "max_results": 5.0}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request = %v\nwant %v", got, want)
	}
	if out.Summary != "They nest in spring." || !reflect.DeepEqual(out.Sources, []WebSource{{"Herons", "https://example.test/heron", "In spring."}}) {
		t.Errorf("result %+v", out)
	}
	if record.costMicros != 7200 || record.costEstimated || record.inputTokens != 2000 || record.outputTokens != 100 || record.model != "qwen/qwen4-35b-a3b" {
		t.Errorf("record %+v", record)
	}
}

// A request without a search has no plugin.
func TestATurnItselfSearchesNothing(t *testing.T) {
	body, _ := json.Marshal(deployedModel.request("hi"))
	if strings.Contains(string(body), "plugins") {
		t.Errorf("request %s", body)
	}
}

func TestASearchKeepsWebPagesOnly(t *testing.T) {
	long := strings.Repeat("é", 5000)
	a := openRouterFixture(t, deployedModel, answers(200, found(long, searchUsage,
		citation("url_citation", "https://example.test/a", long, long),
		citation("url_citation", "https://example.test/a", "again", ""),
		citation("url_citation", "javascript:alert(1)", "script", ""),
		citation("url_citation", "data:text/html,x", "data", ""),
		citation("url_citation", "file:///etc/passwd", "file", ""),
		citation("url_citation", "ftp://example.test/a", "ftp", ""),
		citation("url_citation", "//example.test/a", "no scheme", ""),
		citation("url_citation", "https:///a", "no host", ""),
		citation("url_citation", "https://example.test/%zz", "broken", ""),
		citation("url_citation", "https://example.test/"+strings.Repeat("a", maxWebURL), "long", ""),
		citation("file", "https://example.test/file", "another kind", ""),
		`{"type":"url_citation"}`,
		citation("url_citation", "HTTP://example.test/b c", "plain", "text"),
		citation("url_citation", "https://example.test/c", "third", ""),
		citation("url_citation", "https://example.test/d", "over the limit", ""))))
	out, _, err := searchWithRecord(a, "herons", 3)
	if err != nil {
		t.Fatal(err)
	}
	var links []string
	for _, s := range out.Sources {
		links = append(links, s.URL)
	}
	if strings.Join(links, " ") != "https://example.test/a http://example.test/b%20c https://example.test/c" {
		t.Errorf("sources %q", links)
	}
	if n := utf8.RuneCountInString(out.Summary); n != maxWebSummary {
		t.Errorf("summary of %d characters", n)
	}
	if s := out.Sources[0]; utf8.RuneCountInString(s.Title) != maxWebTitle || utf8.RuneCountInString(s.Snippet) != maxWebSnippet {
		t.Errorf("title of %d characters, snippet of %d", utf8.RuneCountInString(s.Title), utf8.RuneCountInString(s.Snippet))
	}
	out, _, err = searchWithRecord(openRouterFixture(t, deployedModel, answers(200, says("Nothing."))), "herons", 5)
	if raw, _ := json.Marshal(out); err != nil || string(raw) != `{"summary":"Nothing.","sources":[]}` {
		t.Errorf("without a source: %s, %v", raw, err)
	}
	// The pages alone can answer.
	noText := `{"choices":[{"finish_reason":"length","message":{"content":null,"annotations":[` + citation("url_citation", "https://example.test/a", "a", "text") + `]}}]}`
	if out, _, err := searchWithRecord(openRouterFixture(t, deployedModel, answers(200, noText)), "herons", 5); err != nil || out.Summary != "" || len(out.Sources) != 1 {
		t.Errorf("without a summary: %+v, %v", out, err)
	}
}

// invariant: HOME-2799-2
func TestASearchWithoutACostCountsTheSearchFee(t *testing.T) {
	const answer = `"choices":[{"finish_reason":"stop","message":{"content":"ok"}}]`
	for name, c := range map[string]struct {
		status    int
		body      string
		n         int
		low, high int64
	}{
		"no usage":         {200, `{` + answer + `}`, 5, 20_000 + 184, 20_000 + 250},
		"fewer pages":      {200, `{` + answer + `}`, 2, 8_000 + 184, 8_000 + 250},
		"broken response":  {200, `{`, 5, 20_000 + 184, 20_000 + 250},
		"tokens, no cost":  {200, `{` + answer + `,"usage":{"prompt_tokens":1000,"completion_tokens":100}}`, 5, 20_000 + 48, 20_000 + 48},
		"too many pages":   {200, `{` + answer + `}`, 1000, 40_000 + 184, 40_000 + 250},
		"refused with 503": {503, `{}`, 5, 0, 0},
	} {
		_, record, _ := searchWithRecord(openRouterFixture(t, deployedModel, answers(c.status, c.body)), "herons", c.n)
		if record.costMicros < c.low || record.costMicros > c.high || record.costEstimated != (c.low > 0) {
			t.Errorf("%s: cost %d (estimated %t), want %d to %d", name, record.costMicros, record.costEstimated, c.low, c.high)
		}
	}
}

func TestAFailedSearchGivesAReasonAndNoText(t *testing.T) {
	message := func(s string) string { return `{"choices":[{"finish_reason":"stop","message":` + s + `}]}` }
	for name, c := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"credits":        {402, `{"error":{"code":402,"message":"` + leaked + `"}}`, FailCredits},
		"rate limit":     {429, `{"error":{"code":429,"message":"` + leaked + `"}}`, FailRateLimit},
		"engine down":    {502, leaked, FailUpstreamError},
		"refusal":        {200, message(`{"content":"` + leaked + `","refusal":"` + leaked + `","annotations":[` + citation("url_citation", "https://example.test/a", "a", "") + `]}`), FailPolicyBlock},
		"no answer":      {200, message(`{"content":""}`), FailUnknown},
		"error with 200": {200, `{"error":{"code":429,"message":"` + leaked + `"}}`, FailRateLimit},
	} {
		out, _, err := searchWithRecord(openRouterFixture(t, deployedModel, answers(c.status, c.body)), "herons", 5)
		if reason, _ := ClassifyFailure(err); err == nil || reason != c.want || strings.Contains(err.Error(), "quoted") || out.Summary != "" || out.Sources != nil {
			t.Errorf("%s: reason %s, error %v, result %+v; want %s", name, reason, err, out, c.want)
		}
	}
}

func queryArgs(query string) string {
	raw, _ := json.Marshal(map[string]string{"query": query})
	return string(raw)
}

// invariant: HOME-2799-4
func TestATurnSearchesTheWebAtMostThreeTimes(t *testing.T) {
	f := newTools(t)
	web := &fakeWeb{}
	f.b.Config.OpenRouter.WebSearch, f.b.WebSearch = true, web
	calls := [2]string{"web_search", queryArgs(" when do herons nest ")}
	sent := f.turn(t, openA, callsTools("", calls, [2]string{"web_search", queryArgs("?")}, calls), callsTools("", calls, calls, calls), says("In spring."))
	if len(sent) != 3 || len(web.queries) != 3 || web.queries[0] != "when do herons nest" || web.results[0] != 5 {
		t.Fatalf("%d calls of the model, searches %q for %v pages", len(sent), web.queries, web.results)
	}
	want := `{"summary":"Herons nest in spring.","sources":[{"title":"Herons","url":"https://example.test/heron"}],"note":"` + webNote + `"}`
	if got := sent[1].result(t, 3); got != want {
		t.Errorf("result %s, want %s", got, want)
	}
	// A wrong call uses none of the three.
	for i, want := range []string{"Herons nest", "at most 3 web searches", "at most 3 web searches"} {
		if got := sent[2].result(t, 7+i); !strings.Contains(got, want) {
			t.Errorf("second message, result %d: %s", i, got)
		}
	}
	// The next turn has its own three.
	f.turn(t, openA, callsTools("", calls), says("In spring."))
	if len(web.queries) != 4 {
		t.Errorf("%d searches", len(web.queries))
	}
	if strings.Contains(f.log.String(), "nest") {
		t.Errorf("the log holds a query: %s", f.log)
	}
}

func TestAWrongSearchReachesNoSearchEngine(t *testing.T) {
	f := newTools(t)
	web := &fakeWeb{}
	f.b.Config.OpenRouter.WebSearch, f.b.WebSearch = true, web
	for name, c := range map[string]struct{ args, want string }{
		"longest":         {queryArgs(strings.Repeat("é", 300)), ""},
		"no query":        {`{}`, "query is empty"},
		"blank":           {queryArgs(" \n "), "query is empty"},
		"too long":        {queryArgs(strings.Repeat("é", 301)), "over 300 characters"},
		"no word":         {queryArgs("?!"), "at least one word"},
		"two lines":       {queryArgs("a\nb"), "one line"},
		"control":         {queryArgs("a\x07b"), "not allowed"},
		"more arguments":  {`{"query":"a","max_results":50}`, "unknown field"},
		"reserved marker": {queryArgs(ReplyBlocked), "reserved marker"},
	} {
		web.queries = nil
		got := f.call(t, openA, "web_search", c.args)
		if refused := strings.Contains(got, `{"error":`); refused != (c.want != "") || !strings.Contains(got, c.want) || refused == (len(web.queries) == 1) {
			t.Errorf("%s: %s after %d searches", name, got, len(web.queries))
		}
	}
	web.err = errors.New("down")
	if got := f.call(t, openA, "web_search", queryArgs("herons")); got != `{"error":"`+errToolFailed.text+`"}` {
		t.Errorf("a failed search: %s", got)
	}
}

// The turn has a message, a memory and a place. A search has none of them, and
// its cost is a cost of the turn.
// invariant: HOME-2799-2
// invariant: HOME-2799-4
func TestASearchHasNothingOfItsTurn(t *testing.T) {
	f := newTools(t)
	searcher, searched := scriptedOpenRouter(t, f.b, found("In spring.", searchUsage))
	f.b.Config.OpenRouter.WebSearch, f.b.WebSearch = true, searcher
	sent := f.turn(t, openA, callsTools("", [2]string{"web_search", queryArgs("heron season")}), says("In spring."))
	if len(sent) != 2 || len(*searched) != 1 {
		t.Fatalf("%d calls and %d searches", len(sent), len(*searched))
	}
	if turn := string(sent[0].Messages[1].Content); !strings.Contains(turn, "hello") || !strings.Contains(turn, openA) || !strings.Contains(turn, "own") {
		t.Fatalf("the turn itself has no context: %s", turn)
	}
	s := (*searched)[0]
	system, _ := json.Marshal(webSearchPrompt)
	if len(s.Messages) != 2 || s.hasTools || s.Provider.DataCollection != "deny" || !jsonEqual(s.Messages[0].Content, system) || string(s.Messages[1].Content) != `"heron season"` {
		t.Errorf("the search sent %+v", s)
	}
	// Two calls of the turn at 10 and 20, and the search.
	if want := fmt.Sprintf("cost_micros=%d", 10+20+7200); !strings.Contains(f.log.String(), want) {
		t.Errorf("no %s in the log: %s", want, f.log)
	}
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// invariant: HOME-2799-4
func TestThePolicyTurnsOnWebSearch(t *testing.T) {
	const (
		off  = coreNames + pastNames + reminderNames
		on   = "memory_recall history_search web_search tools_enable" + pastNames + reminderNames
		runs = " research_start"
	)
	for name, c := range map[string]struct {
		channel string
		change  func(f *toolFixture)
		want    string
	}{
		"open":            {openA, nil, on + runs + peerNames},
		"private":         {closedA, nil, on + runs},
		"no channel ID":   {"", nil, "web_search"},
		"off":             {closedA, func(f *toolFixture) { f.b.Config.OpenRouter.WebSearch = false }, off},
		"no search agent": {closedA, func(f *toolFixture) { f.b.WebSearch = nil }, off},
		"no researcher":   {closedA, func(f *toolFixture) { f.b.Researcher = nil }, on},
	} {
		f := newTools(t)
		f.b.Config.OpenRouter.WebSearch, f.b.WebSearch, f.b.Researcher = true, &fakeWeb{}, &fakeResearcher{}
		if c.change != nil {
			c.change(f)
		}
		sent := f.turn(t, c.channel, says("done"))
		if got := sent[0].allTools(t); len(sent) != 1 || got != c.want {
			t.Errorf("%s: tools %q, want %q", name, got, c.want)
		}
		for _, tool := range sent[0].Tools {
			if tool.Function.Description == "" || !json.Valid(tool.Function.Parameters) {
				t.Errorf("%s: tool %+v", name, tool)
			}
		}
	}
	const policy = `{"guilds":{"1":{}},"userLimit":{"count":5,"window":"10m"},"guildLimit":{"count":30,"window":"1h"},"globalLimit":{"count":200,"window":"24h"},
		"openrouter":{"model":"m","systemPrompt":"s"%s}}`
	for more, want := range map[string]bool{"": false, `,"webSearch":false`: false, `,"webSearch":true`: true} {
		if c, err := ParsePolicy([]byte(fmt.Sprintf(policy, more))); err != nil || c.OpenRouter.WebSearch != want {
			t.Errorf("%q: %+v, %v", more, c.OpenRouter, err)
		}
	}
}
