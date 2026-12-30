// Package auth implements SPIFFE mTLS ClaimMapper and namespace Authorizer
// for the Factory v2 Temporal server.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"

	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/server/common/api"
	"go.temporal.io/server/common/authorization"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"gopkg.in/yaml.v3"
)

const (
	// NamespaceFactory is the primary non-INTSEC Temporal namespace.
	NamespaceFactory = "factory"
	// NamespaceFactoryIntsec is the isolated INTSEC Temporal namespace.
	NamespaceFactoryIntsec = "factory-intsec"
)

// Default SPIFFE URI SANs bound to each namespace (projects/factory/v2-architecture.md).
const (
	SPIFFEFactoryGitHubReceiver = "spiffe://cluster.local/ns/factory/sa/factory-github-receiver"
	SPIFFEAuthorRunner          = "spiffe://cluster.local/ns/factory/sa/author-runner"
	SPIFFEReviewerRunner        = "spiffe://cluster.local/ns/factory/sa/reviewer-runner"
	SPIFFEAuthorApply           = "spiffe://cluster.local/ns/factory/sa/author-apply"
	SPIFFEReviewApply           = "spiffe://cluster.local/ns/factory/sa/review-apply"
	SPIFFET3AteBridge           = "spiffe://cluster.local/ns/t3-ate/sa/t3-ate-bridge"
	SPIFFEBosunBridge           = "spiffe://cluster.local/ns/factory-discord/sa/factory-discord-bridge"

	SPIFFEIntsecRunner = "spiffe://cluster.local/ns/factory/sa/intsec-runner"
	SPIFFEIntsecApply  = "spiffe://cluster.local/ns/factory/sa/intsec-apply"
)

// The only workflow and handlers that the Bosun bridge can use. They are the
// names of worker/workflows (FactoryOrchestratorWorkflowID, QueryFactoryStatus
// and UpdateFactorySteer).
const (
	bosunWorkflowID = "factory-orchestrator/homelab"
	bosunQueryType  = "factory-orchestrator-status"
	bosunUpdateName = "factory-orchestrator-human-steer"
)

// Policy defines the strict mapping from Temporal namespaces to allowed SPIFFE IDs.
type Policy struct {
	// Namespaces maps each Temporal namespace name to the exact SPIFFE IDs
	// authorized to call workflow and worker RPCs in that namespace.
	Namespaces map[string][]string `yaml:"namespaces"`
	// SystemAdmins optionally names SPIFFE IDs granted cluster admin authority.
	// Empty by default so no runtime pod holds cross-namespace admin rights.
	SystemAdmins []string `yaml:"systemAdmins,omitempty"`
}

// DefaultPolicy returns the Factory v2 namespace SPIFFE allowlist.
func DefaultPolicy() Policy {
	return Policy{
		Namespaces: map[string][]string{
			NamespaceFactory: {
				SPIFFEFactoryGitHubReceiver,
				SPIFFEAuthorRunner,
				SPIFFEReviewerRunner,
				SPIFFEAuthorApply,
				SPIFFEReviewApply,
				SPIFFET3AteBridge,
				SPIFFEBosunBridge,
			},
			NamespaceFactoryIntsec: {
				SPIFFEIntsecRunner,
				SPIFFEIntsecApply,
			},
		},
	}
}

// LoadPolicy reads a YAML Policy from path and validates it.
func LoadPolicy(path string) (Policy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, fmt.Errorf("read auth policy %q: %w", path, err)
	}
	var p Policy
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return Policy{}, fmt.Errorf("parse auth policy %q: %w", path, err)
	}
	if err := p.Validate(); err != nil {
		return Policy{}, err
	}
	return p, nil
}

