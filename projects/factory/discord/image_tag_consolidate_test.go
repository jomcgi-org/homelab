package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
)

func TestParseTagMerges(t *testing.T) {
	known := map[string]bool{}
	for _, tag := range []string{"animals/cat", "animals/cats", "animals/cats/tabby", "animals/kittens", "food/ramen"} {
		known[tag] = true
	}
	answer := func(pairs ...string) string {
		var merges []string
		for i := 0; i < len(pairs); i += 2 {
			merges = append(merges, fmt.Sprintf(`{"from":%q,"to":%q}`, pairs[i], pairs[i+1]))
		}
		return `{"merges":[` + strings.Join(merges, ",") + `]}`
	}
	for name, tc := range map[string]struct {
		text string
		want map[string]string
	}{
		"nothing to merge": {answer(), map[string]string{}},
		"new tag":          {answer("food/ramen", "food/noodles"), map[string]string{"food/ramen": "food/noodles"}},
		"legacy and plural": {
			answer("animals/cats/tabby", "animals/cats", "animals/cat", "animals/cats"),
			map[string]string{"animals/cats/tabby": "animals/cats", "animals/cat": "animals/cats"},
		},
		"chain": {
			answer("animals/cats/tabby", "animals/kittens", "animals/kittens", "animals/cat", "animals/cat", "animals/cats"),
			map[string]string{"animals/cats/tabby": "animals/cats", "animals/kittens": "animals/cats", "animals/cat": "animals/cats"},
		},
	} {
		if got := parseTagMerges(tc.text, known); got == nil || !maps.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
	// One bad entry refuses the whole answer, including its valid entry.
	valid := []string{"food/ramen", "food/noodles"}
	for name, text := range map[string]string{
		"empty":          "",
		"no merges":      `{}`,
		"null":           `{"merges":null}`,
		"extra field":    `{"merges":[],"note":"x"}`,
		"extra text":     answer(valid...) + "{}",
		"missing to":     `{"merges":[{"from":"animals/cat"}]}`,
		"unknown from":   answer(append(valid, "animals/dog", "animals/dogs")...),
		"same tag":       answer(append(valid, "animals/cat", "animals/cat")...),
		"repeated from":  answer(append(valid, "animals/cat", "animals/cats", "animals/cat", "animals/kittens")...),
		"other category": answer(append(valid, "animals/cat", "food/cats")...),
		"three segments": answer(append(valid, "animals/cat", "animals/cats/tabby")...),
		"only category":  answer(append(valid, "animals/cat", "animals")...),
		"bad characters": answer(append(valid, "animals/cat", "animals/Big Cats")...),
		"long segment":   answer(append(valid, "animals/cat", "animals/"+strings.Repeat("a", 33))...),
		"cycle":          answer(append(valid, "animals/cat", "animals/cats", "animals/cats", "animals/cat")...),
		"into a cycle": answer(append(valid, "animals/cats/tabby", "animals/cat", "animals/cat", "animals/cats",
			"animals/cats", "animals/kittens", "animals/kittens", "animals/cat")...),
	} {
		if got := parseTagMerges(text, known); got != nil {
			t.Errorf("%s: accepted %v", name, got)
		}
	}
}

const mergedAnswer = `{"merges":[{"from":"animals/cat","to":"animals/cats"}]}`

func mergeFixture(t *testing.T) (*Archiver, *tagStore, fmt.Stringer) {
	t.Helper()
	a, _, store, logs := tagFixture(t)
	store.claim = archive.ImageTagClaim{}
	store.mergeDue = map[string]bool{placeGuildA: true}
	store.counts = []archive.TagCount{{Tag: "animals/cats", Count: 9}, {Tag: "animals/cat", Count: 2}, {Tag: "not a tag", Count: 1}}
	return a, store, logs
}

func completion(reason, content string) string {
	return fmt.Sprintf(`{"usage":{"cost":0.00004},"choices":[{"finish_reason":%q,"message":{"content":%q}}]}`, reason, content)
}

// invariant: HOME-2799-1
func TestImageTagMergeUsesThePinnedProviderAndTheSharedBudget(t *testing.T) {
	a, store, logs := mergeFixture(t)
	calls := 0
	agent := openRouterFixture(t, OpenRouterConfig{Model: "other", SystemPrompt: "chat"}, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			Model          string
			Provider       map[string]any
			Messages       []openRouterMessage
			Reasoning      map[string]any
			Tools, Plugins json.RawMessage
			Format         struct {
				Schema struct {
					Strict bool
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		want := map[string]any{
			"only": []any{"primeintellect/flex"}, "allow_fallbacks": false, "data_collection": "deny",
			"max_price": map[string]any{"prompt": 0.03, "completion": 0.18},
		}
		if req.Model != "qwen/qwen4-35b-a3b" || !reflect.DeepEqual(req.Provider, want) || req.Tools != nil || req.Plugins != nil ||
			req.Reasoning["enabled"] != false || !req.Format.Schema.Strict || len(req.Messages) != 2 {
			t.Errorf("wrong model, routing or schema: %+v", req)
		} else if req.Messages[1].Content != "animals/cats 9\nanimals/cat 2\n" {
			t.Errorf("wrong tag list: %q", req.Messages[1].Content)
		}
		fmt.Fprint(w, completion("stop", mergedAnswer))
	})
	if called, unavailable := a.mergeNextImageTags(t.Context(), store, agent); !called || unavailable {
		t.Fatalf("called %t, unavailable %t", called, unavailable)
	}
	if len(store.merges) != 1 || store.merges[0].guild != placeGuildA ||
		!maps.Equal(store.merges[0].pairs, map[string]string{"animals/cat": "animals/cats"}) {
		t.Fatalf("merges: %+v", store.merges)
	}
	for _, channels := range [][]string{store.countChannels, store.merges[0].channels} {
		if !slices.Contains(channels, openA) || slices.Contains(channels, closedA) || slices.Contains(channels, privThreadA) || slices.Contains(channels, openB) {
			t.Errorf("merge scope: %q", channels)
		}
	}
	if store.limit != imageTagDailyMicros || store.mergeHold != imageTagMergeHold() || store.mergeCost != 40 ||
		store.mergeClaims != 1 || store.mergeFinishes != 1 || store.mergeReleases != 0 {
		t.Errorf("budget or daily claim: %+v", store)
	}
	if text := logs.String(); !strings.Contains(text, "images=2") || strings.Contains(text, "animals") {
		t.Errorf("logs: %s", text)
	}
	if called, _ := a.mergeNextImageTags(t.Context(), store, agent); called || calls != 1 {
		t.Errorf("repeated the daily pass: %d calls", calls)
	}
}

func TestImageTagMergeFailuresAccountForTheCallAndTheDay(t *testing.T) {
	const sensitive = "animals/secret"
	hold := imageTagMergeHold()
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		cost        int64
		done        bool
		unavailable bool
	}{
		{"invalid answer", 200, completion("stop", sensitive), 40, true, false},
		{"other category", 200, completion("stop", `{"merges":[{"from":"animals/cat","to":"food/cats"}]}`), 40, true, false},
		{"cut off", 200, completion("length", mergedAnswer), 40, true, false},
		{"lost bill", 200, `{"choices":[{"finish_reason":"length","message":{}}]}`, hold, true, false},
		{"refused request", 400, sensitive, 0, true, false},
		{"limited", 429, sensitive, 0, false, true},
		{"provider", 503, sensitive, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, store, logs := mergeFixture(t)
			agent := openRouterFixture(t, deployedModel, answers(tc.status, tc.body))
			called, unavailable := a.mergeNextImageTags(t.Context(), store, agent)
			if !called || unavailable != tc.unavailable || len(store.merges) != 0 {
				t.Errorf("called %t, unavailable %t, merges %+v", called, unavailable, store.merges)
			}
			finishes, releases := 0, 1
			if tc.done {
				finishes, releases = 1, 0
			}
			if store.mergeFinishes != finishes || store.mergeReleases != releases || store.mergeCost != tc.cost {
				t.Errorf("finished %d with %d, released %d", store.mergeFinishes, store.mergeCost, store.mergeReleases)
			}
			if text := logs.String(); !strings.Contains(text, "stage=classify") || strings.Contains(text, "secret") || strings.Contains(text, "cats") {
				t.Errorf("unsafe or missing failure log: %s", text)
			}
		})
	}
	t.Run("database", func(t *testing.T) {
		a, store, logs := mergeFixture(t)
		store.mergeErr = errors.New(sensitive)
		agent := openRouterFixture(t, deployedModel, answers(200, completion("stop", mergedAnswer)))
		if _, unavailable := a.mergeNextImageTags(t.Context(), store, agent); !unavailable || store.mergeCost != 40 || store.mergeFinishes != 1 {
			t.Errorf("unavailable %t: %+v", unavailable, store)
		}
		if text := logs.String(); !strings.Contains(text, "stage=save") || strings.Contains(text, "secret") {
			t.Errorf("unsafe or missing failure log: %s", text)
		}
	})
}

