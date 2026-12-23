package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func isUpload(r *http.Request) bool {
	return r.Method == http.MethodPut || r.URL.Path == "/v1/commit"
}

func quickClient(t *testing.T, url string) *ArtifactsClient {
	t.Helper()
	client, err := NewArtifactsClient(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	client.retryBase = time.Millisecond
	return client
}

func commandTurn(t *testing.T, script string, lifetime int) (*mockArtifactsServer, http.Handler, Config) {
	t.Helper()
	mock, srv := newMockArtifactsServer(Assignment{
		TurnID:             "turn-outage",
		Role:               "spike",
		CLI:                "command",
		Command:            []string{"/bin/sh", "-c", script},
		MaxLifetimeSeconds: lifetime,
	}, nil)
	t.Cleanup(srv.Close)
	return mock, srv.Config.Handler, Config{
		WorkspaceDir: filepath.Join(t.TempDir(), "workspace"),
		WorkDir:      filepath.Join(t.TempDir(), "work"),
	}
}

func TestTurnKeepsItsBundleThroughAnOutage(t *testing.T) {
	mock, handler, cfg := commandTurn(t, "echo paid", 60)
	const away = 8
	var uploads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isUpload(r) && uploads.Add(1) <= away {
			http.Error(w, "no healthy upstream", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	client := quickClient(t, srv.URL)
	if err := RunTurn(context.Background(), cfg, client); err != nil {
		t.Fatalf("the turn is lost after %d uploads: %v", uploads.Load(), err)
	}
	if mock.committed == nil || uploads.Load() <= away {
		t.Fatalf("commit = %+v after %d uploads", mock.committed, uploads.Load())
	}
	if left := time.Until(client.giveUp); left < uploadWindow {
		t.Errorf("the upload had %s after the time of the turn, want %s", left, uploadWindow)
	}
}

func TestModelGetsTheTimeThatTheStartLeaves(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "model-ran")
	_, handler, cfg := commandTurn(t, "touch "+marker, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/assignment" {
			time.Sleep(GracefulDeadline(3))
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	err := RunTurn(context.Background(), cfg, quickClient(t, srv.URL))
	if err == nil || !strings.Contains(err.Error(), "no time for the model") {
		t.Errorf("RunTurn = %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the model started without time")
	}
}

func TestUploadTriesAgainOnlyInAnOutage(t *testing.T) {
	for _, tc := range []struct {
		status int
		window time.Duration
		again  bool
	}{
		{http.StatusBadRequest, time.Minute, false},
		{http.StatusUnauthorized, time.Minute, true},
		{http.StatusForbidden, time.Minute, false},
		{http.StatusNotFound, time.Minute, false},
		{http.StatusRequestTimeout, time.Minute, true},
		{http.StatusConflict, time.Minute, false},
		{http.StatusTooManyRequests, time.Minute, true},
		{http.StatusInternalServerError, time.Minute, true},
		{http.StatusBadGateway, time.Minute, true},
		{http.StatusBadGateway, 0, false},
	} {
		t.Run(strconv.Itoa(tc.status)+" for "+tc.window.String(), func(t *testing.T) {
			var tries atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tries.Add(1) == 1 {
					w.WriteHeader(tc.status)
				}
			}))
			defer srv.Close()
			client := quickClient(t, srv.URL)
			client.giveUp = time.Now().Add(tc.window)

			_, putErr := client.PutBlob(context.Background(), "result.json", []byte("{}"))
			putTries := tries.Swap(0)
			commitErr := client.Commit(context.Background(), Manifest{TurnID: "t1"})
			want := int32(1)
			if tc.again {
				want = 2
			}
			if putTries != want || (putErr == nil) != tc.again {
				t.Errorf("PutBlob = %v after %d tries", putErr, putTries)
			}
			if tries.Load() != want || (commitErr == nil) != tc.again {
				t.Errorf("Commit = %v after %d tries", commitErr, tries.Load())
			}
		})
	}
}

func TestGetInputReadsABrokenBodyAgain(t *testing.T) {
	want := bytes.Repeat([]byte("bundle"), 20_000)
	var tries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(want)))
		if tries.Add(1) == 1 {
			_, _ = w.Write(want[:len(want)/2])
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(want)
	}))
	defer srv.Close()

	var got bytes.Buffer
	found, err := quickClient(t, srv.URL).GetInput(context.Background(), "base.bundle", &got)
	if err != nil || !found || !bytes.Equal(got.Bytes(), want) {
		t.Errorf("GetInput = %v, %v with %d of %d bytes", found, err, got.Len(), len(want))
	}
}

func TestBackoffHasLimits(t *testing.T) {
	client := &ArtifactsClient{retryBase: 250 * time.Millisecond}
	for attempt := range 200 {
		if wait := client.backoff(attempt); wait < client.retryBase || wait > 5*time.Second {
			t.Fatalf("backoff(%d) = %s", attempt, wait)
		}
	}
}