// Validate checks that every namespace name and SPIFFE URI in the policy is well-formed.
func (p Policy) Validate() error {
	if len(p.Namespaces) == 0 {
		return errors.New("auth policy must configure at least one namespace")
	}
	for ns, ids := range p.Namespaces {
		if strings.TrimSpace(ns) == "" {
			return errors.New("auth policy contains an empty namespace name")
		}
		if len(ids) == 0 {
			return fmt.Errorf("auth policy namespace %q has no allowed SPIFFE IDs", ns)
		}
		seen := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			if err := ValidateSPIFFEID(id); err != nil {
				return fmt.Errorf("auth policy namespace %q: %w", ns, err)
			}
			if _, dup := seen[id]; dup {
				return fmt.Errorf("auth policy namespace %q has duplicate SPIFFE ID %q", ns, id)
			}
			seen[id] = struct{}{}
		}
	}
	seenAdmins := make(map[string]struct{}, len(p.SystemAdmins))
	for _, id := range p.SystemAdmins {
		if err := ValidateSPIFFEID(id); err != nil {
			return fmt.Errorf("auth policy systemAdmins: %w", err)
		}
		if _, dup := seenAdmins[id]; dup {
			return fmt.Errorf("auth policy systemAdmins has duplicate SPIFFE ID %q", id)
		}
		seenAdmins[id] = struct{}{}
	}
	return nil
}

// ValidateSPIFFEID enforces spiffe://<trust-domain>/ns/<namespace>/sa/<service-account>.
func ValidateSPIFFEID(raw string) error {
	if raw == "" {
		return errors.New("empty SPIFFE ID")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid SPIFFE ID %q: %w", raw, err)
	}
	if u.Scheme != "spiffe" {
		return fmt.Errorf("invalid SPIFFE ID %q: scheme must be spiffe", raw)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("invalid SPIFFE ID %q: unexpected URI components", raw)
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "ns" || parts[1] == "" || parts[2] != "sa" || parts[3] == "" {
		return fmt.Errorf("invalid SPIFFE ID %q: path must be /ns/<namespace>/sa/<service-account>", raw)
	}
	return nil
}

// ExtractSPIFFEID extracts the single verified SPIFFE URI SAN from a peer TLS certificate.
// It fails closed if no verified certificate chain exists, if no SPIFFE URI SAN is present,
// if more than one SPIFFE URI SAN is present, or if the URI fails validation.
func ExtractSPIFFEID(tlsInfo *credentials.TLSInfo) (string, error) {
	cert := authorization.PeerCert(tlsInfo)
	if cert == nil {
		return "", errors.New("missing verified TLS client certificate")
	}
	var found []string
	for _, uri := range cert.URIs {
		if uri != nil && uri.Scheme == "spiffe" {
			found = append(found, uri.String())
		}
	}
	if len(found) == 0 {
		return "", errors.New("client certificate has no SPIFFE URI SAN")
	}
	if len(found) > 1 {
		return "", fmt.Errorf("client certificate has %d SPIFFE URI SANs; expected exactly 1", len(found))
	}
	if err := ValidateSPIFFEID(found[0]); err != nil {
		return "", err
	}
	return found[0], nil
}

// ClaimMapper maps verified podidentity.podcert.ate.dev SPIFFE client certificates
// to namespace-scoped Temporal authorization.Claims.
type ClaimMapper struct {
	// spiffeToNamespaces maps each SPIFFE ID to the sorted list of namespaces it may access.
	spiffeToNamespaces map[string][]string
	systemAdmins       map[string]struct{}
}

var _ authorization.ClaimMapper = (*ClaimMapper)(nil)

// NewClaimMapper validates policy and constructs a SPIFFE-URI ClaimMapper.
func NewClaimMapper(policy Policy) (*ClaimMapper, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	spiffeToNS := make(map[string][]string)
	for ns, ids := range policy.Namespaces {
		for _, id := range ids {
			spiffeToNS[id] = append(spiffeToNS[id], ns)
		}
	}
	for id := range spiffeToNS {
		slices.Sort(spiffeToNS[id])
	}
	admins := make(map[string]struct{}, len(policy.SystemAdmins))
	for _, id := range policy.SystemAdmins {
		admins[id] = struct{}{}
	}
	return &ClaimMapper{
		spiffeToNamespaces: spiffeToNS,
		systemAdmins:       admins,
	}, nil
}

// GetClaims extracts the verified SPIFFE URI SAN from the client's TLS certificate and
// grants RoleWriter strictly on the namespaces bound to that SPIFFE ID.
func (m *ClaimMapper) GetClaims(authInfo *authorization.AuthInfo) (*authorization.Claims, error) {
	if authInfo == nil || authInfo.TLSConnection == nil {
		return nil, errors.New("mTLS client certificate required")
	}
	spiffeID, err := ExtractSPIFFEID(authInfo.TLSConnection)
	if err != nil {
		return nil, err
	}
	claims := &authorization.Claims{
		Subject: spiffeID,
	}
	if _, ok := m.systemAdmins[spiffeID]; ok {
		claims.System = authorization.RoleAdmin
	}
	if namespaces := m.spiffeToNamespaces[spiffeID]; len(namespaces) > 0 {
		claims.Namespaces = make(map[string]authorization.Role, len(namespaces))
		for _, ns := range namespaces {
			claims.Namespaces[ns] = authorization.RoleWriter
		}
	}
	return claims, nil
}

// Authorizer enforces strict SPIFFE-to-namespace binding on every non-health RPC.
type Authorizer struct {
	// allowed[namespace][spiffeID] is true when spiffeID is explicitly bound to namespace.
	allowed      map[string]map[string]struct{}
	systemAdmins map[string]struct{}
}

var _ authorization.Authorizer = (*Authorizer)(nil)

// NewAuthorizer validates policy and constructs a strict namespace Authorizer.
func NewAuthorizer(policy Policy) (*Authorizer, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	allowed := make(map[string]map[string]struct{}, len(policy.Namespaces))
	for ns, ids := range policy.Namespaces {
		set := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			set[id] = struct{}{}
		}
		allowed[ns] = set
	}
	admins := make(map[string]struct{}, len(policy.SystemAdmins))
	for _, id := range policy.SystemAdmins {
		admins[id] = struct{}{}
	}
	return &Authorizer{
		allowed:      allowed,
		systemAdmins: admins,
	}, nil
}

