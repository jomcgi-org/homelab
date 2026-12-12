package semgreptriage

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

func TestIgnoreSendsOneFindingAndConfirmsIt(t *testing.T) {
	var sent map[string]any
	client := Client(roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != Base+"/org/triage" || r.Header.Get("Authorization") != "Bearer k" {
			t.Fatalf("request %s %s", r.Method, r.URL)
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		return reply(200, `{"num_triaged":1,"triaged_issues":[42]}`), nil
	}))
	ids, ok := Ignore(context.Background(), client, "k", "org", "sca", 42, "false_positive", "no call path")
	if !ok || len(ids) != 1 || ids[0] != 42 {
		t.Fatalf("Ignore = %v %v", ids, ok)
	}
	if sent["issue_type"] != "sca" || sent["new_triage_state"] != "ignored" || sent["new_triage_reason"] != "false_positive" || sent["new_note"] != "no call path" || sent["limit"] != float64(1) {
		t.Fatalf("body %v", sent)
	}
}

func TestIgnoreSendsASecretsFinding(t *testing.T) {
	var sent map[string]any
	client := Client(roundTrip(func(r *http.Request) (*http.Response, error) {
		_ = json.NewDecoder(r.Body).Decode(&sent)
		return reply(200, `{"num_triaged":1,"triaged_issues":[691234]}`), nil
	}))
	if _, ok := IgnoreIncluding(context.Background(), client, "k", "org", "secrets", 691234, "false_positive", "test fixture"); !ok {
		t.Fatal("not confirmed")
	}
	if sent["issue_type"] != "secrets" || sent["issue_ids"].([]any)[0] != float64(691234) {
		t.Fatalf("body %v", sent)
	}
}

func TestIgnoreRefusesWideOrFailedUpdates(t *testing.T) {
	for name, body := range map[string]string{
		"two":   `{"num_triaged":2,"triaged_issues":[42,43]}`,
		"other": `{"num_triaged":1,"triaged_issues":[43]}`,
		"bad":   `not json`,
	} {
		client := Client(roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, body), nil }))
		if _, ok := Ignore(context.Background(), client, "k", "org", "sast", 42, "false_positive", "n"); ok {
			t.Errorf("%s: confirmed", name)
		}
	}
	client := Client(roundTrip(func(*http.Request) (*http.Response, error) { return reply(500, `{}`), nil }))
	if _, ok := Ignore(context.Background(), client, "k", "org", "sast", 42, "false_positive", "n"); ok {
		t.Error("500 confirmed")
	}
	if _, ok := Ignore(context.Background(), client, "k", "org", "dependabot", 42, "false_positive", "n"); ok {
		t.Error("unsupported issue type confirmed")
	}
}

func TestIgnoreIncludingAcceptsOtherBranchCopies(t *testing.T) {
	for body, want := range map[string]bool{
		`{"num_triaged":3,"triaged_issues":[7,42,9]}`: true,
		`{"num_triaged":1,"triaged_issues":[42]}`:     true,
		`{"num_triaged":2,"triaged_issues":[7,9]}`:    false,
		`{"num_triaged":3,"triaged_issues":[42,9]}`:   false,
	} {
		client := Client(roundTrip(func(*http.Request) (*http.Response, error) { return reply(200, body), nil }))
		ids, ok := IgnoreIncluding(context.Background(), client, "k", "org", "sast", 42, "false_positive", "n")
		if ok != want {
			t.Errorf("%s: ok %v", body, ok)
		}
		// The strict check refuses every wider answer.
		if _, strict := Ignore(context.Background(), client, "k", "org", "sast", 42, "false_positive", "n"); strict && len(ids) != 1 {
			t.Errorf("%s: strict accepted", body)
		}
	}
}

func TestDeploymentFailsClosed(t *testing.T) {
	answer := func(status int, body string) *http.Client {
		return Client(roundTrip(func(*http.Request) (*http.Response, error) { return reply(status, body), nil }))
	}
	if slug, err := Deployment(context.Background(), answer(200, `{"deployments":[{"slug":"a b"}]}`), "k", ""); err != nil || slug != "a%20b" {
		t.Fatalf("one deployment: %q %v", slug, err)
	}
	if slug, err := Deployment(context.Background(), answer(200, `{"deployments":[{"slug":"a"},{"slug":"b"}]}`), "k", "b"); err != nil || slug != "b" {
		t.Fatalf("named deployment: %q %v", slug, err)
	}
	for name, c := range map[string]*http.Client{
		"two":   answer(200, `{"deployments":[{"slug":"a"},{"slug":"b"}]}`),
		"none":  answer(200, `{"deployments":[]}`),
		"401":   answer(401, `{}`),
		"error": Client(roundTrip(func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })),
	} {
		if _, err := Deployment(context.Background(), c, "k", ""); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := Deployment(context.Background(), answer(200, `{}`), "", ""); err == nil {
		t.Error("empty key: no error")
	}
}

func TestSuppressionConfirmationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, body        string
		ids               []int64
		strict, including bool
	}{
		{"empty result", `{"num_triaged":0,"triaged_issues":[]}`, nil, false, false},
		{"target last among copies", `{"num_triaged":2,"triaged_issues":[43,42]}`, []int64{43, 42}, false, true},
		{"duplicate target", `{"num_triaged":2,"triaged_issues":[42,42]}`, []int64{42, 42}, false, true},
		{"matching ID with zero count", `{"num_triaged":0,"triaged_issues":[42]}`, []int64{42}, false, false},
		{"malformed ID after target", `{"num_triaged":2,"triaged_issues":[42,"43"]}`, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := Client(roundTrip(func(*http.Request) (*http.Response, error) {
				return reply(http.StatusOK, tc.body), nil
			}))
			ids, ok := Ignore(context.Background(), client, "k", "org", "sast", 42, "false_positive", "n")
			if ok != tc.strict || !slices.Equal(ids, tc.ids) {
				t.Errorf("Ignore = (%v, %t), want (%v, %t)", ids, ok, tc.ids, tc.strict)
			}
			ids, ok = IgnoreIncluding(context.Background(), client, "k", "org", "sast", 42, "false_positive", "n")
			if ok != tc.including || !slices.Equal(ids, tc.ids) {
				t.Errorf("IgnoreIncluding = (%v, %t), want (%v, %t)", ids, ok, tc.ids, tc.including)
			}
		})
	}
}
