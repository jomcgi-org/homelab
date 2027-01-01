// Package s3 provides a stdlib path-style AWS Signature Version 4 client for
// Garage buckets (factory-bundles and factory-intsec-bundles), matching the
// signing implementation in projects/factory/reviewer/review/s3.go.
package s3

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

const (
	emptySHA256    = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	DefaultMaxRead = 64 << 20
)

// ErrNotFound is returned when S3 answers 404.
var ErrNotFound = errors.New("s3: no such key")

// ObjectStore is the storage interface used by factory-artifacts.
type ObjectStore interface {
	List(ctx context.Context, prefix string) ([]string, error)
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, body []byte, contentType string) error
}

// Credentials holds Garage S3 access parameters.
type Credentials struct {
	Endpoint string
	Region   string
	Bucket   string
	KeyID    string
	Secret   string
}

// CredentialsFromDir reads garage-init's key Secret files on every call so
// kubelet Secret updates take effect without a restart.
func CredentialsFromDir(dir string) func() (Credentials, error) {
	return func() (Credentials, error) {
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(b))
		}
		c := Credentials{
			Endpoint: read("AWS_ENDPOINT_URL"),
			Region:   read("AWS_REGION"),
			Bucket:   read("BUCKET"),
			KeyID:    read("AWS_ACCESS_KEY_ID"),
			Secret:   read("AWS_SECRET_ACCESS_KEY"),
		}
		if c.Endpoint == "" || c.Region == "" || c.Bucket == "" || c.KeyID == "" || c.Secret == "" {
			return Credentials{}, errors.New("s3 bucket credentials incomplete")
		}
		return c, nil
	}
}

// StaticCredentials returns a fixed credential provider.
func StaticCredentials(c Credentials) func() (Credentials, error) {
	return func() (Credentials, error) {
		if c.Endpoint == "" || c.Region == "" || c.Bucket == "" || c.KeyID == "" || c.Secret == "" {
			return Credentials{}, errors.New("s3 bucket credentials incomplete")
		}
		return c, nil
	}
}

// Client implements ObjectStore over HTTP with SigV4 signing.
type Client struct {
	Creds   func() (Credentials, error)
	HTTP    *http.Client
	Now     func() time.Time
	MaxRead int64
}

// NewClient constructs a Client with safe defaults.
func NewClient(creds func() (Credentials, error)) *Client {
	return &Client{
		Creds:   creds,
		HTTP:    &http.Client{Timeout: 60 * time.Second},
		Now:     time.Now,
		MaxRead: DefaultMaxRead,
	}
}

func (c *Client) maxRead() int64 {
	if c.MaxRead > 0 {
		return c.MaxRead
	}
	return DefaultMaxRead
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// List reads all ListObjectsV2 pages. The signer includes the opaque token
// in the canonical query string on each subsequent request.
func (c *Client) List(ctx context.Context, prefix string) ([]string, error) {
	query := url.Values{"list-type": {"2"}, "prefix": {prefix}}
	seen := map[string]bool{}
	var keys []string
	for {
		resp, err := c.send(ctx, http.MethodGet, "", query, nil, nil)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxRead()+1))
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if int64(len(raw)) > c.maxRead() {
			return nil, errors.New("s3 LIST: page exceeds size limit")
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Keys                  []string `xml:"Contents>Key"`
			IsTruncated           bool
			NextContinuationToken string
		}
		if err := xml.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("s3 LIST: %w", err)
		}
		keys = append(keys, page.Keys...)
		if !page.IsTruncated {
			return keys, nil
		}
		token := page.NextContinuationToken
		if token == "" || seen[token] {
			return nil, errors.New("s3 LIST: invalid continuation token")
		}
		seen[token] = true
		query.Set("continuation-token", token)
	}
}

// Get fetches the object at key.
func (c *Client) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := c.send(ctx, http.MethodGet, key, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	limit := c.maxRead()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("s3 GET: %w", err)
	}
	if int64(len(body)) > limit {
		return nil, errors.New("s3 GET: object exceeds size limit")
	}
	return body, nil
}

// Put writes body to key.
func (c *Client) Put(ctx context.Context, key string, body []byte, contentType string) error {
	h := http.Header{}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	h.Set("Content-Type", contentType)
	resp, err := c.send(ctx, http.MethodPut, key, nil, body, h)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *Client) send(ctx context.Context, method, key string, q url.Values, body []byte, h http.Header) (*http.Response, error) {
	creds, err := c.Creds()
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(creds.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("s3 endpoint must be an http(s) URL")
	}
	u.Path = "/" + creds.Bucket
	key = strings.TrimLeft(key, "/")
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
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("s3 %s: %w", method, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, fmt.Errorf("s3 %s: %s", method, resp.Status)
	}
	return resp, nil
}

func (c *Client) sign(req *http.Request, creds Credentials, extra ...string) {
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
