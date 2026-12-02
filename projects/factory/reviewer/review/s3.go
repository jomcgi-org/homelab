package review

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The goal audit bucket client (HOME-1160): a path-style S3 client for one
// Garage bucket with AWS Signature Version 4, so the reviewer needs no SDK.
// The signer is the one in projects/factory/discord/artifacts/s3.go, which
// Garage accepts; s3_test.go pins the same signatures.

// emptySHA256 is the SHA-256 of an empty body.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// createdMeta keeps a record's first receipt time on its object, so a
// rewrite or a copy never extends retention.
const createdMeta = "X-Amz-Meta-Created-At"

// errObjectNotFound is a read of a key that does not exist.
var errObjectNotFound = errors.New("s3: no such key")

// maxObject bounds one object read. A reply is at most a few hundred KiB.
const maxObject = 16 << 20

// objectInfo is one listed object.
type objectInfo struct {
	Key          string
	LastModified time.Time
}

// objectStore is what the bucket goal audit needs from S3.
type objectStore interface {
	Get(ctx context.Context, key string) ([]byte, error)
	// Head returns the object's created time (createdMeta, else its last
	// modification), or errObjectNotFound.
	Head(ctx context.Context, key string) (time.Time, error)
	Put(ctx context.Context, key string, body []byte, created time.Time) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]objectInfo, error)
}

// s3Credentials is garage-init's key Secret format.
type s3Credentials struct {
	Endpoint, Region, Bucket, KeyID, Secret string
}

// S3Credentials reads the key Secret's files from dir on every call. The
// Secret is mounted optional: garage-init fills it after the chart creates
// it, and kubelet updates the files without a restart.
func S3Credentials(dir string) func() (s3Credentials, error) {
	return func() (s3Credentials, error) {
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(b))
		}
		c := s3Credentials{
			Endpoint: read("AWS_ENDPOINT_URL"), Region: read("AWS_REGION"), Bucket: read("BUCKET"),
			KeyID: read("AWS_ACCESS_KEY_ID"), Secret: read("AWS_SECRET_ACCESS_KEY"),
		}
		if c.Endpoint == "" || c.Region == "" || c.Bucket == "" || c.KeyID == "" || c.Secret == "" {
			return s3Credentials{}, errors.New("goal audit bucket key not provisioned")
		}
		return c, nil
	}
}

// s3Client implements objectStore.
type s3Client struct {
	creds func() (s3Credentials, error)
	http  *http.Client
	now   func() time.Time
}

func newS3Client(creds func() (s3Credentials, error)) *s3Client {
	return &s3Client{creds: creds, http: &http.Client{Timeout: 30 * time.Second}, now: time.Now}
}

func (c *s3Client) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := c.send(ctx, http.MethodGet, key, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxObject+1))
	if err != nil {
		return nil, fmt.Errorf("s3 GET: %w", err)
	}
	if len(body) > maxObject {
		return nil, errors.New("s3 GET: object too large")
	}
	return body, nil
}

func (c *s3Client) Head(ctx context.Context, key string) (time.Time, error) {
	resp, err := c.send(ctx, http.MethodHead, key, nil, nil, nil)
	if err != nil {
		return time.Time{}, err
	}
	resp.Body.Close()
	if t, err := time.Parse(time.RFC3339Nano, resp.Header.Get(createdMeta)); err == nil {
		return t, nil
	}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		return t, nil
	}
	return time.Time{}, errors.New("s3 HEAD: no object time")
}

