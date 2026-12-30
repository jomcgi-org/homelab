// invariant: HOME-2806-3

// Package activities implements the Temporal Activity handlers for Factory v2
// runner and apply workers (factory-artifacts grant lifecycle and direct
// Agent Substrate ateapi actor lifecycle).
package activities

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/jomcgi/homelab/projects/factory/run/ateapi"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/conflict"
)

const (
	// ATEPreviewHeader opts direct-ATE calls into Substrate preview fields and RPCs.
	ATEPreviewHeader = "ate-preview-allowed"

	defaultCommitPollInterval = 2 * time.Second
	// The record of a resident grant lists the blobs of each wake.
	maxResponseReadBytes = 4 << 20
	// wakeCallTimeout bounds one wake of a parked actor. It is shorter than the
	// heartbeat timeout of AwaitTurnCommit.
	wakeCallTimeout = 20 * time.Second
)

// DeterministicActorName derives a stable, RFC 1123-safe Substrate actor name
// from turnID and generation so crash recovery can reconcile via GetActor(atespace, actor_name).
func DeterministicActorName(turnID string, generation int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", strings.TrimSpace(turnID), generation)))
	return fmt.Sprintf("turn-%s-g%d", hex.EncodeToString(sum[:8]), generation)
}

// EvaluatorAtespace holds the evaluator actors of RFC 4. They get a token only
// for factory-artifacts (OPT-1).
const EvaluatorAtespace = "factory-r-homelab-evaluator"

// DefaultFactoryRunAudience is the actor JWT audience that factory-run verifies.
const DefaultFactoryRunAudience = "factory-run"

// DefaultFactoryObserveAudience is the actor JWT audience that factory-observe
// verifies on /repository/mcp.
const DefaultFactoryObserveAudience = "factory-observe-repository"

// InputRef names one staged input artifact readable by the actor via /v1/inputs/{name}.
type InputRef struct {
	Name   string `json:"name"`
	S3Key  string `json:"s3_key"`
	SHA256 string `json:"sha256,omitempty"`
	Path   string `json:"path,omitempty"`
}

// TurnAssignment holds the actor execution parameters persisted on the grant
// and returned to turn-agent via GET /v1/assignment.
type TurnAssignment struct {
	CLI                string            `json:"cli,omitempty"`
	CLIVersion         string            `json:"cli_version,omitempty"`
	Model              string            `json:"model,omitempty"`
	ReasoningEffort    string            `json:"reasoning_effort,omitempty"`
	Prompt             string            `json:"prompt,omitempty"`
	Command            []string          `json:"command,omitempty"`
	BaseSHA            string            `json:"base_sha,omitempty"`
	SessionID          string            `json:"session_id,omitempty"`
	Resume             bool              `json:"resume,omitempty"`
	Interactive        bool              `json:"interactive,omitempty"`
	MaxLifetimeSeconds int               `json:"max_lifetime_seconds,omitempty"`
	MaxTurns           int               `json:"max_turns,omitempty"`
	ContextWindow      int               `json:"context_window,omitempty"`
	StaticConfigPath   string            `json:"static_config_path,omitempty"`
	Env                map[string]string `json:"env,omitempty"`
	TargetFiles        []string          `json:"target_files,omitempty"`
}

// ReserveGrantInput requests a turn grant reservation on factory-artifacts.
type ReserveGrantInput struct {
	TurnID           string          `json:"turn_id"`
	WorkflowID       string          `json:"workflow_id,omitempty"`
	TurnSeq          int             `json:"turn_seq,omitempty"`
	Generation       int             `json:"generation"`
	Atespace         string          `json:"atespace"`
	ActorTemplate    string          `json:"actor_template"`
	ActorName        string          `json:"actor_name"`
	Pool             string          `json:"pool"`
	PoolNamespace    string          `json:"pool_namespace,omitempty"`
	PoolName         string          `json:"pool_name,omitempty"`
	Role             string          `json:"role,omitempty"`
	ModelAllowlist   []string        `json:"model_allowlist,omitempty"`
	TaskPin          string          `json:"task_pin,omitempty"`
	InputManifest    string          `json:"input_manifest"`
	InputKeys        []InputRef      `json:"input_keys,omitempty"`
	OutputPrefix     string          `json:"output_prefix,omitempty"`
	MaxConcurrency   int             `json:"max_concurrency,omitempty"`
	BudgetMicros     int64           `json:"budget_micros,omitempty"`
	ExpiresInSeconds int64           `json:"expires_in_seconds,omitempty"`
	Assignment       *TurnAssignment `json:"assignment,omitempty"`
}

// ReserveGrantResult is the compact receipt returned by factory-artifacts.
type ReserveGrantResult struct {
	GrantID   string `json:"grant_id"`
	ActorName string `json:"actor_name"`
}

// PutInputInput stages one input artifact on factory-artifacts before grant activation.
type PutInputInput struct {
	TurnID      string `json:"turn_id"`
	Name        string `json:"name"`
	Data        []byte `json:"data"`
	ContentType string `json:"content_type,omitempty"`
}

// CreateActorInput creates a direct-ATE actor in Substrate.
type CreateActorInput struct {
	Atespace      string `json:"atespace"`
	ActorTemplate string `json:"actor_template"`
	ActorName     string `json:"actor_name"`
}

// CreateActorResult is the compact Substrate actor identity receipt.
type CreateActorResult struct {
	ActorName string `json:"actor_name"`
	ActorUID  string `json:"actor_uid"`
}

// CreateActorEgressPolicyInput attaches actor-scoped HTTP egress rules with
// Actor JWT header injection for factory-artifacts and factory-broker.
type CreateActorEgressPolicyInput struct {
	Atespace  string `json:"atespace"`
	ActorName string `json:"actor_name"`
}

