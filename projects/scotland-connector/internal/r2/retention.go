package r2

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

const retentionHeader = "x-amz-meta-retention-writer"

var payloadName = regexp.MustCompile(`^(walks|hills|stars/(sites|map|history-map))-[0-9a-f]{64}\.json$`)

// PublishLatest runs under the bucket's single writer. Record when a payload
// is first observed absent, so even pre-upgrade objects get a full window.
func (c *Client) PublishLatest(ctx context.Context, bucket string, ledger *Client, ledgerBucket string, next []byte) error {
	if ledgerBucket == "" || ledgerBucket == bucket {
		return errors.New("retention requires a separate ledger bucket")
	}
	const stateKey = "retention.json"
	protected := map[string]bool{}
	protect := func(body []byte) error {
		// Hikes uses root fields and Stars nests paths under files. Walk JSON
		// strings so a new reference field also participates in retention.
		if !json.Valid(body) {
			return errors.New("invalid generation manifest")
		}
		tokens := json.NewDecoder(bytes.NewReader(body))
		for {
			token, err := tokens.Token()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			if key, ok := token.(string); ok {
				protected[key] = true
			}
		}
	}
	if err := protect(next); err != nil {
		return err
	}
	old, err := c.Get(ctx, bucket, "latest.json", "", 1<<20)
	if err == nil {
		if err := protect(old.Body); err != nil {
			return err
		}
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	// Older writers replace latest.json without the protocol marker. Their
	// intervening manifests may have reused any key in the saved ledger.
	previous := map[string]time.Time{}
	if old.retentionWriter {
		state, err := ledger.Get(ctx, ledgerBucket, stateKey, "", 16<<20)
		if err == nil {
			if err := json.Unmarshal(state.Body, &previous); err != nil {
				return err
			}
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	pending := map[string]time.Time{}
	now := c.now().UTC()
	query := url.Values{"list-type": {"2"}}
	for {
		res, err := c.retentionRequest(ctx, http.MethodGet, bucket, "", query)
		if err != nil {
			return err
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Contents              []struct{ Key string }
			IsTruncated           bool
			NextContinuationToken string
		}
		err = xml.NewDecoder(res.Body).Decode(&page)
		res.Body.Close()
		if err != nil {
			return err
		}
		for _, obj := range page.Contents {
			key := obj.Key
			if protected[key] || !payloadName.MatchString(key) {
				continue
			}
			first := previous[key]
			if first.IsZero() {
				first = now
			}
			if now.Sub(first) <= 24*time.Hour {
				pending[key] = first
				continue
			}
			deleted, err := c.retentionRequest(ctx, http.MethodDelete, bucket, key, nil)
			if err != nil {
				return err
			}
			deleted.Body.Close()
		}
		if !page.IsTruncated {
			break
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == query.Get("continuation-token") {
			return errors.New("invalid retention listing continuation")
		}
		query.Set("continuation-token", page.NextContinuationToken)
	}
	body, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	// Clear timers for reused keys durably before they become public.
	if err = ledger.Put(ctx, ledgerBucket, stateKey, body, "no-store"); err != nil {
		return err
	}
	return c.putReader(ctx, bucket, "latest.json", bytes.NewReader(next), int64(len(next)), fmt.Sprintf("%x", sha256.Sum256(next)), "public, max-age=60", "application/json", false, true)
}

func (c *Client) retentionRequest(ctx context.Context, method, bucket, key string, query url.Values) (*http.Response, error) {
	u := *c.endpoint
	u.Path = "/" + bucket + "/" + key
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, err
	}
	c.sign(req, c.now().UTC())
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 != 2 {
		res.Body.Close()
		return nil, fmt.Errorf("%s %s/%s: %s", method, bucket, key, res.Status)
	}
	return res, nil
}
