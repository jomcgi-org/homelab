package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sort"
	"time"

	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

const peerQueuePort = "8097"

var peerHTTP = &http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// A headless Service returns individual pod addresses. Its peer-only port
// serves the local view so fan-out cannot recurse into the connector API.
func peerQueues(ctx context.Context, name string) (review.QueueSnapshot, error) {
	ips, err := net.DefaultResolver.LookupHost(ctx, name)
	if err != nil || len(ips) == 0 {
		return review.QueueSnapshot{}, errors.New("no reviewer peers")
	}
	sort.Strings(ips)
	var parts []review.QueueSnapshot
	pods := map[string]bool{}
	for _, ip := range ips {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(ip, peerQueuePort)+review.QueuePath, nil)
		if err != nil {
			return review.QueueSnapshot{}, err
		}
		res, err := peerHTTP.Do(req)
		if err != nil {
			return review.QueueSnapshot{}, err
		}
		var part review.QueueSnapshot
		err = json.NewDecoder(res.Body).Decode(&part)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK {
			return review.QueueSnapshot{}, errors.New("peer queue unavailable")
		}
		pod := res.Header.Get("X-Reviewer-Pod")
		if pod == "" {
			return review.QueueSnapshot{}, errors.New("peer missing pod identity")
		}
		if !pods[pod] {
			pods[pod] = true
			parts = append(parts, part)
		}
	}
	return combineQueues(parts), nil
}

func combineQueues(parts []review.QueueSnapshot) review.QueueSnapshot {
	if len(parts) == 1 {
		return parts[0]
	}
	// Independent schedulers have no global waiting position. Prefer an
	// active worker to a cached quota or waiting observation on another pod.
	q := review.QueueSnapshot{Complete: len(parts) > 0, Waiting: []review.QueueEntry{}, QuotaHeld: []review.QueueEntry{}, Active: []review.ActiveReview{}}
	seen := map[review.ActiveReview]bool{}
	for _, p := range parts {
		q.Complete = q.Complete && (p.Complete || p.OnlyClaimGaps)
		q.Capacity += p.Capacity
		if q.ObservedAt.IsZero() || p.ObservedAt.Before(q.ObservedAt) {
			q.ObservedAt = p.ObservedAt
		}
		for _, a := range p.Active {
			if !seen[a] {
				seen[a] = true
				q.Active = append(q.Active, a)
			}
		}
	}
	q.InFlight = len(q.Active)
	add := func(dst *[]review.QueueEntry, entries []review.QueueEntry) {
		for _, e := range entries {
			k := review.ActiveReview{Repository: e.Repository, PullRequest: e.PullRequest, Head: e.Head}
			if !seen[k] {
				seen[k] = true
				e.Position = 0
				*dst = append(*dst, e)
			}
		}
	}
	for _, p := range parts {
		add(&q.QuotaHeld, p.QuotaHeld)
	}
	for _, p := range parts {
		add(&q.Waiting, p.Waiting)
	}
	// Only full observations without read errors can establish an idle head.
	// Live occupancy also establishes the owner, even between passes.
	observedBy := map[review.ActiveReview]int{}
	for i, p := range parts {
		record := func(head review.ActiveReview) {
			if prev, ok := observedBy[head]; ok && prev != i {
				observedBy[head] = -1
			} else {
				observedBy[head] = i
			}
		}
		for _, head := range p.Active {
			record(head)
		}
		for _, head := range p.ObservedHeads {
			record(head)
		}
	}
	for i, p := range parts {
		for _, missing := range p.SkippedClaims {
			if peer, ok := observedBy[missing]; !ok || peer == i {
				q.Complete = false
			}
		}
	}

	return q
}

func sharedQueue(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		w.Header().Set("Cache-Control", "no-store")
		q, err := peerQueues(ctx, name)
		if err != nil {
			http.Error(w, "review queue unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(q)
	}
}
