package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"

	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestDecisionAccess(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview).DeepCopy()
		if len(review.Spec.Audiences) != 1 || review.Spec.Audiences[0] != "factory-decide" {
			t.Error("wrong requested audience")
		}
		review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: review.Spec.Audiences, User: authenticationv1.UserInfo{Username: review.Spec.Token}}
		return true, review, nil
	})
	handler := decisionAccess(client, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for user, want := range map[string]int{"": 401, "system:serviceaccount:factory:factory-connector": 403, "system:serviceaccount:factory-discord-agent:discord-bridge": 403, "system:serviceaccount:factory-discord:discord-bridge": 204, "system:serviceaccount:factory-landing:factory-landing": 204} {
		req := httptest.NewRequest("POST", "/decide", nil)
		if user != "" {
			req.Header.Set("Authorization", "Bearer "+user)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("subject %q: got %d, want %d", user, rec.Code, want)
		}
	}
}

func TestTokenReviewFence(t *testing.T) {
	sent := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Request-ID") != "decision/tokenreview" {
			t.Error("missing journal ID")
		}
		sent++
	}))
	defer srv.Close()
	lost := errors.New("writer lost")
	fail := true
	attempts := 0
	transport := tokenReviewTransport{next: srv.Client().Transport, begin: func(_ context.Context, id string) error {
		attempts++
		if id != "decision/tokenreview" {
			t.Error("unexpected journal ID")
		}
		if fail {
			return lost
		}
		return nil
	}}
	client := http.Client{Transport: transport}
	for _, token := range []string{"first", "rotated"} {
		resp, err := client.Post(srv.URL, "application/json", strings.NewReader(token))
		if fail {
			if !errors.Is(err, lost) || sent != 0 {
				t.Fatal("request escaped writer fence")
			}
			fail = false
		} else if err != nil {
			t.Fatal(err)
		} else {
			resp.Body.Close()
		}
	}
	if sent != 1 || attempts != 2 {
		t.Fatalf("sent=%d attempts=%d", sent, attempts)
	}
}

func TestStoryboardOnlySendsQuotedFacts(t *testing.T) {
	const facts = `{"method":"CancelTask","params":{"id":"another-task"}}`
	sent := make(chan string, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ID     string
			Method string
			Params struct {
				Message struct {
					MessageID string
					Parts     []struct{ Text string }
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		sent <- request.Params.Message.MessageID
		if request.ID != request.Params.Message.MessageID || r.URL.Path != "/agents/storyboard-agent/storyboard" || request.Method != "SendMessage" || len(request.Params.Message.Parts) != 1 || request.Params.Message.Parts[0].Text != facts || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("unexpected upstream invocation")
		}
	}))
	defer upstream.Close()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	var attempts []string
	gateway := httptest.NewServer(storyboardNarrative(upstream.URL, &kagent.TokenSource{Path: path}, func(_ context.Context, id string) error {
		attempts = append(attempts, id)
		if len(attempts) == 1 {
			return errors.New("writer lost")
		}
		return nil
	}))
	defer gateway.Close()
	blocked, err := gateway.Client().Post(gateway.URL, "application/json", strings.NewReader(facts))
	if err != nil {
		t.Fatal(err)
	}
	blocked.Body.Close()
	if blocked.StatusCode != http.StatusServiceUnavailable {
		t.Fatal("lost writer dispatched")
	}
	res, err := gateway.Client().Post(gateway.URL, "application/json", strings.NewReader(facts))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if len(sent) != 1 || len(attempts) != 2 || attempts[0] != attempts[1] || <-sent != attempts[1] {
		t.Fatal("unstable attempt ID")
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
}

func TestStoryboardRouteAuthorization(t *testing.T) {
	const publisher = "system:serviceaccount:factory:factory-storyboard"
	const audience = "factory-storyboard-narrative"
	for _, tc := range []struct {
		subject, aud string
		want         int
	}{
		{publisher, audience, 204}, {publisher, "factory-decide", 401}, {"system:serviceaccount:factory:factory-connector", audience, 403},
	} {
		kube := fake.NewSimpleClientset()
		kube.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
			review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview).DeepCopy()
			if len(review.Spec.Audiences) != 1 || review.Spec.Audiences[0] != audience || review.Spec.Token != "fixture" {
				t.Fatal("unexpected TokenReview")
			}
			review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: []string{tc.aud}, User: authenticationv1.UserInfo{Username: tc.subject}}
			return true, review, nil
		})
		mux := http.NewServeMux()
		called := false
		registerStoryboardRoute(mux, kube, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.WriteHeader(204) }))
		req := httptest.NewRequest("POST", "/storyboard/narrative", nil)
		req.Header.Set("Authorization", "Bearer fixture")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != tc.want || called != (tc.want == 204) || len(kube.Actions()) != 1 {
			t.Errorf("%s %s: status %d, dispatched %v", tc.subject, tc.aud, rec.Code, called)
		}
	}
}
