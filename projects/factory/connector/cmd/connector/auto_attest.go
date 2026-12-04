package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/config"
	"github.com/jomcgi/homelab/projects/factory/connector/dispatch"
)

// claimFreshness bounds the age of a quiescence claim sample: two 30 s
// scrapes and a margin. kagent also refuses the delete while a claim holds,
// so the read only saves a refused request. The exporter
// always writes one series, with an empty session when no claim holds, so
// an empty answer is a stale or missing exporter, not an absent claim.
const claimFreshness = 65 * time.Second

func autoAttest(c *config.RecoveryAutoAttest) *dispatch.AutoAttest {
	if c == nil {
		return nil
	}
	return &dispatch.AutoAttest{
		Claims:   promClaimReader{base: strings.TrimSuffix(c.PrometheusURL, "/"), http: &http.Client{Timeout: 10 * time.Second}},
		Tries:    c.Tries,
		Interval: time.Duration(c.Interval),
	}
}

// promClaimReader reads kagent's quiescence claims (cnpg_quiescence_pending,
// the KagentSessionsWedged series) from Prometheus.
type promClaimReader struct {
	base string
	http *http.Client
}

// claimQuery keeps only series scraped within claimFreshness.
func claimQuery() string {
	const metric = `cnpg_quiescence_pending{job="cnpg",namespace="kagent-pg",cluster="kagent-pg"}`
	return metric + " and ((time() - timestamp(" + metric + ")) < " + strconv.Itoa(int(claimFreshness.Seconds())) + ")"
}

func (p promClaimReader) Claims(ctx context.Context) (map[string]bool, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", p.base+"/api/v1/query?query="+url.QueryEscape(claimQuery()), nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return parseClaims(resp.StatusCode, resp.Body)
}

func parseClaims(status int, body io.Reader) (map[string]bool, error) {
	var data struct {
		Status string
		Data   struct {
			Result []struct {
				Metric map[string]string
				Value  [2]any
			}
		}
	}
	if status != http.StatusOK || json.NewDecoder(body).Decode(&data) != nil || data.Status != "success" {
		return nil, errors.New("claim query failed")
	}
	claims := map[string]bool{}
	fresh := false
	for _, row := range data.Data.Result {
		raw, ok := row.Value[1].(string)
		if !ok {
			return nil, errors.New("claim query: malformed sample")
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, errors.New("claim query: malformed value")
		}
		fresh = true
		if v == 1 && row.Metric["session"] != "" {
			claims[row.Metric["session"]] = true
		}
	}
	if !fresh {
		return nil, errors.New("claim query: no sample")
	}
	return claims, nil
}