func TestImageTagMergeSkipsTheModel(t *testing.T) {
	agent := openRouterFixture(t, deployedModel, func(http.ResponseWriter, *http.Request) { t.Error("unexpected provider call") })
	one := []archive.TagCount{{Tag: "animals/cats", Count: 9}, {Tag: "food/ramen", Count: 2}}
	for _, tc := range []struct {
		name               string
		change             func(*Archiver, *tagStore)
		claimed, done      int
		unavailable, retry bool
	}{
		{"not due", func(_ *Archiver, s *tagStore) { s.mergeDue = nil }, 0, 0, false, false},
		{"no candidates", func(_ *Archiver, s *tagStore) { s.counts = one }, 0, 1, false, false},
		{"no tags", func(_ *Archiver, s *tagStore) { s.counts = nil }, 0, 1, false, false},
		{"no room or another claim", func(_ *Archiver, s *tagStore) { s.taken = true }, 0, 0, false, true},
		// The UTC day can end after the claim. The next pass claims the new day.
		{"claim expired", func(_ *Archiver, s *tagStore) { s.mergeCurrent = func() bool { return false } }, 1, 0, false, true},
		{"count failed", func(_ *Archiver, s *tagStore) { s.countErr = errors.New("down") }, 0, 0, true, true},
		{"no gateway", func(a *Archiver, _ *tagStore) { a.Places.disconnected() }, 0, 0, false, true},
		{"server not archived", func(a *Archiver, _ *tagStore) { a.Config.Guilds[placeGuildA] = Guild{} }, 0, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, store, _ := mergeFixture(t)
			tc.change(a, store)
			called, unavailable := a.mergeNextImageTags(t.Context(), store, agent)
			if called || unavailable != tc.unavailable || store.mergeClaims != tc.claimed || store.mergeReleases != tc.claimed ||
				store.mergeFinishes != 0 || len(store.marked) != tc.done || store.mergeDue[placeGuildA] != tc.retry || len(store.merges) != 0 {
				t.Errorf("called %t, unavailable %t: %+v", called, unavailable, store)
			}
		})
	}
	if !hasTagMergeCandidates([]archive.TagCount{{Tag: "animals/cats/tabby", Count: 1}}) {
		t.Error("one legacy tag needs a pass")
	}
}

