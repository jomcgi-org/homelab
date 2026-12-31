package bridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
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
	return host == "localhost" || host == "127.0.0.1" || strings.HasSuffix(host, ".svc")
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
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := m.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		return empty, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return empty, ErrUnavailable
	}
	var rpc struct {
		Error  json.RawMessage
		Result struct {
			IsError           bool
			StructuredContent *meshResult
		}
	}
	limited := io.LimitReader(resp.Body, 4<<20)
	var body []byte
	if kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); kind == "text/event-stream" {
		body, err = readSSEAnswer(limited)
	} else {
		body, err = io.ReadAll(limited)
	}
	if err != nil {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		return empty, ErrUnavailable
	}
	if json.Unmarshal(body, &rpc) != nil || rpc.Error != nil || rpc.Result.IsError || rpc.Result.StructuredContent == nil {
		return empty, ErrUnavailable
	}
	return *rpc.Result.StructuredContent, nil
}

// readSSEAnswer reads an event stream incrementally and returns the first
// complete JSON-RPC response for request ID 1 without waiting for EOF.
// Unterminated events at EOF or the reader limit are ignored.
func readSSEAnswer(r io.Reader) ([]byte, error) {
	br := bufio.NewReader(r)
	var lines []string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				// An unterminated trailing event (including a truncated one at
				// the byte cap) is incomplete and must not be accepted.
				return nil, nil
			}
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if len(lines) > 0 {
				data := []byte(strings.Join(lines, "\n"))
				lines = lines[:0]
				if isRPCAnswer(data) {
					return data, nil
				}
			}
			continue
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			lines = append(lines, strings.TrimPrefix(data, " "))
		}
	}
}

func isRPCAnswer(data []byte) bool {
	var answer struct {
		ID            json.RawMessage `json:"id"`
		Result, Error json.RawMessage
	}
	if json.Unmarshal(data, &answer) != nil || (answer.Result == nil && answer.Error == nil) {
		return false
	}
	return strings.TrimSpace(string(answer.ID)) == "1"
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

var (
	featureWorkflow = regexp.MustCompile(`^feature/[^/]+/[^/]+/(HOME-[0-9]+)$`)
	// A metered turn names its envelope at the end of its ID. broker-meter
	// parses the same suffix.
	featureEnvelope = regexp.MustCompile(`\.feature\.(HOME-[0-9]+)(?:\.wi\.HOME-[0-9]+)?$`)
	// The turn of a feature orchestrator without a budget: feature-<project>-<key>-<run>-t<n>.
	featureTurn = regexp.MustCompile(`^feature-[A-Z][A-Z0-9]*-(HOME-[0-9]+)-[a-z0-9]*-t[0-9]+$`)
)

// turnFeature reads the feature of an actor from its workflow or its turn. It is
// empty for the factory orchestrator, which owns no feature.
func turnFeature(a *protocol.ActorSummary) string {
	if factoryOrchestrator(a) {
		return ""
	}
	for _, m := range [][]string{
		featureWorkflow.FindStringSubmatch(a.WorkflowID),
		featureEnvelope.FindStringSubmatch(a.TurnID),
		featureTurn.FindStringSubmatch(a.TurnID),
	} {
		if m != nil && protocol.ValidFeatureKey(m[1]) {
			return m[1]
		}
	}
	return ""
}

var (
	// An experiment names its issue in each turn: exp-<issue>-<digest>-<actor>-t<n>,
	// and then its envelope.
	expWorkflow = regexp.MustCompile(`^exp/[^/]+/[^/]+/(HOME-[0-9]+)(?:/|$)`)
	expTurn     = regexp.MustCompile(`^exp-(HOME-[0-9]+)-`)
	expEnvelope = regexp.MustCompile(`\.exp\.(HOME-[0-9]+)(?:\.|$)`)

	itemWorkflow = regexp.MustCompile(`^wi/[^/]+/[^/]+/(HOME-[0-9]+)$`)
	itemTurn     = regexp.MustCompile(`^(?:wi|prepush)-[A-Z][A-Z0-9]*-(HOME-[0-9]+)-`)
	itemEnvelope = regexp.MustCompile(`\.wi\.(HOME-[0-9]+)$`)
)

// issueOf returns the issue of the first pattern that matches, or "".
func issueOf(matches ...[]string) string {
	for _, m := range matches {
		if m != nil && protocol.ValidFeatureKey(m[1]) {
			return m[1]
		}
	}
	return ""
}

// topicIssues lists the issues in the topics of one kind.
func (p *meshPeer) topicIssues(kind string) (keys []string) {
	for _, topic := range p.Topics {
		if topic.Kind == kind && protocol.ValidFeatureKey(topic.Key) {
			keys = append(keys, topic.Key)
		}
	}
	return keys
}

// setGroup finds the folder of an actor from its work: the name of the factory
// orchestrator, else its feature, else its experiment. The caller sets the feature.
func setGroup(a *protocol.ActorSummary, peer *meshPeer, named map[string]protocol.WorkGroup) {
	if factoryOrchestrator(a) {
		return
	}
	var experiments, tasks []string
	if !perfOrchestrator(a) { // it has no work of its own
		experiments = append(peer.topicIssues("exp"), issueOf(
			expWorkflow.FindStringSubmatch(a.WorkflowID), expTurn.FindStringSubmatch(a.TurnID), expEnvelope.FindStringSubmatch(a.TurnID)))
		tasks = append(peer.topicIssues("task"), issueOf(
			itemWorkflow.FindStringSubmatch(a.WorkflowID), itemTurn.FindStringSubmatch(a.TurnID), itemEnvelope.FindStringSubmatch(a.TurnID)))
	}
	for _, key := range slices.Concat([]string{a.FeatureKey}, experiments, tasks) {
		if g, ok := named[key]; ok {
			a.GroupKey, a.GroupTitle = protocol.NamedGroup+g.GroupKey, g.GroupTitle
			return
		}
	}
	if a.FeatureKey != "" {
		a.GroupKey, a.GroupTitle = protocol.FeatureGroup+a.FeatureKey, a.FeatureTitle
		return
	}
	for _, key := range experiments {
		if key != "" {
			a.GroupKey, a.GroupTitle = protocol.ExperimentGroup+key, "Perf · "+key
			return
		}
	}
}

// factoryGroupsTTL is how long the bridge uses one answer of the factory
// orchestrator, or waits after a failed query.
const factoryGroupsTTL = 15 * time.Second

// factoryGroups keeps the last names of the factory orchestrator.
type factoryGroups struct {
	mu    sync.Mutex
	named map[string]protocol.WorkGroup // nil before the first answer
	next  time.Time                     // of the next query
}

// factoryGroups returns the names of the factory orchestrator by issue. An outage
// keeps the last answer, and known is false without one.
func (s *Service) factoryGroups(ctx context.Context) (named map[string]protocol.WorkGroup, known bool) {
	if s.temporal == nil {
		return nil, false
	}
	c := &s.groups
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); !now.Before(c.next) {
		// The answer is for each caller, so the end of this one does not stop the query.
		named, err := s.temporal.FactoryGroups(context.WithoutCancel(ctx))
		if err == nil {
			c.named = named
		} else if s.logger != nil {
			s.logger.Warn("read the groups of the factory orchestrator failed", "error", err)
		}
		c.next = time.Now().Add(factoryGroupsTTL)
	}
	return c.named, c.named != nil
}

