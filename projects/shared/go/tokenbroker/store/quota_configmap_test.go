package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/shared/go/tokenbroker/quota"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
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
