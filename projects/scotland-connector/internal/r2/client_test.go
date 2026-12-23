package r2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// The "GET Object" example from the AWS SigV4 documentation for S3
// (sig-v4-header-based-auth), signed with the documented example key pair.
func TestAuthorizationMatchesAWSExample(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-9")
	req.Header.Set("X-Amz-Content-Sha256", emptyPayloadHash)
	req.Header.Set("X-Amz-Date", "20130524T000000Z")

	got := authorization(req, []string{"host", "range", "x-amz-content-sha256", "x-amz-date"},
		"20130524T000000Z", "us-east-1",
		Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"})

	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request," +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date," +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got != want {
		t.Fatalf("authorization mismatch\n got: %s\nwant: %s", got, want)
	}
}

func TestCanonicalURIEncodesReservedBytes(t *testing.T) {
	if got := canonicalURI("/stars/a b+c.json"); got != "/stars/a%20b%2Bc.json" {
		t.Fatalf("canonicalURI = %q", got)
	}
}

func TestGetConditionalAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=key/") {
			t.Errorf("missing signature: %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/stars/sites.json":
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte(`{"sites":[]}`))
		case "/stars/big.json":
			w.Header().Set("ETag", `"big"`)
			_, _ = w.Write([]byte(strings.Repeat("x", 100)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(srv.URL, "auto", Credentials{AccessKeyID: "key", SecretAccessKey: "secret"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC) }
	ctx := context.Background()

	obj, err := c.Get(ctx, "stars", "sites.json", "", 1<<20)
	if err != nil || obj.ETag != `"v1"` || string(obj.Body) != `{"sites":[]}` {
		t.Fatalf("first get = %+v, %v", obj, err)
	}
	obj, err = c.Get(ctx, "stars", "sites.json", `"v1"`, 1<<20)
	if err != nil || !obj.NotModified || obj.ETag != `"v1"` {
		t.Fatalf("conditional get = %+v, %v", obj, err)
	}
	if _, err := c.Get(ctx, "stars", "missing.json", "", 1<<20); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing object error = %v", err)
	}
	if _, err := c.Get(ctx, "stars", "big.json", "", 10); err == nil {
		t.Fatal("oversized object was accepted")
	}
}

// The signature covers the path with every reserved byte encoded. Garage v2.5.0
// accepts another form of the same path, and a stricter store does not.
func TestWirePathIsTheSignedPath(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, _, _ := strings.Cut(r.RequestURI, "?")
		got = append(got, r.Method+" "+path)
		w.Header().Set("ETag", `"v1"`)
	}))
	defer srv.Close()
	c, err := New(srv.URL, "auto", Credentials{AccessKeyID: "key", SecretAccessKey: "secret"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var want []string
	for _, key := range []string{"v1/date=2026-12-22/station=15018/levels.parquet", "/v1/date=2026-12-22/station=15018/levels.parquet"} {
		_, getErr := c.Get(ctx, "sepa", key, "", 1)
		_, deleteErr := c.retentionRequest(ctx, http.MethodDelete, "sepa", key, nil)
		if err := errors.Join(getErr, c.PutParquet(ctx, "sepa", key, nil), deleteErr); err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{"GET", "DELETE", "PUT"} {
			want = append(want, method+" /sepa/v1/date%3D2026-12-22/station%3D15018/levels.parquet")
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("wire paths\n got: %q\nwant: %q", got, want)
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	creds := Credentials{AccessKeyID: "a", SecretAccessKey: "b"}
	for _, endpoint := range []string{"", "r2.example.com", "ftp://r2.example.com"} {
		if _, err := New(endpoint, "auto", creds, nil); err == nil {
			t.Errorf("New(%q) accepted", endpoint)
		}
	}
	if _, err := New("https://r2.example.com", "auto", Credentials{}, nil); err == nil {
		t.Error("New accepted empty credentials")
	}
}

func TestPreviousManifestReader(t *testing.T) {
	key := func(digit string) string { return "walks-" + strings.Repeat(digit, 64) + ".json" }
	manifest := func(k string) []byte { body, _ := json.Marshal(map[string]string{"walks": k}); return body }
	objects := map[string]string{key("a"): "old", key("b"): "recent", key("c"): "current", "latest.json": string(manifest(key("a")))}
	private := map[string]string{}
	metadata := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bucketObjects := objects
		k, public := strings.CutPrefix(r.URL.Path, "/public/")
		if !public {
			var ok bool
			k, ok = strings.CutPrefix(r.URL.Path, "/private/")
			if !ok {
				http.NotFound(w, r)
				return
			}
			bucketObjects = private
		}
		if public && k == "retention.json" {
			t.Error("writer accessed ledger in mirror source")
		}
		switch {
		case r.URL.Query().Get("list-type") == "2":
			fmt.Fprint(w, "<ListBucketResult>")
			for k := range bucketObjects {
				fmt.Fprintf(w, "<Contents><Key>%s</Key></Contents>", k)
			}
			fmt.Fprint(w, "</ListBucketResult>")
		case r.Method == "DELETE":
			delete(bucketObjects, k)
		case r.Method == "PUT":
			b, _ := io.ReadAll(r.Body)
			bucketObjects[k] = string(b)
			metadata[k] = r.Header.Get(retentionHeader)
		default:
			b, ok := bucketObjects[k]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set(retentionHeader, metadata[k])
			w.Header().Set("ETag", "etag")
			fmt.Fprint(w, b)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, "auto", Credentials{"test", "test"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	c.now = func() time.Time { return now }
	publish := func(k string) {
		t.Helper()
		if err := c.PublishLatest(context.Background(), "public", c, "private", manifest(k)); err != nil {
			t.Fatal(err)
		}
	}
	publish(key("b"))
	if _, ok := private["retention.json"]; !ok {
		t.Fatal("private ledger missing")
	}
	publish(key("b")) // first observation after a was superseded
	now = now.Add(23 * time.Hour)
	held := objects["latest.json"]
	publish(key("c"))
	publish(key("c"))
	now = now.Add(2 * time.Hour)
	publish(key("c"))
	if _, ok := objects[key("a")]; ok {
		t.Fatal("expired object still present")
	}
	var reader map[string]string
	if err := json.Unmarshal([]byte(held), &reader); err != nil {
		t.Fatal(err)
	}
	if objects[reader["walks"]] != "recent" || objects[key("c")] != "current" {
		t.Fatal("lost a retained payload")
	}
	now = now.Add(25 * time.Hour)
	// A rolled-back writer publishes b, then c, without updating the ledger.
	for _, key := range []string{key("b"), key("c")} {
		if err := c.Put(context.Background(), "public", "latest.json", manifest(key), "public, max-age=60"); err != nil {
			t.Fatal(err)
		}
	}
	publish(key("c"))
	if objects[key("b")] != "recent" {
		t.Fatal("rollback reuse lost its grace window")
	}
}
