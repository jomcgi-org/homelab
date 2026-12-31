package bridge

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/ate"
	"github.com/jomcgi/homelab/projects/home-cluster/platform/t3-ate/protocol"
)

const (
	// UpdateWorkItemSteer matches projects/factory/v2/worker/workflows.UpdateWorkItemSteer.
	UpdateWorkItemSteer = "work-item-steer"
	// UpdateWorkItemDecide is the Factory v2 operator /decide Temporal update name.
	UpdateWorkItemDecide = "work-item-decide"
	// UpdateFeatureSteer matches projects/factory/v2/worker/workflows.UpdateFeatureSteer.
	UpdateFeatureSteer = "feature-steer"
	// UpdateFeatureDecide matches projects/factory/v2/worker/workflows.UpdateFeatureDecide.
	UpdateFeatureDecide = "feature-decide"
	// UpdateFactoryOrchestratorSteer matches projects/factory/v2/worker/workflows.UpdateFactorySteer.
	UpdateFactoryOrchestratorSteer = "factory-orchestrator-human-steer"

	// factoryWorkflowID and queryFactoryStatus match FactoryOrchestratorWorkflowID
	// and QueryFactoryStatus of projects/factory/v2/worker/workflows.
	factoryWorkflowID  = "factory-orchestrator/homelab"
	queryFactoryStatus = "factory-orchestrator-status"
	// factoryGroupsTimeout bounds the query, because the list of actors waits for it.
	factoryGroupsTimeout = 750 * time.Millisecond

	// maxTemporalUpdateBytes matches the Factory v2 16 KiB Temporal payload limit.
	maxTemporalUpdateBytes = 16 * 1024
)

// TemporalController abstracts Factory v2 Temporal workflow attach, /steer, and /decide RPCs.
type TemporalController interface {
	DescribeWorkflow(ctx context.Context, workflowID, runID string) (*protocol.WorkflowStatusResponse, error)
	SteerWorkflow(ctx context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error)
	DecideWorkflow(ctx context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error)
	// FactoryGroups reads the names of the factory orchestrator, by issue.
	FactoryGroups(ctx context.Context) (map[string]protocol.WorkGroup, error)
}

// TemporalConfig configures SPIFFE mTLS dialing to temporal-server:7233.
type TemporalConfig struct {
	Address     string
	Namespace   string
	ServerName  string
	TLSCertFile string
	TLSKeyFile  string
	TLSCAFile   string
}

// BuildTemporalTLS builds a TLS 1.3 client configuration. Each handshake reads
// the podidentity.podcert.ate.dev client certificate and the
// servicedns.podcert.ate.dev trust bundle again, so a rotation needs no restart.
func BuildTemporalTLS(cfg TemporalConfig) (*tls.Config, error) {
	keyPath := strings.TrimSpace(cfg.TLSKeyFile)
	certPath := strings.TrimSpace(cfg.TLSCertFile)
	if keyPath == "" {
		keyPath = certPath
	}
	serverName := strings.TrimSpace(cfg.ServerName)
	if serverName == "" {
		serverName, _, _ = net.SplitHostPort(strings.TrimSpace(cfg.Address))
	}

	tlsCfg := &tls.Config{ServerName: serverName}
	if caPath := strings.TrimSpace(cfg.TLSCAFile); caPath != "" {
		var err error
		if tlsCfg, err = ate.ClientTLS(caPath, serverName); err != nil {
			return nil, fmt.Errorf("bridge: load temporal ca: %w", err)
		}
	}
	tlsCfg.MinVersion = tls.VersionTLS13
	if certPath != "" {
		if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
			return nil, fmt.Errorf("bridge: load temporal client cert: %w", err)
		}
		tlsCfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, err
			}
			return &cert, nil
		}
	}
	return tlsCfg, nil
}

// SDKTemporalClient implements TemporalController over go.temporal.io/sdk/client.
type SDKTemporalClient struct {
	namespace string
	sdk       client.Client
}

