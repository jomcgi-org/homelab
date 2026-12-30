package stateproxy

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// S3 reads and writes the objects of one bucket with path-style URLs and AWS
// Signature Version 4. Each key must hold only unreserved characters and "/",
// so that no part of the path needs an escape. objectKey ensures that.
type S3 struct {
	endpoint  *url.URL
	region    string
	bucket    string
	keyID     string
	secretKey string
	http      *http.Client
	now       func() time.Time
}

// s3Timeout bounds one call. The app waits longer than one read and one write
// (STATE_TIMEOUT_MS in server.mjs).
const s3Timeout = 10 * time.Second

// NewS3 builds a client. The endpoint is an http or https URL with no path.
func NewS3(endpoint, region, bucket, keyID, secretKey string) (*S3, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("the S3 endpoint must be an http(s) URL with no path")
	}
	if region == "" || bucket == "" || keyID == "" || secretKey == "" {
		return nil, errors.New("the S3 region, bucket and key pair are required")
	}
	return &S3{
		endpoint: u, region: region, bucket: bucket, keyID: keyID, secretKey: secretKey,
		http: &http.Client{
			Timeout:       s3Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now,
	}, nil
}

// HeadBucket checks that the bucket exists and the key pair can reach it.
func (c *S3) HeadBucket(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodHead, "", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("s3 HEAD: status %d", resp.StatusCode)
	}
	return nil
}

// Get returns the object, or nil when the bucket has no such key.
func (c *S3) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// A bucket that is absent also answers 404. That is no empty state.
		answer, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		if err != nil || !bytes.Contains(answer, []byte("<Code>NoSuchKey</Code>")) {
			return nil, errors.New("s3 GET: 404 without the code NoSuchKey")
		}
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("s3 GET: status %d", resp.StatusCode)
	}
	object, err := io.ReadAll(io.LimitReader(resp.Body, maxObject+1))
	if err != nil {
		return nil, fmt.Errorf("s3 GET: %w", err)
	}
	if len(object) > maxObject {
		return nil, fmt.Errorf("s3 GET: the object is over %d bytes", maxObject)
	}
	return object, nil
}

// Put writes the object.
func (c *S3) Put(ctx context.Context, key string, object []byte) error {
	resp, err := c.do(ctx, http.MethodPut, key, object)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("s3 PUT: status %d", resp.StatusCode)
	}
	return nil
}

func (c *S3) do(ctx context.Context, method, key string, body []byte) (*http.Response, error) {
	u := *c.endpoint
	u.Path = "/" + c.bucket
	if key != "" {
		u.Path += "/" + key
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(body)
	c.sign(req, hex.EncodeToString(digest[:]))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("s3 %s: %w", method, err)
	}
	return resp, nil
}

func (c *S3) sign(req *http.Request, digest string) {
	const signed = "host;x-amz-content-sha256;x-amz-date"
	date := c.now().UTC().Format("20060102T150405Z")
	req.Header.Set("X-Amz-Content-Sha256", digest)
	req.Header.Set("X-Amz-Date", date)
	canonical := strings.Join([]string{
		req.Method, req.URL.Path, "",
		"host:" + req.URL.Host, "x-amz-content-sha256:" + digest, "x-amz-date:" + date, "",
		signed, digest,
	}, "\n")
	scope := date[:8] + "/" + c.region + "/s3/aws4_request"
	sum := sha256.Sum256([]byte(canonical))
	key := []byte("AWS4" + c.secretKey)
	for part := range strings.SplitSeq(scope, "/") {
		key = hmacSHA256(key, part)
	}
	signature := hmacSHA256(key, "AWS4-HMAC-SHA256\n"+date+"\n"+scope+"\n"+hex.EncodeToString(sum[:]))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s,SignedHeaders=%s,Signature=%s",
		c.keyID, scope, signed, hex.EncodeToString(signature)))
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}
