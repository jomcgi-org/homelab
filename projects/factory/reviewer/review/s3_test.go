package review

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type s3RoundTrip func(*http.Request) (*http.Response, error)

func (f s3RoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testS3(t *testing.T, bucket string, rt s3RoundTrip) *s3Client {
	t.Helper()
	c := newS3Client(func() (s3Credentials, error) {
		return s3Credentials{Endpoint: "http://garage.garage.svc:3900", Region: "garage", Bucket: bucket, KeyID: "GKtest", Secret: "secret"}, nil
	})
	c.now = func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) }
	c.http = &http.Client{Transport: rt}
	return c
}

func response(r *http.Request, status int, body string, h http.Header) *http.Response {
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// TestGoalAuditS3SignatureIsStable pins the signature for the request that
// projects/factory/discord/artifacts/sigv4_test.go pins, which Garage v2.5.0
// accepted: the two signers must not drift apart.
func TestGoalAuditS3SignatureIsStable(t *testing.T) {
	var got string
	c := testS3(t, "bosun-artifacts", func(r *http.Request) (*http.Response, error) {
		got = r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization")
		return response(r, http.StatusNoContent, "", nil), nil
	})
	if err := c.Delete(context.Background(), "1501965852042330302/1/a b.html"); err != nil {
		t.Fatal(err)
	}
	want := "DELETE /bosun-artifacts/1501965852042330302/1/a%20b.html AWS4-HMAC-SHA256 Credential=GKtest/20261127/garage/s3/aws4_request,SignedHeaders=host;x-amz-content-sha256;x-amz-date,Signature=ec987c602592adda8ee1f5b1bac7313c1b0df14d391f69c661e507dc03689fd2"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestGoalAuditS3Calls(t *testing.T) {
	created := time.Date(2026, 11, 20, 1, 2, 3, 0, time.UTC)
	var put *http.Request
	var putBody string
	pages := 0
	c := testS3(t, "goal-audit", func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodPut:
			put = r
			b, _ := io.ReadAll(r.Body)
			putBody = string(b)
			return response(r, http.StatusOK, "", nil), nil
		case r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/missing.json"):
			return response(r, http.StatusNotFound, "", nil), nil
		case r.Method == http.MethodHead:
			h := http.Header{}
			h.Set(createdMeta, created.Format(time.RFC3339Nano))
			h.Set("Last-Modified", "Wed, 02 Dec 2026 10:00:00 GMT")
			return response(r, http.StatusOK, "", h), nil
		case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
			pages++
			if r.URL.Query().Get("continuation-token") == "" {
				return response(r, http.StatusOK, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>n1</NextContinuationToken><Contents><Key>records/a.json</Key><LastModified>2026-12-01T10:00:00.000Z</LastModified></Contents></ListBucketResult>`, nil), nil
			}
			return response(r, http.StatusOK, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>tasks/b.json</Key><LastModified>2026-12-02T10:00:00Z</LastModified></Contents></ListBucketResult>`, nil), nil
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/missing.json"):
			return response(r, http.StatusNotFound, "<Error>NoSuchKey</Error>", nil), nil
		case r.Method == http.MethodGet:
			return response(r, http.StatusOK, `{"key":"x"}`, nil), nil
		}
		return response(r, http.StatusForbidden, "private detail", nil), nil
	})
	ctx := context.Background()
	if err := c.Put(ctx, "records/x/y.json", []byte(`{"a":1}`), created); err != nil {
		t.Fatal(err)
	}
	if put.URL.Path != "/goal-audit/records/x/y.json" || putBody != `{"a":1}` || put.Header.Get(createdMeta) != "2026-11-20T01:02:03Z" ||
		!strings.Contains(put.Header.Get("Authorization"), "SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date;x-amz-meta-created-at") {
		t.Fatalf("put = %s %v", put.URL.Path, put.Header)
	}
	if got, err := c.Head(ctx, "records/x/y.json"); err != nil || !got.Equal(created) {
		t.Fatalf("head = %v, %v; want the created metadata", got, err)
	}
	if _, err := c.Head(ctx, "missing.json"); !errors.Is(err, errObjectNotFound) {
		t.Fatal("a missing HEAD must be errObjectNotFound", err)
	}
	if _, err := c.Get(ctx, "missing.json"); !errors.Is(err, errObjectNotFound) {
		t.Fatal("a missing GET must be errObjectNotFound", err)
	}
	if b, err := c.Get(ctx, "records/x/y.json"); err != nil || string(b) != `{"key":"x"}` {
		t.Fatal("get", string(b), err)
	}
	objects, err := c.List(ctx, "")
	if err != nil || pages != 2 || len(objects) != 2 || objects[1].Key != "tasks/b.json" ||
		!objects[0].LastModified.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("list = %+v, %v after %d pages", objects, err, pages)
	}
	if err := c.Delete(ctx, "other"); err == nil || strings.Contains(err.Error(), "private detail") {
		t.Fatal("an S3 error must fail without its response body", err)
	}
}

func TestGoalAuditS3KeyFromMountedSecret(t *testing.T) {
	dir := t.TempDir()
	creds := S3Credentials(dir)
	if _, err := creds(); err == nil {
		t.Fatal("an empty Secret must be an error until garage-init fills it")
	}
	for name, v := range map[string]string{
		"AWS_ENDPOINT_URL": "http://garage.garage.svc:3900", "AWS_REGION": "garage", "BUCKET": "b",
		"AWS_ACCESS_KEY_ID": "GKid", "AWS_SECRET_ACCESS_KEY": "s\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// kubelet fills the files after the pod starts; the next call sees them.
	got, err := creds()
	if err != nil || got.Bucket != "b" || got.Secret != "s" || got.KeyID != "GKid" {
		t.Fatalf("creds = %+v, %v", got, err)
	}
}