// DialTemporal prepares a client for the Factory v2 Temporal server over SPIFFE
// mTLS. The first call connects: a Temporal outage must not stop the bridge,
// because T3 threads do not use Temporal.
func DialTemporal(cfg TemporalConfig) (*SDKTemporalClient, error) {
	addr := strings.TrimSpace(cfg.Address)
	if addr == "" {
		return nil, errors.New("bridge: temporal address is required")
	}
	ns := strings.TrimSpace(cfg.Namespace)
	if ns == "" {
		ns = defaultTemporalNamespace
	}

	opts := client.Options{
		HostPort:  addr,
		Namespace: ns,
	}
	if strings.TrimSpace(cfg.TLSCertFile) != "" || strings.TrimSpace(cfg.TLSCAFile) != "" {
		tlsCfg, err := BuildTemporalTLS(cfg)
		if err != nil {
			return nil, err
		}
		opts.ConnectionOptions = client.ConnectionOptions{TLS: tlsCfg}
	}

	sdkClient, err := client.NewLazyClient(opts)
	if err != nil {
		return nil, fmt.Errorf("bridge: temporal client for %q: %w", addr, err)
	}
	return &SDKTemporalClient{
		namespace: ns,
		sdk:       sdkClient,
	}, nil
}

// Close releases the underlying Temporal gRPC client connection.
func (c *SDKTemporalClient) Close() {
	if c != nil && c.sdk != nil {
		c.sdk.Close()
	}
}

// temporalSteerPayload matches projects/factory/v2/worker/workflows.WorkItemSteerUpdate.
type temporalSteerPayload struct {
	Operator         string `json:"operator"`
	ExpectedHeadSHA  string `json:"expected_head_sha,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	IdempotencyKey   string `json:"idempotency_key"`
	Action           string `json:"action"`
	Instructions     string `json:"instructions,omitempty"`
}

// temporalDecidePayload matches projects/factory/v2/worker/workflows.WorkItemDecideUpdate.
type temporalDecidePayload struct {
	Operator         string `json:"operator"`
	ExpectedHeadSHA  string `json:"expected_head_sha,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	IdempotencyKey   string `json:"idempotency_key"`
	ProposalKey      string `json:"proposal_key,omitempty"`
	Decision         string `json:"decision"`
	Choice           string `json:"choice,omitempty"`
	Comment          string `json:"comment,omitempty"`
}

// temporalUpdateAck matches WorkItemSteerAck and WorkItemDecideAck from
// projects/factory/v2/worker/workflows/work_item.go.
type temporalUpdateAck struct {
	Accepted       bool   `json:"accepted"`
	IdempotencyKey string `json:"idempotency_key"`
	Decision       string `json:"decision,omitempty"`
	Choice         string `json:"choice,omitempty"`
	Revision       int    `json:"revision,omitempty"`
	Replayed       bool   `json:"replayed,omitempty"`
	Message        string `json:"message,omitempty"`
}

// DescribeWorkflow inspects a running or recent workflow execution in Temporal.
func (c *SDKTemporalClient) DescribeWorkflow(ctx context.Context, workflowID, runID string) (*protocol.WorkflowStatusResponse, error) {
	id, err := validateWorkflowID(workflowID)
	if err != nil {
		return nil, err
	}
	desc, err := c.sdk.DescribeWorkflowExecution(ctx, id, runID)
	if err != nil {
		return nil, temporalError("describe workflow", err)
	}
	info := desc.GetWorkflowExecutionInfo()
	out := &protocol.WorkflowStatusResponse{
		WorkflowID: id,
		Namespace:  c.namespace,
		Status:     "UNKNOWN",
	}
	if info != nil {
		if ex := info.GetExecution(); ex != nil {
			out.RunID = ex.GetRunId()
		}
		if wt := info.GetType(); wt != nil {
			out.WorkflowType = wt.GetName()
		}
		out.Status = info.GetStatus().String()
		out.TaskQueue = info.GetTaskQueue()
		if st := info.GetStartTime(); st != nil {
			out.StartTime = st.AsTime()
		}
	}
	return out, nil
}