// Authorize decides whether caller may execute target.
// Health check APIs (gRPC Health/Check and GetSystemInfo) are permitted without opening
// user or workflow RPCs. Loopback-only internal-frontend RPCs (where Temporal decorates
// ClaimMapper with NoopClaimMapper or NewInternalClaimMapper returning System==RoleAdmin
// over a plaintext loopback socket) are permitted for Temporal's own system workers. Every
// other RPC requires a valid SPIFFE Subject bound to the target namespace (or explicit
// system admin membership).
func (a *Authorizer) Authorize(ctx context.Context, caller *authorization.Claims, target *authorization.CallTarget) (authorization.Result, error) {
	if target == nil {
		return authorization.Result{Decision: authorization.DecisionDeny, Reason: "missing call target"}, nil
	}
	if authorization.IsHealthCheckAPI(target.APIName) {
		return authorization.Result{Decision: authorization.DecisionAllow}, nil
	}
	if isInternalFrontendCall(ctx, caller) {
		return authorization.Result{Decision: authorization.DecisionAllow}, nil
	}
	if caller == nil || caller.Subject == "" {
		return authorization.Result{Decision: authorization.DecisionDeny, Reason: "unauthenticated caller"}, nil
	}
	if err := ValidateSPIFFEID(caller.Subject); err != nil {
		return authorization.Result{Decision: authorization.DecisionDeny, Reason: "invalid caller SPIFFE identity"}, nil
	}
	// This check only denies. An allowed call still needs the namespace binding below.
	if caller.Subject == SPIFFEBosunBridge && !bosunBridgeCall(target) {
		return authorization.Result{Decision: authorization.DecisionDeny, Reason: "the Bosun bridge can only read and steer the factory orchestrator"}, nil
	}
	if _, isAdmin := a.systemAdmins[caller.Subject]; isAdmin && caller.System >= authorization.RoleAdmin {
		return authorization.Result{Decision: authorization.DecisionAllow}, nil
	}

	metadata := api.GetMethodMetadata(target.APIName)
	requiredRole := requiredRoleForAccess(metadata.Access)

	switch metadata.Scope {
	case api.ScopeNamespace:
		if target.Namespace == "" {
			return authorization.Result{Decision: authorization.DecisionDeny, Reason: "namespace required"}, nil
		}
		nsSet, ok := a.allowed[target.Namespace]
		if !ok {
			return authorization.Result{Decision: authorization.DecisionDeny, Reason: "namespace not in SPIFFE allowlist"}, nil
		}
		if _, ok := nsSet[caller.Subject]; !ok {
			return authorization.Result{Decision: authorization.DecisionDeny, Reason: "SPIFFE identity not authorized for namespace"}, nil
		}
		if caller.Namespaces[target.Namespace] >= requiredRole {
			return authorization.Result{Decision: authorization.DecisionAllow}, nil
		}
		return authorization.Result{Decision: authorization.DecisionDeny, Reason: "insufficient namespace role"}, nil
	case api.ScopeCluster:
		if caller.System >= requiredRole {
			return authorization.Result{Decision: authorization.DecisionAllow}, nil
		}
		return authorization.Result{Decision: authorization.DecisionDeny, Reason: "cluster-scoped API requires admin identity"}, nil
	default:
		return authorization.Result{Decision: authorization.DecisionDeny, Reason: "unknown API scope"}, nil
	}
}

