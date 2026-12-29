package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"google.golang.org/grpc/codes"
)

func makeTokenWithExp(t *testing.T, exp time.Time) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	payload, err := json.Marshal(map[string]any{"exp": exp.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func TestVerifyServiceCaller(t *testing.T) {
	now := time.Date(2026, 12, 24, 20, 0, 0, 0, time.UTC)
	validTok := makeTokenWithExp(t, now.Add(time.Hour))
	expiredTok := makeTokenWithExp(t, now.Add(-time.Minute))

	var respBody map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Spec struct {
				Token     string   `json:"token"`
				Audiences []string `json:"audiences"`
			} `json:"spec"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(respBody)
	}))
	defer srv.Close()

	b, _ := setup(t, ateapi.ActorState_ACTOR_STATE_RUNNING)
	b.now = func() time.Time { return now }
	b.cfg.ServiceCallers = map[string]string{"roam-broker/roam-broker": "roam_ui"}

	svcVerifier, err := newKubeServiceVerifier(kubeServiceVerifierConfig{
		url:      srv.URL,
		audience: "session-mesh-service",
		allowed:  b.cfg.ServiceCallers,
		client:   srv.Client(),
		now:      b.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.serviceVerifier = svcVerifier

	// Valid pod-bound ServiceAccount token authenticates as roam_ui.
	respBody = map[string]any{
		"status": map[string]any{
			"authenticated": true,
			"audiences":     []string{"session-mesh-service"},
			"user": map[string]any{
				"username": "system:serviceaccount:roam-broker:roam-broker",
				"extra": map[string]any{
					"authentication.kubernetes.io/pod-name": []string{"roam-broker-abc"},
					"authentication.kubernetes.io/pod-uid":  []string{"pod-uid-123"},
				},
			},
		},
	}
	res, err := b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: validTok})
	if err != nil {
		t.Fatalf("VerifyCaller valid service token: %v", err)
	}
	p := res.GetPrincipal()
	if p.GetTenantId() != "homelab" || p.GetActorId() != "svc:roam-broker:roam-broker" || p.GetZone() != "roam_ui" {
		t.Fatalf("unexpected principal: %+v", p)
	}
	// An app can name the zone of a service in its admin groups.
	if !slices.Equal(p.GetGroups(), []string{"mesh-zone:roam_ui"}) {
		t.Fatalf("unexpected groups: %v", p.GetGroups())
	}
	if p.GetRuntimeBinding().GetActivationId() != "pod-uid-123" || p.GetRuntimeBinding().GetRuntimeRef() != "roam-broker/roam-broker/roam-broker-abc" {
		t.Fatalf("unexpected binding: %+v", p.GetRuntimeBinding())
	}
	if len(p.GetAttestedTopics()) != 2 || p.GetAttestedTopics()[0].GetKey() != "roam_ui" || p.GetAttestedTopics()[1].GetKey() != "roam-broker/roam-broker" {
		t.Fatalf("unexpected topics: %+v", p.GetAttestedTopics())
	}

	// Expired token is rejected.
	_, err = b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: expiredTok})
	requireCode(t, err, codes.Unauthenticated)

	// Wrong audience is rejected.
	respBody["status"].(map[string]any)["audiences"] = []string{"other-audience"}
	_, err = b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: validTok})
	requireCode(t, err, codes.Unauthenticated)

	// Unlisted ServiceAccount is rejected.
	respBody["status"].(map[string]any)["audiences"] = []string{"session-mesh-service"}
	respBody["status"].(map[string]any)["user"].(map[string]any)["username"] = "system:serviceaccount:default:other"
	_, err = b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: validTok})
	requireCode(t, err, codes.Unauthenticated)

	// Missing pod-name is rejected.
	respBody["status"].(map[string]any)["user"].(map[string]any)["username"] = "system:serviceaccount:roam-broker:roam-broker"
	respBody["status"].(map[string]any)["user"].(map[string]any)["extra"] = map[string]any{}
	_, err = b.VerifyCaller(t.Context(), &meshv1.VerifyCallerRequest{Credential: validTok})
	requireCode(t, err, codes.Unauthenticated)

	// Human/admin zones cannot be assigned in ServiceCallers.
	for _, zone := range []string{"human_operator", "custom_admin"} {
		_, err := newBridge(Config{
			RouterBaseURL:   "https://example.org",
			ZoneMap:         map[string]string{"dev": "coder"},
			ServiceCallers:  map[string]string{"roam-broker/roam-broker": zone},
			HumanAdminZones: []string{"custom_admin"},
		}, nil, nil)
		if err == nil {
			t.Fatalf("accepted service caller mapping to %s", zone)
		}
	}
}