// closingStore closes the gateway session while the pass reads the tags.
type closingStore struct {
	*tagStore
	places *Places
}

func (s closingStore) ImageTagCounts(ctx context.Context, guildID string, channels []string, limit int) ([]archive.TagCount, error) {
	s.places.disconnected()
	return s.tagStore.ImageTagCounts(ctx, guildID, channels, limit)
}

// invariant: HOME-2580-2
func TestImageTagMergeRechecksOpenChannels(t *testing.T) {
	t.Run("before the call", func(t *testing.T) {
		a, store, _ := mergeFixture(t)
		agent := openRouterFixture(t, deployedModel, func(http.ResponseWriter, *http.Request) { t.Error("tags left the bridge") })
		if called, _ := a.mergeNextImageTags(t.Context(), closingStore{store, a.Places}, agent); called || store.mergeClaims != 0 || len(store.marked) != 0 {
			t.Errorf("called %t: %+v", called, store)
		}
	})
	t.Run("after the claim", func(t *testing.T) {
		a, store, _ := mergeFixture(t)
		store.mergeCurrent = func() bool { a.Places.disconnected(); return true }
		agent := openRouterFixture(t, deployedModel, func(http.ResponseWriter, *http.Request) { t.Error("tags left the bridge") })
		if called, _ := a.mergeNextImageTags(t.Context(), store, agent); called || store.mergeReleases != 1 || store.mergeFinishes != 0 {
			t.Errorf("called %t: %+v", called, store)
		}
	})
	t.Run("before the update", func(t *testing.T) {
		a, store, _ := mergeFixture(t)
		agent := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, _ *http.Request) {
			a.Places.Apply("CHANNEL_DELETE", json.RawMessage(`{"id":"`+openA2+`","guild_id":"`+placeGuildA+`"}`))
			fmt.Fprint(w, completion("stop", mergedAnswer))
		})
		if called, _ := a.mergeNextImageTags(t.Context(), store, agent); !called || len(store.merges) != 0 || store.mergeCost != 40 || store.mergeFinishes != 1 {
			t.Errorf("called %t: %+v", called, store)
		}
	})
}