// bosunBridgeCall reports whether target is one of the three calls of the Bosun
// bridge: the status query of the factory orchestrator, its steer update, and
// the poll for the result of that update. The getters accept nil messages, so a
// request with a missing part does not match.
func bosunBridgeCall(target *authorization.CallTarget) bool {
	if target.Namespace != NamespaceFactory {
		return false
	}
	switch target.APIName {
	case workflowservice.WorkflowService_QueryWorkflow_FullMethodName:
		req, ok := target.Request.(*workflowservice.QueryWorkflowRequest)
		return ok && req.GetExecution().GetWorkflowId() == bosunWorkflowID &&
			req.GetQuery().GetQueryType() == bosunQueryType
	case workflowservice.WorkflowService_UpdateWorkflowExecution_FullMethodName:
		req, ok := target.Request.(*workflowservice.UpdateWorkflowExecutionRequest)
		return ok && req.GetWorkflowExecution().GetWorkflowId() == bosunWorkflowID &&
			req.GetRequest().GetInput().GetName() == bosunUpdateName
	case workflowservice.WorkflowService_PollWorkflowExecutionUpdate_FullMethodName:
		req, ok := target.Request.(*workflowservice.PollWorkflowExecutionUpdateRequest)
		return ok && req.GetUpdateRef().GetWorkflowExecution().GetWorkflowId() == bosunWorkflowID
	default:
		return false
	}
}

func isInternalFrontendCall(ctx context.Context, caller *authorization.Claims) bool {
	if caller == nil || caller.System < authorization.RoleAdmin {
		return false
	}
	isNoop := caller.Subject == ""
	isInternal := caller.AuthType == authorization.InternalPrincipalType && caller.Subject == authorization.InternalPrincipalName
	if !isNoop && !isInternal {
		return false
	}
	p, ok := peer.FromContext(ctx)
	if !ok || p == nil || p.AuthInfo != nil || p.Addr == nil {
		return false
	}
	host, _, err := net.SplitHostPort(p.Addr.String())
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func requiredRoleForAccess(access api.Access) authorization.Role {
	switch access {
	case api.AccessReadOnly:
		return authorization.RoleReader
	case api.AccessWrite:
		return authorization.RoleWriter
	default:
		return authorization.RoleAdmin
	}
}
