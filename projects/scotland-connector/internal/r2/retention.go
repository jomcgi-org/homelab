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
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

const retentionHeader = "x-amz-meta-retention-writer"

var payloadName = regexp.MustCompile(`^(walks|hills|stars/(sites|connector-sites|map|history-map))-[0-9a-f]{64}\.json$`)

// PublishLatest runs under the bucket's single writer. It makes next the live
// manifest and then deletes the payloads that no manifest named for 24 hours. A
// short outage leaves them to the next run. Any other cleanup failure returns an
// error after the publication, so that a person hears of a store that only grows.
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
	// Record when a payload is first observed absent, so even pre-upgrade
	// objects get a full window.
	timers := map[string]time.Time{}
	var unread error
	// Older writers replace latest.json without the protocol marker. Their
	// intervening manifests may have reused any key in the saved ledger.
	if old.retentionWriter {
		state, err := ledger.Get(ctx, ledgerBucket, stateKey, "", 16<<20)
		if err == nil {
			err = json.Unmarshal(state.Body, &timers)
		}
		if !errors.Is(err, ErrNotFound) {
			unread = err
		}
	}
	save := func() error {
		body, err := json.Marshal(timers)
		if err != nil {
			return err
		}
		return ledger.Put(ctx, ledgerBucket, stateKey, body, "no-store")
	}
	// Clear timers for reused keys durably before they become public.
	for key := range protected {
		delete(timers, key)
	}
	if err := save(); err != nil {
		return err
	}
	if err := c.putReader(ctx, bucket, "latest.json", bytes.NewReader(next), int64(len(next)), fmt.Sprintf("%x", sha256.Sum256(next)), "public, max-age=60", "application/json", false, true); err != nil {
		return err
	}
	err = errors.Join(unread, c.retire(ctx, bucket, protected, timers), save())
	if t := (temporary{}); errors.As(err, &t) {
		slog.Warn("retention: cleanup continues in the next run", "err", err)
		return nil
	}
	return err
}

// retire deletes each payload whose timer is older than 24 hours, and starts a
// timer for each other payload that no manifest names. It stops at the first
// failure, so that an unavailable store cannot hold the writer for each payload.
func (c *Client) retire(ctx context.Context, bucket string, protected map[string]bool, timers map[string]time.Time) error {
	now := c.now().UTC()
	query := url.Values{"list-type": {"2"}}
	for {
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Contents              []struct{ Key string }
			IsTruncated           bool
			NextContinuationToken string
		}
		body, err := c.retentionRequest(ctx, http.MethodGet, bucket, "", query)
		if err != nil {
			return err
		}
		if err := xml.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, obj := range page.Contents {
			key := obj.Key
			if protected[key] || !payloadName.MatchString(key) {
				continue
			}
			if timers[key].IsZero() {
				timers[key] = now
			}
			if now.Sub(timers[key]) <= 24*time.Hour {
				continue
			}
			if _, err := c.retentionRequest(ctx, http.MethodDelete, bucket, key, nil); err != nil {
				return err
			}
			delete(timers, key)
		}
		if !page.IsTruncated {
			return nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == query.Get("continuation-token") {
			return errors.New("invalid retention listing continuation")
		}
		query.Set("continuation-token", page.NextContinuationToken)
	}
}

func (c *Client) retentionRequest(ctx context.Context, method, bucket, key string, query url.Values) (body []byte, err error) {
	u := c.objectURL(bucket, key)
	u.RawQuery = query.Encode()
	err = retry(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return err
		}
		c.sign(req, c.now().UTC())
		res, err := c.http.Do(req)
		if err != nil {
			return temporary{err}
		}
		defer res.Body.Close()
		if res.StatusCode/100 != 2 {
			return status(res.StatusCode, fmt.Errorf("%s %s/%s: %s", method, bucket, key, res.Status))
		}
		if body, err = io.ReadAll(res.Body); err != nil {
			return temporary{err}
		}
		return nil
	})
	return body, err
}
