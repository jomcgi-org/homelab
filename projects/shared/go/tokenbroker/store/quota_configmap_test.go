package store

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestQuotaStateStoreLoadAndCompareAndSwap(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "broker-quota", Namespace: "embervm", ResourceVersion: "1"},
		Data:       map[string]string{quotaStateKey: `{"version":1}`},
	})
	store := &QuotaStateStore{Client: client, Namespace: "embervm", Name: "broker-quota"}
	data, revision, err := store.Load()
	if err != nil || string(data) != `{"version":1}` || revision != "1" {
		t.Fatalf("Load() = %q, %q, %v", data, revision, err)
	}
	newRevision, err := store.CompareAndSwap(revision, []byte(`{"version":1,"providers":{},"grants":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if newRevision == "" {
		t.Fatal("CompareAndSwap returned an empty revision")
	}
	stored, _, err := store.Load()
	if err != nil || string(stored) != `{"version":1,"providers":{},"grants":{}}` {
		t.Fatalf("stored state = %q, %v", stored, err)
	}
	if _, err := store.CompareAndSwap("stale", []byte(`{}`)); !errors.Is(err, quota.ErrPersistenceConflict) {
		t.Fatalf("stale CompareAndSwap error = %v", err)
	}
}

// silentAPI does not answer requests of one method.
type silentAPI struct{ method string }

func (s silentAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == s.method {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	body := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"quota","resourceVersion":"1"}}`
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestQuotaStateStoreStopsWaitingForTheAPIServer(t *testing.T) {
	load := func(s *QuotaStateStore) error { _, _, err := s.Load(); return err }
	swap := func(s *QuotaStateStore) error {
		_, err := s.CompareAndSwap("1", []byte(`{"version":1,"providers":{},"grants":{}}`))
		return err
	}
	for _, tc := range []struct {
		name, method string
		call         func(*QuotaStateStore) error
	}{
		{"load", http.MethodGet, load},
		{"read before the swap", http.MethodGet, swap},
		{"swap", http.MethodPut, swap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://api.invalid", Transport: silentAPI{tc.method}})
				if err != nil {
					t.Fatal(err)
				}
				begin := time.Now()
				err = tc.call(&QuotaStateStore{Client: client, Namespace: "factory", Name: "quota"})
				if waited := time.Since(begin); !errors.Is(err, context.DeadlineExceeded) || waited != RequestTimeout {
					t.Fatalf("stopped after %s: %v", waited, err)
				}
			})
		})
	}
}

func TestQuotaStateStoreMissingObjectIsUnavailable(t *testing.T) {
	store := &QuotaStateStore{Client: fake.NewSimpleClientset(), Namespace: "embervm", Name: "missing"}
	_, _, err := store.Load()
	if !apierrors.IsNotFound(err) {
		t.Fatalf("Load error = %v, want NotFound", err)
	}
}

func TestQuotaPlanReloadAndDowngrade(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "quota", Namespace: "factory"}})
	backend := &QuotaStateStore{Client: client, Namespace: "factory", Name: "quota"}
	s, err := quota.NewPersistentStore(backend)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.PutAccountGrant("grant", "codex", "acct", quota.Observation{PlanType: "team"}, now); err != nil {
		t.Fatal(err)
	}
	if s.GetGrant("grant").Observed {
		t.Fatal("plan-only write created quota windows")
	}
	if err := s.PutAccountGrant("grant", "codex", "acct", quota.Observation{Status: "rejected", ObservedAt: now.Format(time.RFC3339)}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	s, err = quota.NewPersistentStore(backend)
	if err != nil || s.GrantPlan("grant", "acct") != "team" || s.GrantPlan("grant", "replacement") != "" {
		t.Fatal("plan did not survive reload", err)
	}
	cm, err := client.CoreV1().ConfigMaps("factory").Get(t.Context(), "quota", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cm.Data[quotaStateKey], "plan_type") {
		t.Fatal("plan leaked into legacy snapshot")
	}
	cm.Data[quotaStateKey] = strings.ReplaceAll(cm.Data[quotaStateKey], "rejected", "allowed")
	if _, err := client.CoreV1().ConfigMaps("factory").Update(t.Context(), cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	s, err = quota.NewPersistentStore(backend)
	if err != nil || s.GetGrant("grant").Status != "allowed" || s.GrantPlan("grant", "acct") != "" {
		t.Fatal("legacy snapshot lost observation", err)
	}
}
