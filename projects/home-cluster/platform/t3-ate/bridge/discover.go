package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	defaultAgentDiscoveryTTL     = 30 * time.Second
	defaultAgentDiscoveryTimeout = 10 * time.Second
	maxAgentDiscoveryPages       = 20
	maxAgentListBodyBytes        = 8 << 20 // 8 MiB per page
)

// AgentDiscoverer dynamically enumerates cluster kagent Agent CRDs.
type AgentDiscoverer interface {
	ListAgents(ctx context.Context) ([]protocol.AgentDescriptor, error)
}

// KubeAgentDiscovererConfig configures KubeAgentDiscoverer.
type KubeAgentDiscovererConfig struct {
	APIServerURL    string
	CallerTokenFile string
	CAFile          string
	CacheTTL        time.Duration
	HTTPClient      *http.Client
	Now             func() time.Time
}

// KubeAgentDiscoverer lists api.kagent.dev/v1alpha3 Agent resources directly
// from the Kubernetes API server with short-lived in-memory caching.
type KubeAgentDiscoverer struct {
	baseURL         string
	callerTokenFile string
	cacheTTL        time.Duration
	client          *http.Client
	now             func() time.Time

	fetchMu   sync.Mutex
	cacheMu   sync.RWMutex
	cached    []protocol.AgentDescriptor
	expiresAt time.Time
	hasCache  bool
}

// NewKubeAgentDiscoverer constructs a validated KubeAgentDiscoverer.
func NewKubeAgentDiscoverer(cfg KubeAgentDiscovererConfig) (*KubeAgentDiscoverer, error) {
	baseURL, err := normalizeKubeAPIURL(cfg.APIServerURL)
	if err != nil {
		return nil, err
	}

	callerTokenFile := strings.TrimSpace(cfg.CallerTokenFile)
	if callerTokenFile == "" {
		return nil, fmt.Errorf("bridge: kube caller token file is required")
	}

	ttl := cfg.CacheTTL
	if ttl <= 0 {
		ttl = defaultAgentDiscoveryTTL
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient, err = newKubeHTTPClient(cfg.CAFile, defaultAgentDiscoveryTimeout)
		if err != nil {
			return nil, err
		}
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &KubeAgentDiscoverer{
		baseURL:         baseURL,
		callerTokenFile: callerTokenFile,
		cacheTTL:        ttl,
		client:          httpClient,
		now:             nowFn,
	}, nil
}

type kubeAgentList struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []kubeAgentItem `json:"items"`
}

type kubeAgentItem struct {
	Metadata struct {
		Name              string `json:"name"`
		Namespace         string `json:"namespace"`
		DeletionTimestamp string `json:"deletionTimestamp,omitempty"`
	} `json:"metadata"`
	Spec struct {
		HarnessRef struct {
			Name string `json:"name"`
		} `json:"harnessRef"`
		Template struct {
			Inline *struct {
				Description string `json:"description"`
			} `json:"inline,omitempty"`
		} `json:"template"`
	} `json:"spec"`
}

// ListAgents returns the current cluster kagent Agents, serving from a
// short-lived cache when fresh.
func (d *KubeAgentDiscoverer) ListAgents(ctx context.Context) ([]protocol.AgentDescriptor, error) {
	now := d.now()
	d.cacheMu.RLock()
	if d.hasCache && now.Before(d.expiresAt) {
		out := cloneAgentDescriptors(d.cached)
		d.cacheMu.RUnlock()
		return out, nil
	}
	d.cacheMu.RUnlock()

	d.fetchMu.Lock()
	defer d.fetchMu.Unlock()

	now = d.now()
	d.cacheMu.RLock()
	if d.hasCache && now.Before(d.expiresAt) {
		out := cloneAgentDescriptors(d.cached)
		d.cacheMu.RUnlock()
		return out, nil
	}
	d.cacheMu.RUnlock()

	agents, err := d.fetchAll(ctx)
	if err != nil {
		return nil, err
	}

	d.cacheMu.Lock()
	d.cached = cloneAgentDescriptors(agents)
	d.expiresAt = d.now().Add(d.cacheTTL)
	d.hasCache = true
	d.cacheMu.Unlock()

	return agents, nil
}

func (d *KubeAgentDiscoverer) fetchAll(ctx context.Context) ([]protocol.AgentDescriptor, error) {
	callerToken, err := readKubeCallerToken(d.callerTokenFile)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{})
	var out []protocol.AgentDescriptor
	var continueTok string

	for page := 0; page < maxAgentDiscoveryPages; page++ {
		endpoint := d.baseURL + "/apis/api.kagent.dev/v1alpha3/agents?limit=500"
		if continueTok != "" {
			endpoint += "&continue=" + url.QueryEscape(continueTok)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("bridge: build agent discovery request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+callerToken)
		req.Header.Set("Accept", "application/json")

		resp, err := d.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("bridge: list kagent agents: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAgentListBodyBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("bridge: read kagent agents response: %w", readErr)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var statusErr struct {
				Message string `json:"message"`
				Reason  string `json:"reason"`
			}
			if json.Unmarshal(body, &statusErr) == nil && statusErr.Message != "" {
				return nil, fmt.Errorf("bridge: list kagent agents failed (%d %s): %s", resp.StatusCode, statusErr.Reason, statusErr.Message)
			}
			return nil, fmt.Errorf("bridge: list kagent agents failed (%d %s)", resp.StatusCode, http.StatusText(resp.StatusCode))
		}

		var list kubeAgentList
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, fmt.Errorf("bridge: decode kagent agents list: %w", err)
		}

		for _, item := range list.Items {
			if strings.TrimSpace(item.Metadata.DeletionTimestamp) != "" {
				continue
			}
			ns := strings.TrimSpace(item.Metadata.Namespace)
			name := strings.TrimSpace(item.Metadata.Name)
			id := protocol.AgentID(ns, name)
			if _, _, err := protocol.ParseAgentID(id); err != nil {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}

			var desc string
			if item.Spec.Template.Inline != nil {
				desc = strings.TrimSpace(item.Spec.Template.Inline.Description)
			}
			out = append(out, protocol.AgentDescriptor{
				ID:          id,
				Namespace:   ns,
				Name:        name,
				Atespace:    ns,
				DisplayName: id,
				Description: desc,
				Harness:     strings.TrimSpace(item.Spec.HarnessRef.Name),
			})
		}

		next := strings.TrimSpace(list.Metadata.Continue)
		if next == "" || next == continueTok {
			break
		}
		continueTok = next
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func cloneAgentDescriptors(in []protocol.AgentDescriptor) []protocol.AgentDescriptor {
	if len(in) == 0 {
		return nil
	}
	out := make([]protocol.AgentDescriptor, len(in))
	for i, a := range in {
		if len(a.RepoPatterns) > 0 {
			pats := make([]string, len(a.RepoPatterns))
			copy(pats, a.RepoPatterns)
			a.RepoPatterns = pats
		}
		out[i] = a
	}
	return out
}