// ActivateGrantInput binds an active Substrate actor UID to a reserved grant.
type ActivateGrantInput struct {
	TurnID    string `json:"turn_id,omitempty"`
	GrantID   string `json:"grant_id"`
	Atespace  string `json:"atespace"`
	ActorName string `json:"actor_name"`
	ActorUID  string `json:"actor_uid"`
}

// ResumeActorInput starts or resumes the created Substrate actor.
type ResumeActorInput struct {
	Atespace  string `json:"atespace"`
	ActorName string `json:"actor_name"`
}

// ResumeActorResult records the actor state after ResumeActor.
type ResumeActorResult struct {
	Resumed bool   `json:"resumed"`
	State   string `json:"state"`
}

// AwaitTurnCommitInput polls factory-artifacts for a committed turn manifest.
type AwaitTurnCommitInput struct {
	TurnID       string        `json:"turn_id"`
	Atespace     string        `json:"atespace,omitempty"`
	ActorName    string        `json:"actor_name,omitempty"`
	PollInterval time.Duration `json:"poll_interval,omitempty"`
	// Request is the number of a request to a resident actor, from 1. The answer
	// is then the wake that carried this request. While the actor is suspended,
	// the activity wakes it.
	Request int `json:"request,omitempty"`
}

// AwaitTurnCommitResult is the compact committed bundle receipt (<= 16 KiB).
type AwaitTurnCommitResult struct {
	TurnID         string `json:"turn_id"`
	Committed      bool   `json:"committed"`
	ManifestKey    string `json:"manifest_key"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Outcome        string `json:"outcome"`
	// Resident reports that the actor takes a later request on the same grant.
	Resident bool `json:"resident,omitempty"`
}

// RevokeGrantInput revokes an active turn grant after commit or failure.
type RevokeGrantInput struct {
	TurnID  string `json:"turn_id,omitempty"`
	GrantID string `json:"grant_id"`
	Reason  string `json:"reason"`
}

// DeleteActorInput deletes a Substrate actor with UID fencing.
type DeleteActorInput struct {
	Atespace  string `json:"atespace"`
	ActorName string `json:"actor_name"`
	ActorUID  string `json:"actor_uid"`
}

// ScheduledPassInput describes one bounded scheduled pass activity.
type ScheduledPassInput struct {
	PassName string `json:"pass_name"`
	Bucket   string `json:"bucket"`
}

// ScheduledPassOutput is the compact receipt of a scheduled pass.
type ScheduledPassOutput struct {
	PassName string `json:"pass_name"`
	Bucket   string `json:"bucket"`
	Status   string `json:"status"`
}

// RunnerActivities executes direct-ATE turn lifecycle activities against
// factory-artifacts and ate-api-server.
type RunnerActivities struct {
	ATEClient              ateapi.ControlClient
	ArtifactsURL           string
	ArtifactsTokenFile     string
	ArtifactsActorHost     string
	ArtifactsAudience      string
	BrokerActorHost        string
	SessionMeshActorHost   string
	SessionMeshAtespaces   []string
	AllowIntsecSessionMesh bool
	RemoteExecActorHost    string
	RemoteExecPort         int
	RemoteExecAudience     string
	RemoteExecAtespaces    []string
	FactoryRunActorHost    string
	FactoryRunAudience     string // empty means DefaultFactoryRunAudience
	FactoryRunAtespaces    []string

	FactoryObserveActorHost string
	FactoryObserveAudience  string   // empty means DefaultFactoryObserveAudience
	FactoryObserveAtespaces []string // each one also needs the factory-run route

	HTTPClient *http.Client
}

// residentOrchestrator reports a role that decides for the factory and stays
// parked between its turns.
func residentOrchestrator(role string) bool {
	return role == "orchestrator" || role == "factory_orchestrator" || role == "perf_orchestrator"
}

func (a *RunnerActivities) sessionMeshEnabledFor(atespace string) bool {
	if strings.TrimSpace(a.SessionMeshActorHost) == "" {
		return false
	}
	sp := strings.TrimSpace(atespace)
	if sp == "" || sp == EvaluatorAtespace || len(a.SessionMeshAtespaces) == 0 {
		return false
	}
	if sp == "factory-intsec" && !a.AllowIntsecSessionMesh {
		return false
	}
	return slices.Contains(a.SessionMeshAtespaces, sp)
}

// remoteExecEnabledFor reports whether actors of the atespace may call the
// session server of factory-bazel-remote. An evaluator holds no credential
// (OPT-1) and private INTSEC work stays in its own atespace, so no
// configuration opens it for them.
func (a *RunnerActivities) remoteExecEnabledFor(atespace string) bool {
	if strings.TrimSpace(a.RemoteExecActorHost) == "" || strings.TrimSpace(a.RemoteExecAudience) == "" {
		return false
	}
	sp := strings.TrimSpace(atespace)
	if sp == "" || sp == "factory-intsec" || sp == EvaluatorAtespace {
		return false
	}
	return slices.Contains(a.RemoteExecAtespaces, sp)
}

// clusterHostnames returns the FQDN of a Service and its short .svc name.
func clusterHostnames(host string) []string {
	if idx := strings.Index(host, ".svc."); idx > 0 {
		return []string{host, host[:idx+len(".svc")]}
	}
	return []string{host}
}

// factoryRunEnabledFor reports whether the actors of an atespace get a route to
// factory-run. No list admits an evaluator (OPT-1) or factory-intsec.
// invariant: HOME-2512-1
func (a *RunnerActivities) factoryRunEnabledFor(atespace string) bool {
	sp := strings.TrimSpace(atespace)
	if strings.TrimSpace(a.FactoryRunActorHost) == "" || sp == "" || sp == EvaluatorAtespace || sp == "factory-intsec" {
		return false
	}
	return slices.Contains(a.FactoryRunAtespaces, sp)
}

// factoryObserveEnabledFor reports whether the actors of an atespace get a route
// to factory-observe. They use it through factory-run, so an atespace without
// that route gets none.
// invariant: HOME-2512-1
func (a *RunnerActivities) factoryObserveEnabledFor(atespace string) bool {
	return strings.TrimSpace(a.FactoryObserveActorHost) != "" && a.factoryRunEnabledFor(atespace) &&
		slices.Contains(a.FactoryObserveAtespaces, strings.TrimSpace(atespace))
}

// actorJWTRule opens port 8080 of a Service and replaces Authorization with an
// actor JWT for the audience.
func actorJWTRule(host, audience string) *ateapi.EgressRule {
	return &ateapi.EgressRule{
		Http: &ateapi.HttpRule{
			Hostnames: clusterHostnames(strings.TrimSpace(host)),
			Ports:     &ateapi.Ports{Numbers: []int32{8080}},
			Effects: &ateapi.HttpRuleEffects{
				ReplaceHeaders: []*ateapi.CredentialHeader{
					{
						Header: "Authorization",
						Prefix: "Bearer ",
						ActorJwt: &ateapi.ActorJwtSource{
							Audiences:         []string{audience},
							ExpirationSeconds: 900,
						},
					},
				},
			},
		},
	}
}

type reserveGrantWireRequest struct {
	TurnID           string          `json:"turn_id"`
	WorkflowID       string          `json:"workflow_id"`
	TurnSeq          int             `json:"turn_seq"`
	Atespace         string          `json:"atespace"`
	PoolNamespace    string          `json:"pool_namespace"`
	PoolName         string          `json:"pool_name"`
	ActorName        string          `json:"actor_name"`
	Generation       int64           `json:"generation"`
	Role             string          `json:"role"`
	ModelAllowlist   []string        `json:"model_allowlist,omitempty"`
	TaskPin          string          `json:"task_pin,omitempty"`
	InputKeys        []InputRef      `json:"input_keys,omitempty"`
	Assignment       *TurnAssignment `json:"assignment,omitempty"`
	OutputPrefix     string          `json:"output_prefix"`
	MaxConcurrency   int             `json:"max_concurrency,omitempty"`
	BudgetMicros     int64           `json:"budget_micros,omitempty"`
	ExpiresInSeconds int64           `json:"expires_in_seconds,omitempty"`
}

// ReserveGrant calls POST /internal/v1/grants/reserve on factory-artifacts.
func (a *RunnerActivities) ReserveGrant(ctx context.Context, in ReserveGrantInput) (ReserveGrantResult, error) {
	if strings.TrimSpace(in.TurnID) == "" || strings.TrimSpace(in.Atespace) == "" {
		return ReserveGrantResult{}, errors.New("reserve grant: turn_id and atespace are required")
	}
	gen := in.Generation
	if gen <= 0 {
		gen = 1
	}
	actorName := strings.TrimSpace(in.ActorName)
	if actorName == "" {
		actorName = DeterministicActorName(in.TurnID, gen)
	}
	workflowID := strings.TrimSpace(in.WorkflowID)
	if workflowID == "" {
		workflowID = in.TurnID
	}
	turnSeq := in.TurnSeq
	if turnSeq <= 0 {
		turnSeq = 1
	}
	poolName := strings.TrimSpace(in.PoolName)
	if poolName == "" {
		poolName = strings.TrimSpace(in.Pool)
	}
	if poolName == "" {
		poolName = strings.TrimSpace(in.ActorTemplate)
	}
	if poolName == "" {
		poolName = "default"
	}
	poolNamespace := strings.TrimSpace(in.PoolNamespace)
	if poolNamespace == "" {
		// Pending demand must match the shared pool's HPA namespace.
		switch poolName {
		case "orchestrator-v2", "coder-v2-systrap", "reviewer-v2-systrap", "evaluator-v2":
			poolNamespace = "substrate-" + poolName
		default:
			poolNamespace = in.Atespace
		}
	}
	role := strings.TrimSpace(in.Role)
	if role == "" {
		role = "coder"
	}
	outputPrefix := strings.Trim(strings.TrimSpace(in.OutputPrefix), "/")
	if outputPrefix == "" {
		outputPrefix = "turns/" + strings.Trim(in.TurnID, "/")
	}

	var assignmentCopy *TurnAssignment
	if in.Assignment != nil {
		cp := *in.Assignment
		// Scheduled planners use the pass name as the grant role.
		cp.Interactive = in.Atespace != "factory-intsec" && role != "intsec" &&
			(role == "coder" || role == "reviewer" || role == "planner" || residentOrchestrator(role) || in.Atespace == "factory-r-homelab-planner")
		if len(in.Assignment.Env) > 0 {
			cp.Env = make(map[string]string, len(in.Assignment.Env))
			for k, v := range in.Assignment.Env {
				cp.Env[k] = v
			}
		}
		if effort := strings.ToLower(strings.TrimSpace(cp.ReasoningEffort)); effort != "" &&
			strings.EqualFold(strings.TrimSpace(cp.CLI), "codex") &&
			strings.TrimSpace(a.BrokerActorHost) != "" &&
			cp.Env["OPENAI_BASE_URL"] == "" {
			if cp.Env == nil {
				cp.Env = make(map[string]string, 1)
			}
			cp.Env["OPENAI_BASE_URL"] = "http://" + strings.TrimSpace(a.BrokerActorHost) + "/v1/effort/" + effort
		}
		if a.sessionMeshEnabledFor(in.Atespace) && cp.Env["SESSION_MESH_URL"] == "" {
			if cp.Env == nil {
				cp.Env = make(map[string]string, 1)
			}
			cp.Env["SESSION_MESH_URL"] = "http://" + strings.TrimSpace(a.SessionMeshActorHost) + ":4000/mcp"
		}
		if a.factoryRunEnabledFor(in.Atespace) && cp.Env["FACTORY_RUN_URL"] == "" {
			if cp.Env == nil {
				cp.Env = make(map[string]string, 1)
			}
			cp.Env["FACTORY_RUN_URL"] = "http://" + strings.TrimSpace(a.FactoryRunActorHost) + ":8080/mcp"
		}
		// An orchestrator reads its inbox during the turn, and it cannot park
		// without the mesh. Set here, the mode is not in a workflow history.
		if a.sessionMeshEnabledFor(in.Atespace) && residentOrchestrator(role) && cp.Env[residentEnv] == "" {
			cp.Env[residentEnv] = "true"
		}
		assignmentCopy = &cp
	}

	wireReq := reserveGrantWireRequest{
		TurnID:           in.TurnID,
		WorkflowID:       workflowID,
		TurnSeq:          turnSeq,
		Atespace:         in.Atespace,
		PoolNamespace:    poolNamespace,
		PoolName:         poolName,
		ActorName:        actorName,
		Generation:       int64(gen),
		Role:             role,
		ModelAllowlist:   in.ModelAllowlist,
		TaskPin:          in.TaskPin,
		InputKeys:        in.InputKeys,
		Assignment:       assignmentCopy,
		OutputPrefix:     outputPrefix,
		MaxConcurrency:   in.MaxConcurrency,
		BudgetMicros:     in.BudgetMicros,
		ExpiresInSeconds: in.ExpiresInSeconds,
	}

	var wireResp struct {
		TurnID    string `json:"turn_id"`
		GrantID   string `json:"grant_id"`
		ActorName string `json:"actor_name"`
	}
	if err := a.postArtifactsJSON(ctx, "/internal/v1/grants/reserve", wireReq, &wireResp); err != nil {
		return ReserveGrantResult{}, err
	}
	grantID := strings.TrimSpace(wireResp.TurnID)
	if grantID == "" {
		grantID = strings.TrimSpace(wireResp.GrantID)
	}
	if grantID == "" {
		grantID = in.TurnID
	}
	respActor := strings.TrimSpace(wireResp.ActorName)
	if respActor == "" {
		respActor = actorName
	}
	return ReserveGrantResult{
		GrantID:   grantID,
		ActorName: respActor,
	}, nil
}

// PutInput stages an input blob on factory-artifacts via
// PUT /internal/v1/grants/{turn_id}/inputs/{name} before activating the turn.
func (a *RunnerActivities) PutInput(ctx context.Context, in PutInputInput) (InputRef, error) {
	if strings.TrimSpace(in.TurnID) == "" || strings.TrimSpace(in.Name) == "" {
		return InputRef{}, errors.New("put input: turn_id and name are required")
	}
	base := strings.TrimRight(strings.TrimSpace(a.ArtifactsURL), "/")
	if base == "" {
		return InputRef{}, errors.New("factory-artifacts URL not configured")
	}
	path := "/internal/v1/grants/" + url.PathEscape(in.TurnID) + "/inputs/" + escapePathSegments(in.Name)
	sum := sha256.Sum256(in.Data)
	sumHex := hex.EncodeToString(sum[:])

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+path, bytes.NewReader(in.Data))
	if err != nil {
		return InputRef{}, err
	}
	ct := strings.TrimSpace(in.ContentType)
	if ct == "" {
		ct = "application/octet-stream"
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("X-Content-SHA256", sumHex)
	req.ContentLength = int64(len(in.Data))
	if err := a.attachBearer(req); err != nil {
		return InputRef{}, err
	}
	var out InputRef
	if err := a.doArtifactsJSON(req, &out); err != nil {
		return InputRef{}, err
	}
	return out, nil
}

// CreateActor calls ateapi.ControlClient.CreateActor with ate-preview-allowed: true.
func (a *RunnerActivities) CreateActor(ctx context.Context, in CreateActorInput) (CreateActorResult, error) {
	if a.ATEClient == nil {
		return CreateActorResult{}, errors.New("create actor: ateapi client not configured")
	}
	outCtx := metadata.AppendToOutgoingContext(ctx, ATEPreviewHeader, "true")
	actor, err := a.ATEClient.CreateActor(outCtx, &ateapi.CreateActorRequest{
		Actor: &ateapi.Actor{
			Metadata: &ateapi.ResourceMetadata{
				Atespace: in.Atespace,
				Name:     in.ActorName,
			},
			ActorTemplate: &ateapi.ObjectRef{
				Atespace: in.Atespace,
				Name:     in.ActorTemplate,
			},
		},
	})
	if err != nil {
		if status.Code(err) == codes.AlreadyExists {
			existing, getErr := a.ATEClient.GetActor(outCtx, &ateapi.GetActorRequest{
				Actor: &ateapi.ObjectRef{
					Atespace: in.Atespace,
					Name:     in.ActorName,
				},
			})
			if getErr != nil {
				return CreateActorResult{}, fmt.Errorf("create actor %s/%s already exists and get failed: %w", in.Atespace, in.ActorName, getErr)
			}
			actor = existing
		} else {
			return CreateActorResult{}, fmt.Errorf("create actor %s/%s: %w", in.Atespace, in.ActorName, err)
		}
	}
	uid := actor.GetMetadata().GetUid()
	if strings.TrimSpace(uid) == "" {
		return CreateActorResult{}, fmt.Errorf("create actor %s/%s: empty actor UID returned", in.Atespace, in.ActorName)
	}
	return CreateActorResult{
		ActorName: in.ActorName,
		ActorUID:  uid,
	}, nil
}

// CreateActorEgressPolicy creates the actor's Substrate EgressPolicy so
// atenet-egress permits outbound HTTP calls to factory-artifacts (and, when
// configured for the atespace, factory-broker, session-mesh,
// factory-bazel-remote, factory-run and factory-observe) and injects
// audience-scoped Actor JWTs.
func (a *RunnerActivities) CreateActorEgressPolicy(ctx context.Context, in CreateActorEgressPolicyInput) error {
	if a.ATEClient == nil {
		return errors.New("create actor egress policy: ateapi client not configured")
	}
	if strings.TrimSpace(in.Atespace) == "" || strings.TrimSpace(in.ActorName) == "" {
		return errors.New("create actor egress policy: atespace and actor_name are required")
	}
	artifactsHost := strings.TrimSpace(a.ArtifactsActorHost)
	if artifactsHost == "" {
		return errors.New("create actor egress policy: artifactsActorHost is not configured")
	}
	artifactsAud := strings.TrimSpace(a.ArtifactsAudience)
	if artifactsAud == "" {
		if in.Atespace == "factory-intsec" {
			artifactsAud = "factory-artifacts-intsec"
		} else {
			artifactsAud = "factory-artifacts"
		}
	}

	rules := []*ateapi.EgressRule{
		{
			Http: &ateapi.HttpRule{
				Hostnames: []string{artifactsHost},
				Ports:     &ateapi.Ports{Numbers: []int32{8080}},
				Effects: &ateapi.HttpRuleEffects{
					ReplaceHeaders: []*ateapi.CredentialHeader{
						{
							Header: "Authorization",
							Prefix: "Bearer ",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{artifactsAud},
								ExpirationSeconds: 900,
							},
						},
					},
				},
			},
		},
	}

	// An evaluator runs the code of a candidate and calls no model, so it gets no
	// broker token (OPT-1).
	if brokerHost := strings.TrimSpace(a.BrokerActorHost); brokerHost != "" && in.Atespace != EvaluatorAtespace {
		rules = append(rules, &ateapi.EgressRule{
			Http: &ateapi.HttpRule{
				Hostnames: []string{brokerHost},
				Ports:     &ateapi.Ports{Numbers: []int32{80, 8080}},
				Effects: &ateapi.HttpRuleEffects{
					ReplaceHeaders: []*ateapi.CredentialHeader{
						{
							Header: "Authorization",
							Prefix: "Bearer ",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{"factory-broker"},
								ExpirationSeconds: 900,
							},
						},
						{
							Header: "x-api-key",
							Prefix: "",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{"factory-broker"},
								ExpirationSeconds: 900,
							},
						},
					},
				},
			},
		})
	}

	if a.sessionMeshEnabledFor(in.Atespace) {
		rules = append(rules, &ateapi.EgressRule{
			Http: &ateapi.HttpRule{
				Hostnames: clusterHostnames(strings.TrimSpace(a.SessionMeshActorHost)),
				Ports:     &ateapi.Ports{Numbers: []int32{4000}},
				Effects: &ateapi.HttpRuleEffects{
					ReplaceHeaders: []*ateapi.CredentialHeader{
						{
							Header: "x-mesh-authorization",
							Prefix: "Bearer ",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{"session-mesh"},
								ExpirationSeconds: 900,
							},
						},
					},
				},
			},
		})
	}

	// The session server verifies this JWT: its sub owns the session, and its
	// atespace sets the permissions.
	if a.remoteExecEnabledFor(in.Atespace) {
		port := int32(8080)
		if a.RemoteExecPort > 0 {
			port = int32(a.RemoteExecPort)
		}
		rules = append(rules, &ateapi.EgressRule{
			Http: &ateapi.HttpRule{
				Hostnames: clusterHostnames(strings.TrimSpace(a.RemoteExecActorHost)),
				Ports:     &ateapi.Ports{Numbers: []int32{port}},
				Effects: &ateapi.HttpRuleEffects{
					ReplaceHeaders: []*ateapi.CredentialHeader{
						{
							Header: "Authorization",
							Prefix: "Bearer ",
							ActorJwt: &ateapi.ActorJwtSource{
								Audiences:         []string{strings.TrimSpace(a.RemoteExecAudience)},
								ExpirationSeconds: 900,
							},
						},
					},
				},
			},
		})
	}

	if a.factoryRunEnabledFor(in.Atespace) {
		rules = append(rules, actorJWTRule(a.FactoryRunActorHost, cmp.Or(strings.TrimSpace(a.FactoryRunAudience), DefaultFactoryRunAudience)))
	}
	// A code-runner child of factory-run inherits this rule and connects to
	// factory-observe before it starts a script. An HttpRule has no path, so
	// factory-observe itself accepts the audience on /repository/mcp and not on
	// /mcp.
	if a.factoryObserveEnabledFor(in.Atespace) {
		rules = append(rules, actorJWTRule(a.FactoryObserveActorHost, cmp.Or(strings.TrimSpace(a.FactoryObserveAudience), DefaultFactoryObserveAudience)))
	}

	outCtx := metadata.AppendToOutgoingContext(ctx, ATEPreviewHeader, "true")
	_, err := a.ATEClient.CreateActorEgressPolicy(outCtx, &ateapi.CreateActorEgressPolicyRequest{
		Actor: &ateapi.ObjectRef{
			Atespace: in.Atespace,
			Name:     in.ActorName,
		},
		EgressPolicy: &ateapi.EgressPolicy{
			Metadata: &ateapi.ResourceMetadata{
				Atespace: in.Atespace,
				Name:     "default",
			},
			Rules: rules,
		},
	})
	if status.Code(err) == codes.AlreadyExists {
		return nil
	}
	if err != nil {
		return fmt.Errorf("create actor egress policy %s/%s: %w", in.Atespace, in.ActorName, err)
	}
	return nil
}

// ActivateGrant binds (actor_uid, actor_name) on factory-artifacts via
// POST /internal/v1/grants/{turn_id}/activate.
func (a *RunnerActivities) ActivateGrant(ctx context.Context, in ActivateGrantInput) error {
	turnID := strings.TrimSpace(in.TurnID)
	if turnID == "" {
		turnID = strings.TrimSpace(in.GrantID)
	}
	if turnID == "" || strings.TrimSpace(in.ActorUID) == "" {
		return errors.New("activate grant: grant_id/turn_id and actor_uid are required")
	}
	path := "/internal/v1/grants/" + url.PathEscape(turnID) + "/activate"
	body := struct {
		ActorUID  string `json:"actor_uid"`
		ActorName string `json:"actor_name,omitempty"`
	}{
		ActorUID:  in.ActorUID,
		ActorName: in.ActorName,
	}
	return a.postArtifactsJSON(ctx, path, body, nil)
}

// ResumeActor resumes or starts the Substrate actor (with ate-preview-allowed: true).
func (a *RunnerActivities) ResumeActor(ctx context.Context, in ResumeActorInput) (ResumeActorResult, error) {
	if a.ATEClient == nil {
		return ResumeActorResult{}, errors.New("resume actor: ateapi client not configured")
	}
	outCtx := metadata.AppendToOutgoingContext(ctx, ATEPreviewHeader, "true")
	resp, err := a.ATEClient.ResumeActor(outCtx, &ateapi.ResumeActorRequest{
		Actor: &ateapi.ObjectRef{
			Atespace: in.Atespace,
			Name:     in.ActorName,
		},
	})
	if err != nil {
		err = fmt.Errorf("resume actor %s/%s: %w", in.Atespace, in.ActorName, err)
		// A start that fails can crash the actor, and then each later one is refused.
		if ended := a.actorEnded(outCtx, in.Atespace, in.ActorName, err); ended != nil {
			return ResumeActorResult{}, ended
		}
		return ResumeActorResult{}, err
	}
	return ResumeActorResult{
		Resumed: resp.GetResumed(),
		State:   resp.GetActor().GetStatus().GetState().String(),
	}, nil
}

type grantStatusWireResponse struct {
	Grant struct {
		TurnID       string `json:"turn_id"`
		State        string `json:"state"`
		OutputPrefix string `json:"output_prefix"`
		Assignment   struct {
			Env map[string]string `json:"env"`
		} `json:"assignment"`
	} `json:"grant"`
	Blobs          []TurnBlob `json:"blobs"`
	Committed      bool       `json:"committed"`
	ManifestKey    string     `json:"manifest_key"`
	ManifestSHA256 string     `json:"manifest_sha256"`
	Outcome        string     `json:"outcome"`
}

// residentEnv turns on the resident mode of turn-agent (RFC 2 section 3.4).
const residentEnv = "TURN_AGENT_RESIDENT"

// ResidentAssignment reports whether the environment of an assignment asks for a
// resident actor.
func ResidentAssignment(env map[string]string) bool {
	on, _ := strconv.ParseBool(env[residentEnv])
	return on
}

// TurnBlob is one blob that factory-artifacts recorded for a turn.
type TurnBlob struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

var wakeManifest = regexp.MustCompile(`^(wakes/[0-9]{4,}/)manifest\.json$`)

// WakePrefix returns the directory of a wake, such as wakes/0001/, when name is
// the manifest of that wake. A resident turn-agent uploads this manifest as the
// last blob of the wake. It makes no POST /v1/commit, which would end the grant.
func WakePrefix(name string) (string, bool) {
	m := wakeManifest.FindStringSubmatch(name)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// latestWake returns the manifest of the last committed wake of a resident turn.
func (g *grantStatusWireResponse) latestWake() (TurnBlob, bool) {
	var last TurnBlob
	if !ResidentAssignment(g.Grant.Assignment.Env) {
		return last, false
	}
	for _, b := range g.Blobs {
		// A number with more digits is a later wake.
		if _, ok := WakePrefix(b.Name); ok && b.SHA256 != "" &&
			(len(b.Name) > len(last.Name) || len(b.Name) == len(last.Name) && b.Name > last.Name) {
			last = b
		}
	}
	return last, last.Name != ""
}

// RequestDir is the directory of the inputs of a request, such as
// requests/0002/. The first request of an actor has the plain names, because
// they are the inputs of its assignment.
func RequestDir(request int) string {
	if request <= 1 {
		return ""
	}
	return fmt.Sprintf("requests/%04d/", request)
}

// requestWake returns the manifest of the wake that carried a request. The
// turn-agent uploads the marker wakes/NNNN/request-MMMM before that manifest.
func (g *grantStatusWireResponse) requestWake(request int) (TurnBlob, bool) {
	marker := fmt.Sprintf("request-%04d", request)
	for _, b := range g.Blobs {
		dir, ok := WakePrefix(b.Name)
		if ok && b.SHA256 != "" && slices.ContainsFunc(g.Blobs, func(m TurnBlob) bool { return m.Name == dir+marker }) {
			return b, true
		}
	}
	return TurnBlob{}, false
}

// answer returns the wake that ends the wait for request, and whether the actor
// stays for a later one. A turn-agent without markers answers only the first
// request, with its last wake.
func (g *grantStatusWireResponse) answer(request int) (wake TurnBlob, resident, ok bool) {
	if request > 0 {
		if wake, ok = g.requestWake(request); ok || request > 1 {
			return wake, ok, ok
		}
	}
	wake, ok = g.latestWake()
	return wake, false, ok
}

// AwaitTurnCommit polls GET /internal/v1/grants/{turn_id} on factory-artifacts
// until the turn's single-winner manifest commits, a resident turn commits a
// wake, the grant terminates, or the actor crashes without committing.
func (a *RunnerActivities) AwaitTurnCommit(ctx context.Context, in AwaitTurnCommitInput) (AwaitTurnCommitResult, error) {
	if strings.TrimSpace(in.TurnID) == "" {
		return AwaitTurnCommitResult{}, errors.New("await turn commit: turn_id is required")
	}
	pollEvery := in.PollInterval
	if pollEvery <= 0 {
		pollEvery = defaultCommitPollInterval
	}
	path := "/internal/v1/grants/" + url.PathEscape(in.TurnID)
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()

	checkGrant := func() (AwaitTurnCommitResult, bool, error) {
		var statusResp grantStatusWireResponse
		if err := a.getArtifactsJSON(ctx, path, &statusResp); err != nil {
			return AwaitTurnCommitResult{}, false, err
		}
		if statusResp.Committed || statusResp.Grant.State == "committed" {
			turnID := statusResp.Grant.TurnID
			if turnID == "" {
				turnID = in.TurnID
			}
			return AwaitTurnCommitResult{
				TurnID:         turnID,
				Committed:      true,
				ManifestKey:    statusResp.ManifestKey,
				ManifestSHA256: statusResp.ManifestSHA256,
				Outcome:        statusResp.Outcome,
			}, true, nil
		}
		if wake, resident, ok := statusResp.answer(in.Request); ok {
			// author-apply reads the exit code of the CLI from the manifest.
			return AwaitTurnCommitResult{
				TurnID:         in.TurnID,
				Committed:      true,
				ManifestKey:    strings.TrimRight(statusResp.Grant.OutputPrefix, "/") + "/" + wake.Name,
				ManifestSHA256: wake.SHA256,
				Resident:       resident && statusResp.Grant.State == "active",
			}, true, nil
		}
		if statusResp.Grant.State == "revoked" || statusResp.Grant.State == "expired" {
			return AwaitTurnCommitResult{}, false, temporal.NewNonRetryableApplicationError(
				fmt.Sprintf("turn %s grant %s before commit", in.TurnID, statusResp.Grant.State),
				"GrantTerminated",
				nil,
			)
		}
		return AwaitTurnCommitResult{}, false, nil
	}

	for {
		res, done, err := checkGrant()
		if done {
			return res, nil
		}
		if err != nil {
			var appErr *temporal.ApplicationError
			if errors.As(err, &appErr) && appErr.NonRetryable() {
				return AwaitTurnCommitResult{}, err
			}
			if conflict.IsConflict(err) {
				return AwaitTurnCommitResult{}, err
			}
		}
		if a.ATEClient != nil && strings.TrimSpace(in.Atespace) != "" && strings.TrimSpace(in.ActorName) != "" {
			outCtx := metadata.AppendToOutgoingContext(ctx, ATEPreviewHeader, "true")
			ended, suspended := a.actorState(outCtx, in.Atespace, in.ActorName, nil)
			if suspended && in.Request > 0 {
				// The state decides, not the first call: a wake during the grace
				// window of a park has no effect, and the actor suspends after it.
				if activity.IsActivity(ctx) {
					activity.RecordHeartbeat(ctx, in.TurnID)
				}
				wakeCtx, cancel := context.WithTimeout(ctx, wakeCallTimeout)
				_, err := a.ResumeActor(wakeCtx, ResumeActorInput{Atespace: in.Atespace, ActorName: in.ActorName})
				cancel()
				if err != nil && ctx.Err() == nil {
					log.Printf("await turn commit: actor %s/%s did not wake, trying again: %v", in.Atespace, in.ActorName, err)
				}
			}
			if ended != nil {
				// The commit can come just before the end of the actor, so the grant
				// has the last word. An outage is no answer: the next poll asks again.
				res, done, err := checkGrant()
				if done {
					return res, nil
				}
				if err == nil || errors.Is(err, conflict.ErrRefused) {
					return AwaitTurnCommitResult{}, ended
				}
			}
		}
		if activity.IsActivity(ctx) {
			activity.RecordHeartbeat(ctx, in.TurnID)
		}
		select {
		case <-ctx.Done():
			return AwaitTurnCommitResult{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

// actorEnded says why an actor can no longer commit its turn, or nil.
func (a *RunnerActivities) actorEnded(ctx context.Context, atespace, name string, cause error) error {
	ended, _ := a.actorState(ctx, atespace, name, cause)
	return ended
}

// actorState says why an actor can no longer commit its turn, and whether it is
// suspended. Only the answer of Agent Substrate counts: an outage ends no turn.
func (a *RunnerActivities) actorState(ctx context.Context, atespace, name string, cause error) (failure error, suspended bool) {
	ended := func(kind, how string) error {
		return temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("actor %s/%s %s before its turn committed", atespace, name, how), kind, cause)
	}
	actor, err := a.ATEClient.GetActor(ctx, &ateapi.GetActorRequest{
		Actor: &ateapi.ObjectRef{Atespace: atespace, Name: name},
	})
	if err != nil {
		// Substrate deletes an exited fork actor.
		if status.Code(err) == codes.NotFound {
			return ended("ActorNotFound", "disappeared"), false
		}
		return nil, false
	}
	st := actor.GetStatus()
	switch {
	case st.GetState() == ateapi.ActorState_ACTOR_STATE_CRASHED:
		return ended("ActorCrashed", "crashed"), false
	case st.GetState() == ateapi.ActorState_ACTOR_STATE_DELETING:
		return ended("ActorDeleting", "was deleted"), false
	case st.GetFork() != nil && st.GetFork().GetExitTime() != nil:
		return ended("ActorExitedWithoutCommit", fmt.Sprintf("exited (code=%d)", st.GetFork().GetExitCode())), false
	}
	return nil, st.GetState() == ateapi.ActorState_ACTOR_STATE_SUSPENDED
}

// RevokeGrant revokes a turn grant on factory-artifacts via
// POST /internal/v1/grants/{turn_id}/revoke. A turn without a grant has nothing
// to revoke.
func (a *RunnerActivities) RevokeGrant(ctx context.Context, in RevokeGrantInput) error {
	turnID := strings.TrimSpace(in.TurnID)
	if turnID == "" {
		turnID = strings.TrimSpace(in.GrantID)
	}
	if turnID == "" {
		return nil
	}
	path := "/internal/v1/grants/" + url.PathEscape(turnID) + "/revoke"
	err := a.postArtifactsJSON(ctx, path, map[string]string{"reason": in.Reason}, nil)
	if errors.Is(err, conflict.ErrNotFound) {
		return nil
	}
	return err
}

// DeleteActor reconciles the actor UID via GetActor if omitted and deletes the actor
// with UID fencing. Missing actors (NotFound) succeed idempotently.
func (a *RunnerActivities) DeleteActor(ctx context.Context, in DeleteActorInput) error {
	if a.ATEClient == nil || strings.TrimSpace(in.ActorName) == "" {
		return nil
	}
	outCtx := metadata.AppendToOutgoingContext(ctx, ATEPreviewHeader, "true")
	uid := strings.TrimSpace(in.ActorUID)
	if uid == "" {
		actor, err := a.ATEClient.GetActor(outCtx, &ateapi.GetActorRequest{
			Actor: &ateapi.ObjectRef{
				Atespace: in.Atespace,
				Name:     in.ActorName,
			},
		})
		if status.Code(err) == codes.NotFound {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reconcile actor %s/%s: %w", in.Atespace, in.ActorName, err)
		}
		uid = actor.GetMetadata().GetUid()
	}
	_, err := a.ATEClient.DeleteActor(outCtx, &ateapi.DeleteActorRequest{
		Actor: &ateapi.ObjectRef{
			Atespace: in.Atespace,
			Name:     in.ActorName,
		},
		Options: &ateapi.DeleteOptions{
			Uid: uid,
		},
	})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete actor %s/%s: %w", in.Atespace, in.ActorName, err)
	}
	return nil
}

// ExecuteScheduledPass executes a named scheduled pass activity.
func (a *RunnerActivities) ExecuteScheduledPass(_ context.Context, in ScheduledPassInput) (ScheduledPassOutput, error) {
	if strings.TrimSpace(in.PassName) == "" {
		return ScheduledPassOutput{}, errors.New("scheduled pass: pass_name is required")
	}
	return ScheduledPassOutput{
		PassName: in.PassName,
		Bucket:   in.Bucket,
		Status:   "completed",
	}, nil
}

func (a *RunnerActivities) httpClient() *http.Client {
	if a.HTTPClient != nil {
		return a.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (a *RunnerActivities) postArtifactsJSON(ctx context.Context, path string, reqBody any, respOut any) error {
	base := strings.TrimRight(strings.TrimSpace(a.ArtifactsURL), "/")
	if base == "" {
		return errors.New("factory-artifacts URL not configured")
	}
	encoded, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("marshal request %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := a.attachBearer(req); err != nil {
		return err
	}
	return a.doArtifactsJSON(req, respOut)
}

func (a *RunnerActivities) getArtifactsJSON(ctx context.Context, path string, respOut any) error {
	base := strings.TrimRight(strings.TrimSpace(a.ArtifactsURL), "/")
	if base == "" {
		return errors.New("factory-artifacts URL not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	if err := a.attachBearer(req); err != nil {
		return err
	}
	return a.doArtifactsJSON(req, respOut)
}

func (a *RunnerActivities) attachBearer(req *http.Request) error {
	if strings.TrimSpace(a.ArtifactsTokenFile) == "" {
		return nil
	}
	raw, err := os.ReadFile(a.ArtifactsTokenFile)
	if err != nil {
		return fmt.Errorf("read artifacts SA token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return nil
}

func (a *RunnerActivities) doArtifactsJSON(req *http.Request, respOut any) error {
	resp, err := a.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseReadBytes))
	if err != nil {
		return fmt.Errorf("read artifacts response: %w", err)
	}
	if statusErr := conflict.WrapHTTPStatus(resp.StatusCode, "factory-artifacts", strings.TrimSpace(string(body))); statusErr != nil {
		return statusErr
	}
	if respOut != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, respOut); err != nil {
			return fmt.Errorf("decode artifacts response: %w", err)
		}
	}
	return nil
}

func escapePathSegments(cleanRel string) string {
	parts := strings.Split(strings.Trim(cleanRel, "/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}
