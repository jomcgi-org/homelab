package intsec_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/intsec"
)

func TestHTTPArtifactsStoreEnforcesIntsecHostGuard(t *testing.T) {
	bad := &intsec.HTTPArtifactsStore{
		BaseURL: "http://factory-artifacts.factory.svc:8080",
	}
	if _, _, err := bad.PutInput(context.Background(), "t1", "prompt.md", []byte("x"), "text/markdown"); err == nil {
		t.Fatal("expected domain violation for standard factory-artifacts URL")
	}
	if _, err := bad.GetBlob(context.Background(), "t1", "manifest.json"); err == nil {
		t.Fatal("expected domain violation for standard factory-artifacts URL")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"prompt.md","s3_key":"t1/inputs/prompt.md","sha256":"deadbeef"}`))
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	good := &intsec.HTTPArtifactsStore{
		BaseURL:       srv.URL,
		HTTPClient:    srv.Client(),
		AllowLoopback: true,
	}
	key, sha, err := good.PutInput(context.Background(), "t1", "prompt.md", []byte("hi"), "text/markdown")
	if err != nil || key != "t1/inputs/prompt.md" || sha != "deadbeef" {
		t.Fatalf("PutInput = (%q, %q, %v)", key, sha, err)
	}
	data, err := good.GetBlob(context.Background(), "t1", "manifest.json")
	if err != nil || string(data) != `{"ok":true}` {
		t.Fatalf("GetBlob = (%q, %v)", string(data), err)
	}
}
