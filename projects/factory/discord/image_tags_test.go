package discord

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/factory/discord/archive"
	"github.com/jomcgi/homelab/projects/factory/discord/artifacts"
)

const taggedAnswer = `{"summary":"A tabby by a sign","ocr_text":"Pier 9","tags":["animals/cats/tabby","places/sea"]}`

func TestImageTagTaxonomy(t *testing.T) {
	if v := parseImageTags(taggedAnswer); v == nil || !slices.Equal(v.Tags, []string{"animals/cats/tabby", "places/sea"}) {
		t.Fatalf("valid paths refused: %+v", v)
	}
	const template = `{"summary":"A cat","ocr_text":"","tags":[%s]}`
	if parseImageTags(fmt.Sprintf(template, `"animals/cats","objects/road-sign","places/pier/9","weather/fog"`)) == nil {
		t.Error("four paths or empty OCR refused")
	}
	for _, tags := range []string{
		``, `"animals"`, `"invented/cats"`, `"animals/Cats"`, `"animals/"`, `"animals//cat"`,
		`"animals/cats/tabby/collar"`, `"animals/../cat"`, `"animals/big cats"`, `"animals/-cat"`,
		`"animals/big--cat"`, `"animals/cats","animals/cats"`, `"animals/` + strings.Repeat("a", 33) + `"`,
		`"animals/cats","animals/dogs","food/cake","people/group","other/thing"`,
	} {
		if parseImageTags(fmt.Sprintf(template, tags)) != nil {
			t.Errorf("accepted tags [%s]", tags)
		}
	}
	for _, text := range []string{
		taggedAnswer + "{}",
		`{"summary":"cat","tags":["animals/cats"]}`,
		`{"summary":"cat","ocr_text":null,"tags":["animals/cats"]}`,
		`{"summary":"cat","ocr_text":"","tags":["animals/cats"],"extra":1}`,
		strings.Replace(taggedAnswer, "A tabby by a sign", " ", 1),
		strings.Replace(taggedAnswer, "A tabby by a sign", strings.Repeat("s", 301), 1),
		strings.Replace(taggedAnswer, "Pier 9", strings.Repeat("o", 4097), 1),
		strings.Replace(taggedAnswer, "A tabby by a sign", `\u200d`, 1),
	} {
		if parseImageTags(text) != nil {
			t.Error("accepted an invalid classification")
		}
	}
}

func TestImageTagsKeepCleanedText(t *testing.T) {
	for raw, want := range map[string]string{
		`Pier\u0000`:             "Pier",
		`Family 👩\u200d👩\u200d👧`: "Family 👩👩👧",
	} {
		text := strings.Replace(taggedAnswer, "Pier 9", raw, 1)
		text = strings.Replace(text, "A tabby", `A\u200d tabby`, 1)
		got := parseImageTags(text)
		if got == nil || got.OCRText != want || got.Summary != "A tabby by a sign" || len(got.Tags) != 2 {
			t.Errorf("cleaned classification for %q = %+v", raw, got)
		}
	}
}

type tagStore struct {
	claim                      archive.ImageTagClaim
	channels                   []string
	claims, finishes, releases int
	limit, hold, cost          int64
	result                     *archive.ImageTags
	current                    func() bool
	claimErr, finishErr        error
}

func (s *tagStore) ClaimImageTag(_ context.Context, channels []string, limit, hold int64) (archive.ImageTagClaim, error) {
	s.claims++
	s.channels, s.limit, s.hold = channels, limit, hold
	return s.claim, s.claimErr
}

func (s *tagStore) ImageTagCurrent(context.Context, archive.ImageTagClaim) (bool, error) {
	return s.current == nil || s.current(), nil
}

func (s *tagStore) ReleaseImageTag(_ context.Context, c archive.ImageTagClaim) error {
	if c != s.claim {
		return errors.New("wrong claim")
	}
	s.releases++
	return nil
}

