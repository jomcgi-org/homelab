package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// fakeTokenReview answers TokenReviews from a token table, honouring the
// requested audience the way the API server does.
func fakeTokenReview(users map[string]string, audiences map[string][]string, fail bool) *fake.Clientset {
	return fakeTokenReviewWith(users, audiences, fail, false)
}

// fakeTokenReviewWith can model an authenticator that ignores audiences and
// returns none.
func fakeTokenReviewWith(users map[string]string, audiences map[string][]string, fail, dropAudiences bool) *fake.Clientset {
	client := fake.NewSimpleClientset()
	client.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if fail {
			return true, nil, errors.New("apiserver down")
		}
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview).DeepCopy()
		user, ok := users[review.Spec.Token]
		if !ok {
			return true, review, nil
		}
		var matched []string
		for _, want := range review.Spec.Audiences {
			for _, has := range audiences[review.Spec.Token] {
				if want == has {
					matched = append(matched, want)
				}
			}
		}
		if len(matched) == 0 {
			review.Status = authenticationv1.TokenReviewStatus{Error: "token audiences do not match"}
			return true, review, nil
		}
		if dropAudiences {
			matched = nil
		}
		review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, Audiences: matched, User: authenticationv1.UserInfo{Username: user}}
		return true, review, nil
	})
	return client
}

func TestRequire(t *testing.T) {
	const connector = "system:serviceaccount:factory:factory-connector"
	client := fakeTokenReview(
		map[string]string{"good": connector, "other": "system:serviceaccount:factory:other", "wrong-aud": connector},
		map[string][]string{"good": {"factory-broker"}, "other": {"factory-broker"}, "wrong-aud": {"https://kubernetes.default.svc"}},
		false,
	)
	r := &Reviewer{Client: client, Audience: "factory-broker"}
	handler := r.Require([]string{connector}, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte(User(req.Context())))
	}))
	for name, tc := range map[string]struct {
		header string
		status int
	}{
		"allowed":        {"Bearer good", http.StatusOK},
		"no header":      {"", http.StatusUnauthorized},
		"basic":          {"Basic good", http.StatusUnauthorized},
		"unknown token":  {"Bearer nope", http.StatusUnauthorized},
		"wrong audience": {"Bearer wrong-aud", http.StatusUnauthorized},
		"not allowed":    {"Bearer other", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.status, rec.Body)
			}
			if tc.status == http.StatusOK && rec.Body.String() != connector {
				t.Fatalf("user = %q", rec.Body)
			}
		})
	}

	noAud := &Reviewer{Client: fakeTokenReviewWith(map[string]string{"good": connector}, map[string][]string{"good": {"factory-broker"}}, false, true), Audience: "factory-broker"}
	if _, err := noAud.Review(context.Background(), "good"); err != ErrUnauthenticated {
		t.Fatalf("review without audiences = %v, want ErrUnauthenticated", err)
	}

	down := &Reviewer{Client: fakeTokenReview(nil, nil, true), Audience: "factory-broker"}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer good")
	down.Require([]string{connector}, http.NotFoundHandler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("API failure status = %d", rec.Code)
	}
}

func TestActorToken(t *testing.T) {
	for _, tc := range []struct {
		name       string
		keys, auth []string
		want       string
	}{
		{"missing headers", nil, nil, ""},
		{"raw API key", []string{"actor"}, nil, "actor"},
		{"empty API key", []string{""}, nil, ""},
		{"mixed case bearer with padding", nil, []string{"bEaReR   actor\t"}, "actor"},
		{"scheme alone", nil, []string{"Bearer"}, ""},
		{"blank token", nil, []string{"Bearer  \t"}, ""},
		{"tab after scheme", nil, []string{"Bearer\tactor"}, ""},
		{"duplicate keys", []string{"actor", "actor"}, nil, ""},
		{"duplicate authorization", nil, []string{"Bearer actor", "Bearer actor"}, ""},
		{"both credentials", []string{"actor"}, []string{"Bearer actor"}, ""},
		{"present empty authorization", []string{"actor"}, []string{""}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, key := range tc.keys {
				req.Header.Add("x-api-key", key)
			}
			for _, value := range tc.auth {
				req.Header.Add("authorization", value)
			}
			if got, ok := ActorToken(req); got != tc.want || ok != (tc.want != "") {
				t.Fatalf("ActorToken = (%q, %t), want (%q, %t)", got, ok, tc.want, tc.want != "")
			}
		})
	}
}

func TestReviewRejectsIncompleteIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, username, reviewError string
	}{
		{"missing username", "", ""},
		{"authenticated with error", "actor", "review failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			client.PrependReactor("create", "tokenreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, &authenticationv1.TokenReview{Status: authenticationv1.TokenReviewStatus{
					Authenticated: true, Audiences: []string{"broker"},
					User: authenticationv1.UserInfo{Username: tc.username}, Error: tc.reviewError,
				}}, nil
			})
			reviewer := Reviewer{Client: client, Audience: "broker"}
			if user, err := reviewer.Review(context.Background(), "token"); user != "" || !errors.Is(err, ErrUnauthenticated) {
				t.Fatalf("Review = (%q, %v), want empty user and ErrUnauthenticated", user, err)
			}
		})
	}
}
