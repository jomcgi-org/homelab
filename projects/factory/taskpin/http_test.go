package taskpin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/broker/actorjwt"
)

type verifyFunc func(context.Context, string) (actorjwt.Identity, error)

func (f verifyFunc) Verify(ctx context.Context, raw string) (actorjwt.Identity, error) {
	return f(ctx, raw)
}

func TestBrokerUsesOnlyVerifiedActorIdentity(t *testing.T) {
	const namespace = "factory-r-homelab"
	main := strings.Repeat("a", 40)
	verify := verifyFunc(func(_ context.Context, token string) (actorjwt.Identity, error) {
		switch token {
		case "working":
			return actorjwt.Identity{Atespace: namespace, ActorName: "session-Working-1"}, nil
		case "stale":
			return actorjwt.Identity{Atespace: namespace, ActorName: "session-stale-1"}, nil
		case "other-role":
			return actorjwt.Identity{Atespace: namespace + "-review", ActorName: "session-working-1"}, nil
		default:
			return actorjwt.Identity{}, errors.New("signature rejected")
		}
	})
	owner := httptest.NewServer(ownerHandler(verify, func(_ context.Context, wantNamespace, session string) (string, error) {
		if wantNamespace != namespace || session != "working-1" {
			return "", sql.ErrNoRows
		}
		return main, nil
	}))
	defer owner.Close()
	broker := Broker(verify, map[string]string{namespace: owner.URL})
	for _, tc := range []struct {
		name, token, query string
		status             int
	}{
		{"working", "working", "", http.StatusOK},
		{"missing token", "", "", http.StatusUnauthorized},
		{"invalid signature", "forged", "", http.StatusUnauthorized},
		{"wrong namespace", "other-role", "", http.StatusForbidden},
		{"terminal task", "stale", "", http.StatusNotFound},
		{"caller input", "working", "?session=someone-else", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, Path+tc.query, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			req.Header.Set("Session_id", "someone-else")
			rec := httptest.NewRecorder()
			broker.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.status == http.StatusOK {
				var got response
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.MainSHA != main ||
					rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("invalid pin response: %q, %v", rec.Body.String(), err)
				}
			}
		})
	}
}

func TestOwnerRejectsUnexpectedInput(t *testing.T) {
	verify := verifyFunc(func(context.Context, string) (actorjwt.Identity, error) {
		return actorjwt.Identity{}, errors.New("invalid token")
	})
	owner := ownerHandler(verify, func(context.Context, string, string) (string, error) {
		t.Fatal("unverified request reached the pin resolver")
		return "", nil
	})
	for _, tc := range []struct {
		path   string
		status int
	}{
		{Path + "?task=caller-choice", http.StatusBadRequest},
		{Path, http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Authorization", "Bearer forged")
		rec := httptest.NewRecorder()
		owner.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("status %d, want %d", rec.Code, tc.status)
		}
	}
}

type ownerTransport func(*http.Request) (*http.Response, error)

func (f ownerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestReadOwnerResponseBoundaries(t *testing.T) {
	sha := strings.Repeat("0123456789abcdef", 2) + "01234567"
	pin := func(value string) string { return `{"main_sha":"` + value + `"}` }
	body := pin(sha)
	limit := body + strings.Repeat(" ", 1024-len(body))
	for _, tc := range []struct {
		name, body, wantSHA string
	}{
		{"exact size limit", limit, sha},
		{"over size limit", limit + " ", ""},
		{"short SHA", pin(sha[:39]), ""},
		{"long SHA", pin(sha + "0"), ""},
		{"uppercase SHA", pin(strings.ToUpper(sha)), ""},
		{"nonhex SHA", pin(sha[:39] + "g"), ""},
		{"missing SHA", "{}", ""},
		{"wrong type", `{"main_sha":42}`, ""},
		{"unknown field", body[:len(body)-1] + `,"extra":0}`, ""},
		{"truncated JSON", body[:len(body)-1], ""},
		{"second value", body + " null", ""},
		{"trailing garbage", body + "!", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: ownerTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			got, status := readOwner(context.Background(), client, "http://owner.invalid", "token")
			wantStatus := http.StatusServiceUnavailable
			if tc.wantSHA != "" {
				wantStatus = http.StatusOK
			}
			if status != wantStatus || got.MainSHA != tc.wantSHA {
				t.Fatalf("got (%q, %d), want (%q, %d)", got.MainSHA, status, tc.wantSHA, wantStatus)
			}
		})
	}
}

func TestOwnerExpiry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		verifyErr  error
		resolveErr error
		status     int
	}{
		{"expired actor", &actorjwt.Error{Reason: actorjwt.ReasonExpired}, nil, http.StatusUnauthorized},
		{"expired task", nil, sql.ErrNoRows, http.StatusNotFound},
		{"expired lookup deadline", nil, context.DeadlineExceeded, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verify := verifyFunc(func(context.Context, string) (actorjwt.Identity, error) {
				return actorjwt.Identity{Atespace: "factory", ActorName: "session-working"}, tc.verifyErr
			})
			handler := ownerHandler(verify, func(ctx context.Context, _, _ string) (string, error) {
				if tc.verifyErr != nil {
					t.Fatal("expired actor reached resolver")
				}
				if tc.resolveErr == context.DeadlineExceeded {
					return strings.Repeat("a", 40), ctx.Err()
				}
				return "", tc.resolveErr
			})
			req := httptest.NewRequest(http.MethodGet, Path, nil)
			if tc.resolveErr == context.DeadlineExceeded {
				ctx, cancel := context.WithDeadline(req.Context(), time.Unix(1, 0))
				defer cancel()
				req = req.WithContext(ctx)
			}
			req.Header.Set("Authorization", "Bearer actor")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}
		})
	}
}
