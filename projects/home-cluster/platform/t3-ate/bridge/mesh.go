package bridge

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

// MeshClient uses a dedicated operator credential. Only the mesh verifier
// assigns the caller's zone. Never send a caller-supplied identity.
type MeshClient struct {
	endpoint, tokenFile string
	http                *http.Client
}

func internalMeshHost(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || host == "127.0.0.1" ||
		strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
}

func NewMeshClient(endpoint, tokenFile, caFile string) (*MeshClient, error) {
	if endpoint == "" && tokenFile == "" && caFile == "" {
		return nil, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || tokenFile == "" {
		return nil, errors.New("mesh requires an endpoint and operator token file")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && caFile == "" && internalMeshHost(u.Hostname())) {
		return nil, errors.New("mesh requires HTTPS except for cluster services or loopback without a CA file")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		roots := x509.NewCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("cannot load mesh CA")
		}
		transport.TLSClientConfig.RootCAs = roots
	}
	client := &http.Client{
		Transport:     transport,
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &MeshClient{endpoint: endpoint, tokenFile: tokenFile, http: client}, nil
}

type meshPeer struct {
	ID     string                              `json:"actor_id"`
	Zone   string                              `json:"zone"`
	Topics []struct{ Kind, Key, Title string } `json:"topics"`
}

type meshResult struct {
	Peers     []meshPeer `json:"peers"`
	AskID     string     `json:"ask_id"`
	MessageID string     `json:"msg_id"`
	Messages  []struct {
		ID      string          `json:"msg_id"`
		Payload json.RawMessage `json:"payload"`
	} `json:"messages"`
}

func (m *MeshClient) call(ctx context.Context, name string, args map[string]any) (meshResult, error) {
	var empty meshResult
	token, err := os.ReadFile(m.tokenFile)
	if err != nil || strings.TrimSpace(string(token)) == "" {
		return empty, ErrUnavailable
	}
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		return empty, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(data))
	if err != nil {
		return empty, err
	}
	req.Header.Set("X-Mesh-Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		return empty, ErrUnavailable
	}
	defer resp.Body.Close()
	var rpc struct {
		Error  json.RawMessage
		Result struct {
			IsError           bool
			StructuredContent *meshResult
		}
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rpc) != nil || rpc.Error != nil || rpc.Result.IsError || rpc.Result.StructuredContent == nil {
		return empty, ErrUnavailable
	}
	return *rpc.Result.StructuredContent, nil
}

func (m *MeshClient) DiscoverPeers(ctx context.Context) (map[string]meshPeer, error) {
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	if _, err := m.call(ctx, "attach", map[string]any{}); err != nil {
		return nil, err
	}
	result, err := m.call(ctx, "peers", map[string]any{})
	if err != nil {
		return nil, err
	}
	peers := make(map[string]meshPeer, len(result.Peers))
	for _, peer := range result.Peers {
		if peer.ID != "" {
			peers[peer.ID] = peer
		}
	}
	return peers, nil
}

func (s *Service) enrichActors(ctx context.Context, actors []protocol.ActorSummary) {
	var peers map[string]meshPeer
	if s.Mesh != nil {
		peers, _ = s.Mesh.DiscoverPeers(ctx)
	}
	for i := range actors {
		a := &actors[i]
		zone := protocol.FactoryZone(a.Atespace)
		if a.OwnedByBridge || !protocol.MeshActor(a.Atespace, a.Name) {
			continue
		}
		a.Parked = a.Parked || a.State == "SUSPENDED" || a.State == "PARKED"
		a.Zone = zone
		if peer, ok := peers[a.UID]; ok {
			a.FeatureKnown = true
			a.Zone = peer.Zone
			for _, topic := range peer.Topics {
				if topic.Kind == "feature" && protocol.ValidFeatureKey(topic.Key) {
					a.FeatureKey, a.FeatureTitle = topic.Key, topic.Title
					break
				}
			}
		}
		if a.Role == "" {
			a.Role = a.Zone
		}
	}
}

// sendMeshMessage resolves the current ATE UID. Mesh actor IDs are UIDs, never names.
func (s *Service) sendMeshMessage(ctx context.Context, space, name string, req protocol.ActorMessage) (string, error) {
	if err := validateActorRef(space, name); err != nil {
		return "", err
	}
	if !s.cfg.AtespaceAllowed(space) || !protocol.MeshActor(space, name) {
		return "", ErrAgentNotAllowed
	}
	if s.Mesh == nil {
		return "", ErrMeshUnavailable
	}
	if s.ate == nil {
		return "", ErrAteUnavailable
	}
	actor, err := s.ate.GetActor(ctx, space, name)
	if err != nil {
		return "", err
	}
	if actor == nil || actor.UID == "" {
		return "", ErrNotFound
	}
	if _, err = s.Mesh.call(ctx, "attach", map[string]any{}); err != nil {
		return "", err
	}
	args := map[string]any{"target": actor.UID, "payload": req.Message}
	if req.Mode == "ask" {
		args["timeout_s"] = (req.TimeoutMS + 999) / 1000
	}
	result, err := s.Mesh.call(ctx, req.Mode, args)
	if err != nil {
		return "", err
	}
	if req.Mode == "notify" && result.MessageID != "" {
		return "", nil
	}
	if req.Mode == "ask" && result.AskID != "" {
		return result.AskID, nil
	}
	return "", ErrUnavailable
}

// A reply has the ask ID as its message ID. Leave all other mail untouched.
func (m *MeshClient) reply(ctx context.Context, id string) (string, error) {
	inbox, err := m.call(ctx, "mesh_inbox", map[string]any{})
	if err != nil {
		return "", err
	}
	for _, msg := range inbox.Messages {
		if msg.ID != id {
			continue
		}
		var text string
		if json.Unmarshal(msg.Payload, &text) != nil {
			var reply struct{ Text string }
			if json.Unmarshal(msg.Payload, &reply) == nil {
				text = reply.Text
			}
		}
		if text == "" {
			text = string(msg.Payload)
		}
		return text, nil
	}
	return "", nil
}