// FactoryGroups asks the factory orchestrator for the names of its work. An older
// orchestrator answers without names.
func (c *SDKTemporalClient) FactoryGroups(ctx context.Context) (map[string]protocol.WorkGroup, error) {
	ctx, cancel := context.WithTimeout(ctx, factoryGroupsTimeout)
	defer cancel()
	value, err := c.sdk.QueryWorkflow(ctx, factoryWorkflowID, "", queryFactoryStatus)
	if err != nil {
		return nil, temporalError("query factory orchestrator", err)
	}
	var status struct {
		Groups []protocol.WorkGroup `json:"groups"`
	}
	if err := value.Get(&status); err != nil {
		return nil, fmt.Errorf("%w: decode factory orchestrator status: %v", ErrUnavailable, err)
	}
	groups := make(map[string]protocol.WorkGroup, len(status.Groups))
	titles := make(map[string]string)
	for _, g := range status.Groups {
		g.GroupTitle = strings.Join(strings.Fields(g.GroupTitle), " ")
		if !protocol.ValidFeatureKey(g.IssueKey) || !protocol.ValidGroupKey(protocol.NamedGroup+g.GroupKey) || g.GroupTitle == "" {
			continue
		}
		// One folder has one title.
		if titles[g.GroupKey] == "" {
			titles[g.GroupKey] = g.GroupTitle
		}
		g.GroupTitle = titles[g.GroupKey]
		groups[g.IssueKey] = g
	}
	return groups, nil
}

// SteerWorkflow sends a validated UpdateWorkflow (/steer) without binding to a transient RunID.
func (c *SDKTemporalClient) SteerWorkflow(ctx context.Context, req protocol.WorkflowSteerRequest) (*protocol.WorkflowUpdateResponse, error) {
	id, payload, err := validateSteerRequest(req)
	if err != nil {
		return nil, err
	}
	updateName, wirePayload := steerUpdateForWorkflow(id, payload)
	handle, err := c.sdk.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   id,
		UpdateID:     wirePayload.IdempotencyKey,
		UpdateName:   updateName,
		WaitForStage: client.WorkflowUpdateStageCompleted,
		Args:         []any{wirePayload},
	})
	if err != nil {
		return nil, temporalError("temporal steer update", err)
	}
	var ack temporalUpdateAck
	if err := handle.Get(ctx, &ack); err != nil {
		return nil, fmt.Errorf("%w: temporal steer result: %v", ErrConflict, err)
	}
	return &protocol.WorkflowUpdateResponse{
		WorkflowID:     id,
		Accepted:       ack.Accepted,
		IdempotencyKey: ack.IdempotencyKey,
		Action:         payload.Action,
		Revision:       ack.Revision,
		Replayed:       ack.Replayed,
		Message:        ack.Message,
	}, nil
}

// DecideWorkflow sends a validated UpdateWorkflow (/decide) without binding to a transient RunID.
func (c *SDKTemporalClient) DecideWorkflow(ctx context.Context, req protocol.WorkflowDecideRequest) (*protocol.WorkflowUpdateResponse, error) {
	id, payload, err := validateDecideRequest(req)
	if err != nil {
		return nil, err
	}
	handle, err := c.sdk.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID:   id,
		UpdateID:     payload.IdempotencyKey,
		UpdateName:   decideUpdateForWorkflow(id),
		WaitForStage: client.WorkflowUpdateStageCompleted,
		Args:         []any{payload},
	})
	if err != nil {
		return nil, temporalError("temporal decide update", err)
	}
	var ack temporalUpdateAck
	if err := handle.Get(ctx, &ack); err != nil {
		return nil, fmt.Errorf("%w: temporal decide result: %v", ErrConflict, err)
	}
	action := ack.Decision
	if action == "" {
		action = payload.Decision
	}
	choice := ack.Choice
	if choice == "" {
		choice = payload.Choice
	}
	return &protocol.WorkflowUpdateResponse{
		WorkflowID:     id,
		Accepted:       ack.Accepted,
		IdempotencyKey: ack.IdempotencyKey,
		Action:         action,
		Choice:         choice,
		Revision:       ack.Revision,
		Replayed:       ack.Replayed,
		Message:        ack.Message,
	}, nil
}

