package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

func modelDigest(runs []modelRun) string {
	data, _ := json.Marshal(runs)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// The service reads the immutable blobs itself. Only its loopback sidecar's
// execution can corroborate a run. It returns the sidecar's receipts. A run
// names (head, mode, config, input). An agent receipt also claims a status
// and invariant, which must match; a service-derived run claims none. The
// sidecar's trace is the evidence, so a damaged agent copy of a trace cannot
// hide a counterexample. A receipt with any other status (truncated, out of
// memory, timed out) fails applyModelRuns, so it is never a pass.
func (e *Engine) verifyModelRuns(ctx context.Context, b *Binding, head string, runs []modelRun) ([]modelRun, error) {
	seen := map[string]bool{}
	for _, run := range runs {
		key := run.Mode + "/" + run.Config + "/" + run.Input
		if !validModelRun(head, run) || seen[key] {
			return nil, errors.New("invalid, stale or duplicate model evidence")
		}
		seen[key] = true
	}
	if len(runs) == 0 {
		return nil, nil
	}
	if e.modelSlot != nil {
		select {
		case e.modelSlot <- struct{}{}:
			defer func() { <-e.modelSlot }()
		case <-ctx.Done():
			return nil, errors.New("checker queue: " + ctx.Err().Error())
		}
	}
	endpoint := e.cfg.modelVerifierURL
	if endpoint == "" {
		endpoint = "http://127.0.0.1:8097"
	}
	client := http.Client{Timeout: 1225 * time.Second}
	cache := map[string][]byte{}
	verified := make([]modelRun, 0, len(runs))
	for _, run := range runs {
		blobs := map[string][]byte{}
		m := modelForConfig(run.Config)
		for _, name := range []string{m.name + ".tla", run.Config, run.Input, m.module} {
			if name == "" {
				continue
			}
			path := m.dir + name
			if name == m.module {
				path = "bazel/tla/packs/" + name
			}
			if _, ok := cache[path]; !ok {
				data, err := e.gh.FileContent(ctx, b.repo(), path, head)
				if err != nil {
					return nil, errors.New("cannot read model input at the reviewed head")
				}
				cache[path] = data
			}
			blobs[name] = cache[path]
		}
		payload, err := json.Marshal(struct {
			Head, Mode, Config, Input string
			Blobs                     map[string][]byte
		}{head, run.Mode, run.Config, run.Input, blobs})
		if err != nil {
			return nil, err
		}
		resp, err := requestModelCheck(ctx, &client, endpoint, payload)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
		resp.Body.Close()
		var actual modelRun
		if err != nil || len(data) > 65536 || resp.StatusCode != 200 || json.Unmarshal(data, &actual) != nil {
			return nil, errors.New("checker receipt missing or incomplete")
		}
		// A run the service derived has no claimed result and takes the
		// sidecar's verdict. An agent's claimed result must match it.
		if actual.Head != head || actual.Mode != run.Mode || actual.Config != run.Config || actual.Input != run.Input ||
			(run.Status != "" && (actual.Status != run.Status || actual.Invariant != run.Invariant)) || (actual.Status == "violation") != (actual.Trace != "") {
			return nil, errors.New("checker receipt inconsistent with the reported run")
		}
		verified = append(verified, actual)
	}
	return verified, nil
}

// Busy replies have no checker process. Retry admission for up to one large
// run, giving each admitted request its own full execution deadline.
func requestModelCheck(ctx context.Context, client *http.Client, endpoint string, payload []byte) (*http.Response, error) {
	until := time.Now().Add(1225 * time.Second)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("checker unavailable")
		}
		if resp.StatusCode != http.StatusServiceUnavailable {
			return resp, nil
		}
		resp.Body.Close()
		if time.Until(until) < time.Second {
			return nil, errors.New("checker admission timed out")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
