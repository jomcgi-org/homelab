package s3

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClientPutGetAndSigning(t *testing.T) {
	var (
		mu       sync.Mutex
		objects  = map[string][]byte{}
		lastAuth string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		lastAuth = r.Header.Get("Authorization")
		if !strings.HasPrefix(lastAuth, "AWS4-HMAC-SHA256 Credential=testkey/20261213/garage/s3/aws4_request,") {
			t.Errorf("unexpected Authorization header: %q", lastAuth)
		}
		switch r.Method {
		case http.MethodPut:
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			objects[r.URL.Path] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := objects[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	for name, val := range map[string]string{
		"AWS_ENDPOINT_URL":      srv.URL,
		"AWS_REGION":            "garage",
		"BUCKET":                "factory-bundles",
		"AWS_ACCESS_KEY_ID":     "testkey",
		"AWS_SECRET_ACCESS_KEY": "testsecret",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(val+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	c := NewClient(CredentialsFromDir(dir))
	c.Now = func() time.Time { return time.Date(2026, 12, 13, 21, 0, 0, 0, time.UTC) }

	ctx := context.Background()
	if err := c.Put(ctx, "v2/runs/wf/0001-t1/result.json", []byte(`{"ok":true}`), "application/json"); err != nil {
		t.Fatalf("Put failed: %v", err)
	}
	got, err := c.Get(ctx, "v2/runs/wf/0001-t1/result.json")
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if string(got) != `{"ok":true}` {
		t.Fatalf("got %q, want %q", got, `{"ok":true}`)
	}
	if _, err := c.Get(ctx, "v2/runs/wf/0001-t1/missing.json"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing key error = %v, want ErrNotFound", err)
	}
}

func TestListPages(t *testing.T) {
	for _, broken := range []bool{false, true} {
		var requests int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			want := "list-type=2&prefix=experiments%2F"
			if requests == 2 {
				want = "continuation-token=a%2Bb%2Fc%3D&" + want
			}
			if r.Method != "GET" || r.URL.Path != "/bucket" || r.URL.RawQuery != want || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
				t.Errorf("bad request %v", r)
			}
			if requests == 1 || broken {
				io.WriteString(w, `<ListBucketResult><Contents><Key>experiments/b</Key></Contents><IsTruncated>true</IsTruncated><NextContinuationToken>a+b/c=</NextContinuationToken></ListBucketResult>`)
			} else {
				io.WriteString(w, `<ListBucketResult><Contents><Key>experiments/a</Key></Contents></ListBucketResult>`)
			}
		}))
		c := NewClient(StaticCredentials(Credentials{srv.URL, "garage", "bucket", "id", "secret"}))
		keys, err := c.List(t.Context(), "experiments/")
		srv.Close()
		if (err != nil) != broken || requests != 2 || (!broken && strings.Join(keys, ",") != "experiments/b,experiments/a") {
			t.Fatalf("keys %v, err %v, requests %d", keys, err, requests)
		}
	}
}
