package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/intsecaudit"
	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
)

// Each service owns one ConfigMap. Callers receive opaque handles for the
// claim and its individual release, never the map or its resourceVersion.
type reminderWriterService struct {
	maps               core.ConfigMapInterface
	name               string
	mu                 sync.Mutex
	owner, reservation string
	reserve            intsecaudit.ReserveReminder
	release            func(context.Context) error
	until              time.Time
}

func serveReminderWriter(name string) error {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	client, err := core.NewForConfig(cfg)
	if err != nil {
		return err
	}
	ns, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
	if err != nil {
		return err
	}
	srv := http.Server{Addr: ":8080", Handler: &reminderWriterService{maps: client.ConfigMaps(strings.TrimSpace(string(ns))), name: name}, ReadTimeout: 5 * time.Second, WriteTimeout: 2 * time.Minute}
	return srv.ListenAndServe()
}

func (s *reminderWriterService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256))
	if err != nil || len(data) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := r.Context()
	var handle string
	token := r.Header.Get("Authorization")
	switch r.URL.Path {
	case "/claim":
		if s.release != nil && time.Now().Before(s.until) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		reserve, err := claimReminderWriter(ctx, s.maps, s.name, string(data))
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.owner = rand.Text()
		s.reserve = reserve
		s.release = nil
		handle = s.owner
	case "/reserve":
		if s.reserve == nil || token != "Bearer "+s.owner || s.release != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		bounded, cancel := context.WithTimeout(ctx, kagent.CoderSendTimeout)
		defer cancel()
		release, err := s.reserve(bounded, string(data))
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.release = release
		s.until = time.Now().Add(kagent.CoderSendTimeout)
		s.reservation = rand.Text()
		handle = s.reservation
	case "/release":
		if s.release == nil || token != "Bearer "+s.reservation {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if err := s.release(ctx); err != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		s.release = nil
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, handle)
}

func remoteReminderWriter(ctx context.Context, url, run string) (intsecaudit.ReserveReminder, error) {
	client := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	call := func(ctx context.Context, path, token, body string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+path, strings.NewReader(body))
		if err != nil {
			return "", err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", errors.New("reminder writer refused " + path)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 256))
		return string(data), err
	}
	owner, err := call(ctx, "/claim", "", run)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, id string) (func(context.Context) error, error) {
		reservation, err := call(ctx, "/reserve", owner, id)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context) error { _, err := call(ctx, "/release", reservation, "release"); return err }, nil
	}, nil
}

func claimReminderWriter(ctx context.Context, maps core.ConfigMapInterface, name, runID string) (intsecaudit.ReserveReminder, error) {
	record, err := maps.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	// Once observed, a reservation can remain live for at most the send
	// timeout. Waiting locally avoids comparing clocks across pods. The
	// update below still requires the observed resourceVersion.
	if record.Data["reserved"] == "true" {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(kagent.CoderSendTimeout):
		}
	}
	record.Data = map[string]string{"run": runID, "previousVersion": record.ResourceVersion}
	record, err = maps.Update(ctx, record, metav1.UpdateOptions{})
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, id string) (func(context.Context) error, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > kagent.CoderSendTimeout {
			return nil, errors.New("reminder send requires a bounded deadline")
		}
		next := record.DeepCopy()
		next.Data["reserved"] = "true"
		next.Data["messageID"] = id
		next.Data["previousVersion"] = record.ResourceVersion
		updated, err := maps.Update(ctx, next, metav1.UpdateOptions{})
		if err != nil {
			return nil, err
		}
		record = updated
		return func(ctx context.Context) error {
			done := updated.DeepCopy()
			delete(done.Data, "reserved")
			released, err := maps.Update(ctx, done, metav1.UpdateOptions{})
			if err == nil {
				record = released
			}
			return err
		}, nil
	}, nil
}