// runMerges starts the worker with one merge due. Each request gets the status
// that the test sets.
func runMerges(t *testing.T, status *int, test func(*testing.T, *tagStore)) {
	t.Helper()
	a, store, _ := mergeFixture(t)
	agent := openRouterFixture(t, deployedModel, nil)
	agent.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.WriteHeader(*status)
		_, _ = w.WriteString(completion("stop", mergedAnswer))
		return w.Result(), nil
	})}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go a.RunImageTagger(ctx, store, agent)
		synctest.Wait()
		test(t, store)
	})
}

// A merge takes the place of one image request. A failed merge does not delay
// the images.
func TestImageTaggerSchedulesMerges(t *testing.T) {
	for _, tc := range []struct{ status, merges int }{{200, 1}, {503, 0}} {
		runMerges(t, &tc.status, func(t *testing.T, store *tagStore) {
			if store.mergeClaims != 1 || store.claims != 0 || len(store.merges) != tc.merges {
				t.Errorf("HTTP %d: first step: %+v", tc.status, store)
			}
			time.Sleep(imageTagInterval)
			synctest.Wait()
			if store.mergeClaims != 1 || store.claims != 1 {
				t.Errorf("HTTP %d: second step: %+v", tc.status, store)
			}
		})
	}
}

// The polls of an empty image queue must not shorten the backoff of merges.
func TestImageTagMergeOutagesBackOffWhileTheImageQueueIsEmpty(t *testing.T) {
	status := http.StatusServiceUnavailable
	runMerges(t, &status, func(t *testing.T, store *tagStore) {
		expect := func(when string, claims int) {
			t.Helper()
			synctest.Wait()
			if store.mergeClaims != claims {
				t.Fatalf("%s: %d merge requests, want %d", when, store.mergeClaims, claims)
			}
		}
		claims := 1
		for _, minutes := range []int{1, 2, 4, 8, 15, 15} {
			time.Sleep(time.Duration(minutes)*time.Minute - time.Nanosecond)
			expect(fmt.Sprintf("before %d minutes", minutes), claims)
			time.Sleep(time.Nanosecond)
			claims++
			expect(fmt.Sprintf("after %d minutes", minutes), claims)
		}
		if polls := int(45 * time.Minute / imageTagInterval); store.claims < polls-claims {
			t.Errorf("merge outages delayed the images: %d polls", store.claims)
		}
		// One good request restores the first delay.
		status = http.StatusOK
		time.Sleep(15 * time.Minute)
		claims++
		expect("recovery", claims)
		if len(store.merges) != 1 {
			t.Fatalf("no merge after recovery: %+v", store)
		}
		status = http.StatusServiceUnavailable
		store.mergeDue[placeGuildA] = true
		time.Sleep(imageTagInterval)
		claims++
		expect("next outage", claims)
		time.Sleep(time.Minute)
		claims++
		expect("first delay", claims)
	})
}
