package main

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

type resumeProbe struct {
	actorAPI
	resumed bool
}

func (p *resumeProbe) Resume(_ context.Context, name string) (actor, error) {
	p.resumed = true
	return actor{Name: name}, nil
}

func TestResumeRequiresAttachedPolicy(t *testing.T) {
	for _, attachErr := range []error{nil, errors.New("policy refused")} {
		probe := new(resumeProbe)
		attached := false
		api := policyAPI{probe, func(_ context.Context, name string) error {
			if name != "child" || probe.resumed {
				t.Fatal("attachment must precede child resume")
			}
			attached = true
			return attachErr
		}}
		_, err := api.Resume(context.Background(), "child")
		if !attached || !errors.Is(err, attachErr) || probe.resumed != (attachErr == nil) {
			t.Fatalf("attach=%v resume=%v err=%v", attachErr, probe.resumed, err)
		}
	}
}

func TestCanceledPolicyAttachment(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	probe := new(resumeProbe)
	api := policyAPI{probe, func(ctx context.Context, _ string) error { return ctx.Err() }}
	got, err := api.Resume(ctx, "child")
	if !errors.Is(err, context.Canceled) || probe.resumed || got != (actor{}) {
		t.Fatalf("Resume = (%v, %v), called backend = %v", got, err, probe.resumed)
	}
}

func TestScanEndpointRestrictions(t *testing.T) {
	handler := new(gate).handler()
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/scan", 405},
		{"DELETE", "/scan", 405},
		{"POST", "/scan/child", 404},
		{"GET", "/metrics", 404},
		{"GET", "/readyz", 404},
		{"GET", "/healthz", 404},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d", w.Code, tc.status)
			}
		})
	}
}

func TestScanBodyAdmission(t *testing.T) {
	// Saturate the only slot with zero queue wait. A valid body reaches
	// admission and is shed, while invalid bodies must fail before admission.
	g := newGate(config{MaxBody: 3, MaxInFlight: 1, DefaultDeadline: time.Minute}, nil, nil, newMetrics(), nil)
	g.slots <- struct{}{}
	for _, tc := range []struct {
		name    string
		body    io.Reader
		length  int64
		status  int
		outcome string
		close   bool
	}{
		{"empty", strings.NewReader(""), 0, 400, outcomeBadRequest, false},
		{"truncated", iotest.ErrReader(io.ErrUnexpectedEOF), -1, 400, outcomeBadRequest, false},
		{"known oversize", iotest.ErrReader(io.ErrUnexpectedEOF), 4, 413, outcomeOversize, true},
		{"streamed oversize", strings.NewReader("abcd"), -1, 413, outcomeOversize, false},
		{"opaque bytes at limit", strings.NewReader("\xff\x00{"), -1, 503, outcomeShed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/scan", tc.body)
			req.ContentLength = tc.length
			w := httptest.NewRecorder()
			g.handler().ServeHTTP(w, req)
			if w.Code != tc.status || w.Body.String() != tc.outcome+"\n" || (w.Header().Get("Connection") == "close") != tc.close {
				t.Fatalf("status=%d body=%q Connection=%q", w.Code, w.Body.String(), w.Header().Get("Connection"))
			}
		})
	}
}

func TestDeadlineBoundaries(t *testing.T) {
	g := gate{cfg: config{DefaultDeadline: 10 * time.Millisecond, MaxDeadline: 50 * time.Millisecond}}
	for _, tc := range []struct {
		header string
		want   time.Duration
		ok     bool
	}{
		{"", 10 * time.Millisecond, true},
		{"1", time.Millisecond, true},
		{"50", 50 * time.Millisecond, true},
		{"9223372036854775807", 50 * time.Millisecond, true},
		{"9223372036854775808", 0, false},
		{"0", 0, false},
		{"-1", 0, false},
		{"1.5", 0, false},
	} {
		req := httptest.NewRequest("POST", "/scan", nil)
		req.Header.Set("X-Deadline-Ms", tc.header)
		if got, ok := g.deadline(req); got != tc.want || ok != tc.ok {
			t.Errorf("deadline(%q) = (%v, %v), want (%v, %v)", tc.header, got, ok, tc.want, tc.ok)
		}
	}
}
