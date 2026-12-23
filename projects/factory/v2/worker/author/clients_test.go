package author_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

type staticToken string

func (t staticToken) Token(_ context.Context, _ string) (string, error) {
	return string(t), nil
}

func TestHTTPGitHubClientOperations(t *testing.T) {
	var seenAuth string
	var seenPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jomcgi-org/homelab/pulls/42":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   42,
				"node_id":  "PR_node_42",
				"html_url": "https://github.com/jomcgi-org/homelab/pull/42",
				"title":    "feat: wire",
				"state":    "open",
				"head":     map[string]any{"ref": "feat/x", "sha": strings.Repeat("a", 40)},
				"base":     map[string]any{"ref": "main", "sha": strings.Repeat("b", 40)},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/jomcgi-org/homelab/pulls":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":  43,
				"node_id": "PR_node_43",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"repository": map[string]any{
						"pullRequest": map[string]any{"headRefOid": strings.Repeat("a", 40), "mergeStateStatus": "CLEAN"},
					},
					"enqueuePullRequest": map[string]any{
						"mergeQueueEntry": map[string]any{"state": "QUEUED"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jomcgi-org/homelab/git/ref/heads/main":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": map[string]any{"sha": strings.Repeat("c", 40)},
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":99}`))
		}
	}))
	defer srv.Close()

	gh := &author.HTTPGitHubClient{
		BaseURL:    srv.URL,
		Tokens:     staticToken("tok-123"),
		HTTPClient: srv.Client(),
	}
	ctx := context.Background()

	pr, err := gh.GetPullRequest(ctx, "jomcgi-org", "homelab", 42)
	if err != nil || pr.Number != 42 || pr.NodeID != "PR_node_42" || !pr.RequiredChecksGreen {
		t.Fatalf("GetPullRequest = (%+v, %v)", pr, err)
	}
	if seenAuth != "Bearer tok-123" {
		t.Fatalf("Authorization = %q, want Bearer tok-123", seenAuth)
	}

	created, err := gh.CreatePullRequest(ctx, "jomcgi-org", "homelab", "t", "b", "feat/x", "main")
	if err != nil || created.Number != 43 {
		t.Fatalf("CreatePullRequest = (%+v, %v)", created, err)
	}

	qState, err := gh.EnqueuePullRequest(ctx, "jomcgi-org", "homelab", "PR_node_42", strings.Repeat("a", 40), "main")
	if err != nil || qState != "QUEUED" {
		t.Fatalf("EnqueuePullRequest = (%q, %v)", qState, err)
	}

	sha, err := gh.GetRefSHA(ctx, "jomcgi-org", "homelab", "refs/heads/main")
	if err != nil || sha != strings.Repeat("c", 40) {
		t.Fatalf("GetRefSHA = (%q, %v)", sha, err)
	}
}

func TestHTTPArtifactsAdapter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"prompt.md","s3_key":"t1/inputs/prompt.md","sha256":"abc"}`))
		case http.MethodGet:
			_, _ = w.Write([]byte("blob-bytes"))
		}
	}))
	defer srv.Close()

	adapter := &author.HTTPArtifactsAdapter{
		Store: &review.HTTPArtifactsStore{
			BaseURL:    srv.URL,
			HTTPClient: srv.Client(),
		},
	}
	ref, err := adapter.PutInput(context.Background(), "t1", "prompt.md", []byte("hi"), "text/markdown")
	if err != nil || ref.S3Key != "t1/inputs/prompt.md" {
		t.Fatalf("PutInput = (%+v, %v)", ref, err)
	}
	data, sha, err := adapter.GetBlob(context.Background(), "t1", "manifest.json")
	if err != nil || string(data) != "blob-bytes" || len(sha) != 64 {
		t.Fatalf("GetBlob = (%q, %q, %v)", string(data), sha, err)
	}
}