func (s *tagStore) FinishImageTag(_ context.Context, c archive.ImageTagClaim, result *archive.ImageTags, cost int64) (bool, error) {
	if c != s.claim {
		return false, errors.New("wrong claim")
	}
	s.finishes++
	s.result, s.cost = result, cost
	return s.finishErr == nil, s.finishErr
}

func tagFixture(t *testing.T) (*Archiver, *testImageStore, *tagStore, *bytes.Buffer) {
	t.Helper()
	a, bucket, _ := testImageIndex(t)
	logs := &bytes.Buffer{}
	a.Log = slog.New(slog.NewTextHandler(logs, nil))
	i := archive.ImageRecord{ID: 1, GuildID: placeGuildA, ChannelID: openA, Caption: "Secret caption", ObjectKey: "stored.jpg"}
	bucket.rows = []archive.ImageRecord{i}
	data, _, _ := displayJPEG(pngOf(t, 8, 8))
	bucket.objects[i.ObjectKey] = TurnImage{Data: data}
	store := &tagStore{claim: archive.ImageTagClaim{
		ID: i.ID, GuildID: i.GuildID, ChannelID: i.ChannelID, ObjectKey: i.ObjectKey, Attempt: 1,
	}}
	return a, bucket, store, logs
}

// invariant: HOME-2799-1
func TestImageTaggerSendsOnlyTheDisplayCopyToThePinnedProvider(t *testing.T) {
	a, bucket, store, logs := tagFixture(t)
	data := bucket.objects[store.claim.ObjectKey].Data
	agent := openRouterFixture(t, OpenRouterConfig{Model: "other", SystemPrompt: "chat"}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model          string
			Provider       map[string]any
			Messages       []openRouterMessage
			Tools, Plugins json.RawMessage
			Format         struct {
				Type   string
				Schema struct {
					Strict bool
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return
		}
		want := map[string]any{"only": []any{"primeintellect/flex"}, "allow_fallbacks": false, "data_collection": "deny",
			"max_price": map[string]any{"prompt": 0.03, "completion": 0.18}}
		if req.Model != "qwen/qwen4-35b-a3b" || !reflect.DeepEqual(req.Provider, want) || req.Tools != nil || req.Plugins != nil ||
			req.Format.Type != "json_schema" || !req.Format.Schema.Strict || len(req.Messages) != 2 {
			t.Errorf("wrong model, routing or schema: %+v", req)
		}
		if bytes.Contains(body, []byte(bucket.rows[0].Caption)) || bytes.Contains(body, []byte("stored.jpg")) ||
			!bytes.Contains(body, []byte("data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(data))) {
			t.Error("request needs the stored JPEG without the caption or key")
		}
		var maximum turnRecord
		request := imageTagRequest(data)
		maximum.unknownCost(request, request.unknownInputTokens(len(body)))
		if maximum.costMicros > imageTagHold() {
			t.Errorf("maximum call cost %d exceeds hold %d", maximum.costMicros, imageTagHold())
		}
		fmt.Fprintf(w, `{"usage":{"cost":0.0000223},"choices":[{"finish_reason":"stop","message":{"content":%q}}]}`, taggedAnswer)
	})
	a.tagNextImage(t.Context(), store, agent)
	want := &archive.ImageTags{Summary: "A tabby by a sign", OCRText: "Pier 9", Tags: []string{"animals/cats/tabby", "places/sea"}}
	if store.finishes != 1 || !reflect.DeepEqual(store.result, want) || store.cost != 23 || store.limit != 100_000 || store.hold != imageTagHold() || store.hold > store.limit {
		t.Fatalf("classification or cost: %+v", store)
	}
	if logs.Len() != 0 {
		t.Errorf("unexpected logs: %s", logs)
	}
}

func TestImageTagFailuresDoNotLogContentOrLoseCharges(t *testing.T) {
	const sensitive = "Secret caption Pier 9 A tabby by a sign"
	for _, tc := range []struct {
		stage    string
		response string
		cost     int64
	}{
		{"download", "", 0},
		{"claim", "", 0},
		{"classify", fmt.Sprintf(`{"usage":{"cost":0.00002},"choices":[{"finish_reason":"stop","message":{"content":%q}}]}`, sensitive), 20},
		{"classify", fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"refusal":%q,"content":%q}}]}`, sensitive, taggedAnswer), imageTagHold()},
		{"classify", fmt.Sprintf(`{"usage":{"cost":0.00002},"error":{"message":%q}}`, sensitive), 20},
		{"classify", `{"usage":{"cost":0.000001},"choices":"invalid"}`, imageTagHold()},
		{"finish", fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"content":%q}}]}`, taggedAnswer), imageTagHold()},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			a, bucket, store, logs := tagFixture(t)
			switch tc.stage {
			case "download":
				bucket.getErr = fmt.Errorf("%s: %w", sensitive, artifacts.ErrNotFound)
			case "claim":
				store.claimErr = errors.New(sensitive)
			case "finish":
				store.finishErr = errors.New(sensitive)
			}
			agent := openRouterFixture(t, deployedModel, answers(200, tc.response))
			a.tagNextImage(t.Context(), store, agent)
			if !strings.Contains(logs.String(), "stage="+tc.stage) {
				t.Errorf("missing failure stage: %s", logs)
			}
			for _, text := range []string{"Secret caption", "Pier 9", "A tabby", "animals/cats", testKey} {
				if strings.Contains(logs.String(), text) {
					t.Error("logged untrusted text or a credential")
				}
			}
			if store.releases != 0 || (store.result != nil) != (tc.stage == "finish") || store.cost != tc.cost ||
				(tc.stage != "claim" && store.finishes != 1) {
				t.Errorf("unexpected result or cost: %+v", store)
			}
		})
	}
}