func perfOrchestrator(a *protocol.ActorSummary) bool {
	return a.Role == "perf_orchestrator" || a.Atespace == protocol.OrchestratorSpace &&
		(strings.HasPrefix(a.WorkflowID, "perf-orchestrator/") || strings.HasPrefix(a.TurnID, "perf-"))
}

func factoryOrchestrator(a *protocol.ActorSummary) bool {
	const role = "factory_orchestrator"
	return a.Atespace == protocol.FactoryOrchestratorSpace || a.Role == role || a.Zone == role
}

func (s *Service) enrichActors(ctx context.Context, actors []protocol.ActorSummary) {
	var peers map[string]meshPeer
	if s.Mesh != nil {
		peers, _ = s.Mesh.DiscoverPeers(ctx)
	}
	titles := make(map[string]string)
	for _, peer := range peers {
		for _, topic := range peer.Topics {
			if old := titles[topic.Key]; topic.Kind == "feature" && topic.Title != "" && (old == "" || topic.Title < old) {
				titles[topic.Key] = topic.Title
			}
		}
	}
	var named map[string]protocol.WorkGroup
	var namesKnown bool
	if slices.ContainsFunc(actors, func(a protocol.ActorSummary) bool {
		return !a.OwnedByBridge && protocol.MeshActor(a.Atespace, a.Name)
	}) {
		named, namesKnown = s.factoryGroups(ctx)
	}
	for i := range actors {
		a := &actors[i]
		zone := protocol.FactoryZone(a.Atespace)
		if a.OwnedByBridge || !protocol.MeshActor(a.Atespace, a.Name) {
			continue
		}
		a.Parked = a.Parked || a.State == "SUSPENDED" || a.State == "PARKED"
		a.Zone = zone
		peer, ok := peers[a.UID]
		if ok {
			a.FeatureKnown, a.GroupKnown = true, namesKnown
			a.Zone = peer.Zone
			for _, topic := range peer.Topics {
				if !factoryOrchestrator(a) && topic.Kind == "feature" && protocol.ValidFeatureKey(topic.Key) {
					a.FeatureKey, a.FeatureTitle = topic.Key, topic.Title
					break
				}
			}
		}
		// A parked actor can have no topic.
		if a.FeatureKey == "" {
			a.FeatureKey = turnFeature(a)
		}
		// The actors of a feature share one folder, so they need one canonical title.
		if title := titles[a.FeatureKey]; title != "" {
			a.FeatureTitle = title
		}
		setGroup(a, &peer, named)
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