// temporalError marks a workflow that does not exist or does not run any more as
// not found, and any other failure as an outage.
func temporalError(operation string, err error) error {
	kind := ErrUnavailable
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		kind = ErrNotFound
	}
	return fmt.Errorf("%w: %s: %v", kind, operation, err)
}

func steerUpdateForWorkflow(id string, payload temporalSteerPayload) (string, temporalSteerPayload) {
	switch {
	case strings.HasPrefix(id, "factory-orchestrator/"):
		if strings.EqualFold(payload.Action, "steer") {
			payload.Action = "wake"
		}
		return UpdateFactoryOrchestratorSteer, payload
	case strings.HasPrefix(id, "feature/"):
		if strings.EqualFold(payload.Action, "steer") {
			payload.Action = ""
		}
		return UpdateFeatureSteer, payload
	default:
		return UpdateWorkItemSteer, payload
	}
}

func decideUpdateForWorkflow(id string) string {
	if strings.HasPrefix(id, "feature/") {
		return UpdateFeatureDecide
	}
	return UpdateWorkItemDecide
}

func validateWorkflowID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 256 || strings.ContainsAny(id, " \t\r\n") || strings.Contains(id, "..") {
		return "", fmt.Errorf("%w: invalid workflowId %q", ErrInvalidInput, raw)
	}
	return id, nil
}

func validateSteerRequest(req protocol.WorkflowSteerRequest) (string, temporalSteerPayload, error) {
	id, err := validateWorkflowID(req.WorkflowID)
	if err != nil {
		return "", temporalSteerPayload{}, err
	}
	op := strings.TrimSpace(req.Operator)
	key := strings.TrimSpace(req.IdempotencyKey)
	action := strings.TrimSpace(req.Action)
	if op == "" || key == "" || action == "" {
		return "", temporalSteerPayload{}, fmt.Errorf("%w: steer requires workflowId, operator, idempotencyKey, and action", ErrInvalidInput)
	}
	instructions := strings.TrimSpace(req.Instructions)
	if instructions == "" {
		instructions = strings.TrimSpace(req.Message)
	}
	payload := temporalSteerPayload{
		Operator:         op,
		ExpectedHeadSHA:  strings.TrimSpace(req.ExpectedHeadSHA),
		ExpectedRevision: req.ExpectedRevision,
		IdempotencyKey:   key,
		Action:           action,
		Instructions:     instructions,
	}
	if raw, err := json.Marshal(payload); err != nil || len(raw) > maxTemporalUpdateBytes {
		return "", temporalSteerPayload{}, fmt.Errorf("%w: steer payload exceeds %d byte limit", ErrInvalidInput, maxTemporalUpdateBytes)
	}
	return id, payload, nil
}

func validateDecideRequest(req protocol.WorkflowDecideRequest) (string, temporalDecidePayload, error) {
	id, err := validateWorkflowID(req.WorkflowID)
	if err != nil {
		return "", temporalDecidePayload{}, err
	}
	op := strings.TrimSpace(req.Operator)
	key := strings.TrimSpace(req.IdempotencyKey)
	decision := strings.TrimSpace(req.Decision)
	if op == "" || key == "" || decision == "" {
		return "", temporalDecidePayload{}, fmt.Errorf("%w: decide requires workflowId, operator, idempotencyKey, and decision", ErrInvalidInput)
	}
	comment := strings.TrimSpace(req.Comment)
	if comment == "" {
		comment = strings.TrimSpace(req.Reason)
	}
	payload := temporalDecidePayload{
		Operator:         op,
		ExpectedHeadSHA:  strings.TrimSpace(req.ExpectedHeadSHA),
		ExpectedRevision: req.ExpectedRevision,
		IdempotencyKey:   key,
		ProposalKey:      strings.TrimSpace(req.ProposalKey),
		Decision:         decision,
		Choice:           strings.TrimSpace(req.Choice),
		Comment:          comment,
	}
	if raw, err := json.Marshal(payload); err != nil || len(raw) > maxTemporalUpdateBytes {
		return "", temporalDecidePayload{}, fmt.Errorf("%w: decide payload exceeds %d byte limit", ErrInvalidInput, maxTemporalUpdateBytes)
	}
	return id, payload, nil
}
