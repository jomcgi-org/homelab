package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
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
	maps core.ConfigMapInterface
	name string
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
	if r.URL.Path != "/claim" && r.URL.Path != "/reserve" && r.URL.Path != "/release" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if r.URL.Path != "/claim" && (!bearer || token == "") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	handle, err := s.transition(r.Context(), r.URL.Path, token, string(data))
	if err != nil {
		w.WriteHeader(http.StatusConflict)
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

func (s *reminderWriterService) transition(ctx context.Context, path, token, body string) (string, error) {
	record, err := s.maps.Get(ctx, s.name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	var handle string
	var signer ed25519.PrivateKey
	switch path {
	case "/claim":
		if record.Data["reserved"] == "true" {
			// The timestamp only permits an early refusal. Recovery still waits a
			// full local send timeout and compares the original resourceVersion.
			until, _ := time.Parse(time.RFC3339Nano, record.Data["reservedUntil"])
			if time.Now().Before(until) {
				return "", errors.New("reservation active")
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(kagent.CoderSendTimeout):
			}
		}
		handle = rand.Text()
		sum := sha256.Sum256([]byte(handle))
		record.Data = map[string]string{"run": body, "ownerHash": hex.EncodeToString(sum[:])}
	case "/reserve":
		sum := sha256.Sum256([]byte(token))
		if record.Data["ownerHash"] != hex.EncodeToString(sum[:]) || record.Data["reserved"] == "true" {
			return "", errors.New("invalid reminder claim")
		}
		record.Data["reserved"] = "true"
		record.Data["reservedUntil"] = time.Now().Add(kagent.CoderSendTimeout).UTC().Format(time.RFC3339Nano)
		// Only the verification key survives dispatch. The handle signs
		// the version assigned by the API, so another replica can release
		// exactly that reservation without storing a bearer credential.
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", err
		}
		signer = private
		record.Data["releasePublicKey"] = hex.EncodeToString(public)
		record.Data["messageID"] = body
	case "/release":
		key, _ := hex.DecodeString(record.Data["releasePublicKey"])
		signature, _ := hex.DecodeString(token)
		if len(key) != ed25519.PublicKeySize || record.Data["reserved"] != "true" || !ed25519.Verify(key, []byte(record.ResourceVersion), signature) {
			return "", errors.New("stale reminder reservation")
		}
		delete(record.Data, "reserved")
		delete(record.Data, "reservedUntil")
		delete(record.Data, "releasePublicKey")
	default:
		return "", errors.New("unknown writer operation")
	}
	record.Data["previousVersion"] = record.ResourceVersion
	updated, err := s.maps.Update(ctx, record, metav1.UpdateOptions{})
	if err != nil {
		return "", err
	}
	if path == "/reserve" {
		handle = hex.EncodeToString(ed25519.Sign(signer, []byte(updated.ResourceVersion)))
	}
	return handle, nil
}