func TestImageTagRejectionsUseTheLastTryWithoutBackoff(t *testing.T) {
	const sensitive = "Secret caption Pier 9"
	const moderated = `{"error":{"code":403,"metadata":{"reasons":["blocked"],"flagged_input":"` + sensitive + `"}}}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"bad image", 400, `{"error":{"code":400,"message":"` + sensitive + `"}}`},
		{"moderation", 403, moderated},
		{"too large", 413, sensitive},
		{"unprocessable", 422, ""},
		{"bad image in 200", 200, `{"error":{"code":"400"}}`},
		{"moderation in 200", 200, moderated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, store, logs := tagFixture(t)
			store.claim.Attempt = 3
			agent := openRouterFixture(t, deployedModel, answers(tc.status, tc.body))
			if a.tagNextImage(t.Context(), store, agent) {
				t.Error("a rejected image delayed unrelated claims")
			}
			if store.finishes != 1 || store.releases != 0 || store.result != nil || store.cost != 0 {
				t.Errorf("expected one failed attempt with no charge: %+v", store)
			}
			if !strings.Contains(logs.String(), "stage=classify") || strings.Contains(logs.String(), sensitive) {
				t.Error("unsafe or missing failure log")
			}
		})
	}
}

func TestImageTagServiceFailuresReleaseTheClaimAndBackOff(t *testing.T) {
	const sensitive = "Secret caption Pier 9"
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"garage", 0}, {"unsent", 0}, {"key", 401}, {"credits", 402},
		{"permission", 403}, {"timeout", 408}, {"limited", 429},
		{"provider", 503}, {"gateway timeout", 504}, {"error in 200", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, bucket, store, logs := tagFixture(t)
			store.claim.Attempt = 3
			agent := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 0 {
					t.Error("unexpected provider call")
					return
				}
				w.WriteHeader(tc.status)
				code := tc.status
				if code == http.StatusOK {
					code = http.StatusTooManyRequests
				}
				fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, code, sensitive)
			})
			switch tc.name {
			case "garage":
				bucket.getErr = errors.New(sensitive)
			case "unsent":
				closed := httptest.NewServer(http.NotFoundHandler())
				closed.Close()
				agent.BaseURL = closed.URL
			}
			if !a.tagNextImage(t.Context(), store, agent) || store.releases != 1 || store.finishes != 0 {
				t.Fatalf("expected backoff and one release: %+v", store)
			}
			if logs.Len() == 0 || strings.Contains(logs.String(), sensitive) {
				t.Errorf("unsafe or missing failure log: %q", logs)
			}
		})
	}
}

func TestImageTaggerKeepsTheHoldWhenTheResponseIsLost(t *testing.T) {
	a, _, store, _ := tagFixture(t)
	agent := openRouterFixture(t, deployedModel, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler) // The provider received the image but sent no response.
	})
	a.tagNextImage(t.Context(), store, agent)
	if store.releases != 0 || store.finishes != 1 || store.result != nil || store.cost != imageTagHold() {
		t.Fatalf("unconfirmed charge was lost: %+v", store)
	}
}

func TestImageTaggerSlowsDownDuringAnOutage(t *testing.T) {
	a, bucket, store, _ := tagFixture(t)
	bucket.getErr = errors.New("Garage unavailable")
	agent := openRouterFixture(t, deployedModel, answers(500, ""))
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go a.RunImageTagger(ctx, store, agent)
		for n, delay := range []int{1, 2, 4, 8, 15, 15} {
			time.Sleep(time.Duration(delay)*time.Minute - time.Nanosecond)
			synctest.Wait()
			if store.releases != n+1 || store.finishes != 0 {
				t.Fatalf("after outage %d: %+v", n+1, store)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
		}
		// No work on the next poll restores the normal interval.
		store.claim = archive.ImageTagClaim{}
		time.Sleep(15*time.Minute + imageTagInterval)
		synctest.Wait()
		if store.claims != 9 {
			t.Errorf("expected 7 outages and 2 idle polls, got %d claims", store.claims)
		}
	})
}

// invariant: HOME-2580-2
// invariant: HOME-2526-1
func TestImageTaggerRechecksAccessBeforeSending(t *testing.T) {
	agent := openRouterFixture(t, deployedModel, func(w http.ResponseWriter, _ *http.Request) { t.Error("image left the bridge") })
	for _, stage := range []string{"private", "operator", "disconnected", "deleted", "budget"} {
		t.Run(stage, func(t *testing.T) {
			a, bucket, store, _ := tagFixture(t)
			switch stage {
			case "private":
				store.claim.ChannelID = closedA
			case "operator":
				a.Config.Operator = Operator{Guild: placeGuildA, Channels: []string{openA}}
			case "disconnected":
				store.current = func() bool { a.Places.disconnected(); return true }
			case "deleted":
				store.current = func() bool { return false }
			case "budget":
				store.claim = archive.ImageTagClaim{}
			}
			if a.tagNextImage(t.Context(), store, agent) {
				t.Error("a skipped image delayed unrelated claims")
			}
			if stage != "budget" && store.releases != 1 {
				t.Error("a skipped image consumed a try")
			}
			if store.result != nil || store.cost != 0 || slices.Contains(store.channels, closedA) ||
				slices.Contains(store.channels, privThreadA) || !slices.Contains(store.channels, openA2) ||
				stage == "operator" && (slices.Contains(store.channels, openA) || slices.Contains(store.channels, threadA)) {
				t.Errorf("unexpected claim or result: %+v", store)
			}
			if stage != "disconnected" && stage != "deleted" && bucket.gets != 0 {
				t.Error("unexpected Garage GET")
			}
		})
	}
}

func TestImageTaggerWaitsBetweenClaims(t *testing.T) {
	a, _, store, _ := tagFixture(t)
	store.claim = archive.ImageTagClaim{}
	agent := openRouterFixture(t, deployedModel, answers(500, ""))
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go a.RunImageTagger(ctx, store, agent)
		time.Sleep(2*imageTagInterval - time.Nanosecond)
		synctest.Wait()
		if store.claims != 2 {
			t.Errorf("got %d claims before the third interval", store.claims)
		}
	})
}