func (c *s3Client) Put(ctx context.Context, key string, body []byte, created time.Time) error {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set(createdMeta, created.UTC().Format(time.RFC3339Nano))
	resp, err := c.send(ctx, http.MethodPut, key, nil, body, h)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Delete removes key. S3 answers 204 for a key that does not exist.
func (c *s3Client) Delete(ctx context.Context, key string) error {
	resp, err := c.send(ctx, http.MethodDelete, key, nil, nil, nil)
	if errors.Is(err, errObjectNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// List returns every object under prefix, in key order.
func (c *s3Client) List(ctx context.Context, prefix string) ([]objectInfo, error) {
	var objects []objectInfo
	from := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}, "max-keys": {"1000"}}
		if from != "" {
			q.Set("continuation-token", from)
		}
		resp, err := c.send(ctx, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return nil, err
		}
		var out struct {
			IsTruncated bool   `xml:"IsTruncated"`
			Next        string `xml:"NextContinuationToken"`
			Contents    []struct {
				Key          string `xml:"Key"`
				LastModified string `xml:"LastModified"`
			} `xml:"Contents"`
		}
		err = xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&out)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("s3 list: %w", err)
		}
		for _, o := range out.Contents {
			t, err := time.Parse(time.RFC3339Nano, o.LastModified)
			if err != nil {
				return nil, errors.New("s3 list: bad LastModified")
			}
			objects = append(objects, objectInfo{Key: o.Key, LastModified: t})
		}
		if !out.IsTruncated {
			return objects, nil
		}
		if out.Next == "" {
			return nil, errors.New("s3 list: truncated with no continuation token")
		}
		from = out.Next
	}
}

// send signs and sends one request. A 404 is errObjectNotFound; any other
// non-2xx status is an error that carries no response body.
func (c *s3Client) send(ctx context.Context, method, key string, q url.Values, body []byte, h http.Header) (*http.Response, error) {
	creds, err := c.creds()
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(creds.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("goal audit bucket endpoint is not an http(s) URL")
	}
	u.Path = "/" + creds.Bucket
	if key != "" {
		u.Path += "/" + key
	}
	u.RawQuery = canonicalQuery(q)
	var reader io.Reader
	digest := emptySHA256
	if body != nil {
		sum := sha256.Sum256(body)
		digest = hex.EncodeToString(sum[:])
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	req.Header.Set("X-Amz-Content-Sha256", digest)
	var extra []string
	for name, values := range h {
		req.Header[name] = values
		extra = append(extra, strings.ToLower(name))
	}
	c.sign(req, creds, extra...)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("s3 %s: %w", method, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, errObjectNotFound
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, fmt.Errorf("s3 %s: %s", method, resp.Status)
	}
	return resp, nil
}

// sign adds the SigV4 Authorization header. It signs host, the payload hash,
// the date and the extra headers named.
func (c *s3Client) sign(req *http.Request, creds s3Credentials, extra ...string) {
	amzDate := c.now().UTC().Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", amzDate)
	signed := append([]string{"host", "x-amz-content-sha256", "x-amz-date"}, extra...)
	sort.Strings(signed)
	var headers strings.Builder
	for _, name := range signed {
		value := req.Header.Get(name)
		if name == "host" {
			value = req.URL.Host
		}
		headers.WriteString(name + ":" + strings.TrimSpace(value) + "\n")
	}
	signedHeaders := strings.Join(signed, ";")
	canonical := strings.Join([]string{
		req.Method,
		canonicalURI(req.URL.Path),
		req.URL.RawQuery,
		headers.String(),
		signedHeaders,
		req.Header.Get("X-Amz-Content-Sha256"),
	}, "\n")
	date := amzDate[:8]
	scope := date + "/" + creds.Region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	toSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(sum[:])}, "\n")
	key := hmacSHA256([]byte("AWS4"+creds.Secret), date)
	for _, part := range []string{creds.Region, "s3", "aws4_request"} {
		key = hmacSHA256(key, part)
	}
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s,SignedHeaders=%s,Signature=%s",
		creds.KeyID, scope, signedHeaders, hex.EncodeToString(hmacSHA256(key, toSign))))
}

func canonicalURI(path string) string {
	segments := strings.Split(path, "/")
	for i, s := range segments {
		segments[i] = uriEncode(s)
	}
	return strings.Join(segments, "/")
}

// canonicalQuery is sorted and SigV4-encoded, so the same string is both the
// request's query and the signed one.
func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, uriEncode(k)+"="+uriEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

func uriEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ('A' <= ch && ch <= 'Z') || ('a' <= ch && ch <= 'z') || ('0' <= ch && ch <= '9') ||
			ch == '-' || ch == '_' || ch == '.' || ch == '~' {
			b.WriteByte(ch)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[ch>>4])
		b.WriteByte(hexDigits[ch&0x0f])
	}
	return b.String()
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}
