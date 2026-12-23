package r2

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// signExample signs req with the example key pair of the AWS documentation.
func signExample(req *http.Request, signed []string) string {
	const date = "20130524T000000Z"
	req.Header.Set("X-Amz-Date", date)
	return authorization(req, signed, date, "us-east-1",
		Credentials{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"})
}

// The four examples of the AWS SigV4 documentation for S3
// (sig-v4-header-based-auth).
func TestAuthorizationMatchesAWSExamples(t *testing.T) {
	for _, tc := range []struct {
		method, path, payload    string
		headers                  map[string]string
		signedHeaders, signature string
	}{
		{
			method: "GET", path: "/test.txt",
			headers:       map[string]string{"range": "bytes=0-9"},
			signedHeaders: "host;range;x-amz-content-sha256;x-amz-date",
			signature:     "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			method: "PUT", path: "/test$file.text", payload: "Welcome to Amazon S3.",
			headers:       map[string]string{"date": "Fri, 24 May 2013 00:00:00 GMT", "x-amz-storage-class": "REDUCED_REDUNDANCY"},
			signedHeaders: "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
			signature:     "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
		{
			method: "GET", path: "?lifecycle",
			signedHeaders: "host;x-amz-content-sha256;x-amz-date",
			signature:     "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543",
		},
		{
			method: "GET", path: "?max-keys=2&prefix=J",
			signedHeaders: "host;x-amz-content-sha256;x-amz-date",
			signature:     "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	} {
		req, err := http.NewRequest(tc.method, "https://examplebucket.s3.amazonaws.com"+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Amz-Content-Sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(tc.payload))))
		signed := []string{"x-amz-date", "x-amz-content-sha256", "host"}
		for name, value := range tc.headers {
			req.Header.Set(name, value)
			signed = append(signed, name)
		}
		want := "/20130524/us-east-1/s3/aws4_request,SignedHeaders=" + tc.signedHeaders + ",Signature=" + tc.signature
		if got := signExample(req, signed); !strings.HasSuffix(got, want) {
			t.Errorf("%s %s\n got: %s\nwant: %s", tc.method, tc.path, got, want)
		}
	}
}

// SigV4 escapes the bytes that net/url escapes in a query. Only a space differs.
func TestCanonicalFormsMatchNetURL(t *testing.T) {
	escaped := func(s string) string { return strings.ReplaceAll(s, "+", "%20") }
	rng := rand.New(rand.NewPCG(1, 0))
	random := func() string {
		b := make([]byte, rng.IntN(20))
		for i := range b {
			b[i] = byte(rng.IntN(256))
		}
		return string(b)
	}
	for range 500 {
		path := "/" + random()
		if got, want := canonicalURI(path), strings.ReplaceAll(escaped(url.QueryEscape(path)), "%2F", "/"); got != want {
			t.Fatalf("path %q is %s, want %s", path, got, want)
		}
		query := url.Values{}
		for _, name := range []string{"continuation-token", "list-type", "max-keys", "prefix"} {
			query.Set(name, random())
		}
		if got, want := canonicalQuery(query), escaped(query.Encode()); got != want {
			t.Fatalf("query %v is %s, want %s", query, got, want)
		}
	}
}

// S3 checks the signature against what arrives. It must cover the region of the
// bucket, the host and each x-amz header, and each header that it names must be
// there.
func TestEveryRequestIsSigned(t *testing.T) {
	creds := Credentials{"key", "secret"}
	for region, scope := range map[string]string{"": "auto", "garage": "garage"} {
		s, sent := newStore(1), map[string]bool{}
		s.request = func(r *http.Request) {
			sent[r.Method] = true
			got := r.Header.Get("Authorization")
			_, names, _ := strings.Cut(got, "SignedHeaders=")
			names, _, _ = strings.Cut(names, ",")
			signed := strings.Split(names, ";")
			if !slices.Contains(signed, "host") {
				t.Fatalf("%s %s does not sign the host", r.Method, r.URL)
			}
			for _, name := range signed {
				if name != "host" && r.Header.Get(name) == "" {
					t.Fatalf("%s %s signs %q and does not send it", r.Method, r.URL, name)
				}
			}
			for name := range r.Header {
				if name = strings.ToLower(name); strings.HasPrefix(name, "x-amz-") && !slices.Contains(signed, name) {
					t.Fatalf("%s %s does not sign %s", r.Method, r.URL, name)
				}
			}
			if want := authorization(r, signed, r.Header.Get("X-Amz-Date"), scope, creds); got != want {
				t.Fatalf("%s %s\n got: %s\nwant: %s", r.Method, r.URL, got, want)
			}
		}
		c, err := New("https://store.example", region, creds, &http.Client{Transport: s})
		if err != nil {
			t.Fatal(err)
		}
		ctx, old := t.Context(), payload("walks", 1)
		// The pages of one key make the listing send continuation tokens.
		err = errors.Join(
			c.Put(ctx, "public", old, nil, ""),
			c.PutParquet(ctx, "public", "v1/date=2026-12-22/levels.parquet", nil),
			c.PublishLatest(ctx, "public", c, "private", []byte("{}")),
			c.retire(ctx, "public", nil, map[string]time.Time{old: time.Unix(0, 0)}),
		)
		if err != nil || !sent["GET"] || !sent["PUT"] || !sent["DELETE"] {
			t.Fatalf("sent %v: %v", sent, err)
		}
	}
}

// The public mirror copies the content type of an object. An archive partition
// is written once, so a second write must keep the first content.
func TestWriteHeaders(t *testing.T) {
	s, got := newStore(1000), map[string]string{}
	s.request = func(r *http.Request) {
		if h := r.Header; r.Method == http.MethodPut {
			got[r.URL.Path] = strings.Join([]string{h.Get("Content-Type"), h.Get("Cache-Control"), h.Get("If-None-Match")}, " | ")
		}
	}
	c, ctx := s.client(t), t.Context()
	err := errors.Join(
		c.Put(ctx, "public", "walks.json", []byte("[]"), "public, max-age=31536000, immutable"),
		c.PutParquet(ctx, "private", "levels.parquet", []byte("first")),
		c.PutParquet(ctx, "private", "levels.parquet", []byte("second")),
		c.PublishLatest(ctx, "public", c, "private", []byte("{}")),
	)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"/public/walks.json":      "application/json | public, max-age=31536000, immutable | ",
		"/public/latest.json":     "application/json | public, max-age=60 | ",
		"/private/retention.json": "application/json | no-store | ",
		"/private/levels.parquet": "application/vnd.apache.parquet | private, immutable | *",
	}
	if !maps.Equal(got, want) {
		t.Errorf("write headers\n got: %v\nwant: %v", got, want)
	}
	if body := s.buckets["private"]["levels.parquet"].body; body != "first" {
		t.Errorf("the archive partition holds %q", body)
	}
}

func TestGetConditionalAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=key/") {
			t.Errorf("missing signature: %q", r.Header.Get("Authorization"))
		}
		if tag, sent := r.Header["If-None-Match"]; sent && tag[0] == "" {
			t.Errorf("%s: a condition without an ETag", r.URL.Path)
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
		case "/stars/untagged.json":
			_, _ = w.Write([]byte(`{"sites":[]}`))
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
	if obj, err := c.Get(ctx, "stars", "big.json", "", 100); err != nil || len(obj.Body) != 100 {
		t.Fatalf("object at the limit: %d bytes, %v", len(obj.Body), err)
	}
	if _, err := c.Get(ctx, "stars", "big.json", "", 99); err == nil {
		t.Fatal("oversized object was accepted")
	}
	// The ETag of an answer comes from the ETags of the objects behind it.
	if _, err := c.Get(ctx, "stars", "untagged.json", "", 100); err == nil {
		t.Fatal("object without an ETag was accepted")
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
	for _, endpoint := range []string{"", "r2.example.com", "ftp://r2.example.com", "https://", "https://[::1"} {
		if _, err := New(endpoint, "auto", Credentials{"key", "secret"}, nil); err == nil {
			t.Errorf("New(%q) accepted", endpoint)
		}
	}
	for _, creds := range []Credentials{{}, {AccessKeyID: "key"}, {SecretAccessKey: "secret"}} {
		if _, err := New("https://r2.example.com", "auto", creds, nil); err == nil {
			t.Errorf("New accepted the credentials %v", creds)
		}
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
