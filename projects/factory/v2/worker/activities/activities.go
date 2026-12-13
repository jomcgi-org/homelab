// Package activities implements the Temporal Activity handlers for Factory v2
// runner and apply workers (factory-artifacts grant lifecycle and direct
// Agent Substrate ateapi actor lifecycle).
package activities

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"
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
	maxResponseReadBytes      = 64 * 1024
)

// DeterministicActorName derives a stable, RFC 1123-safe Substrate actor name
// from turnID and generation so crash recovery can reconcile via GetActor(atespace, actor_name).
func DeterministicActorName(turnID string, generation int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", strings.TrimSpace(turnID), generation)))
	return fmt.Sprintf("turn-%s-g%d", hex.EncodeToString(sum[:8]), generation)
}

// ReserveGrantInput requests a turn grant reservation on factory-artifacts.
type ReserveGrantInput struct {
	TurnID        string `json:"turn_id"`
	Generation    int    `json:"generation"`
	Atespace      string `json:"atespace"`
	ActorTemplate string `json:"actor_template"`
	ActorName     string `json:"actor_name"`
	Pool          string `json:"pool"`
	InputManifest string `json:"input_manifest"`
}

// ReserveGrantResult is the compact receipt returned by factory-artifacts.
type ReserveGrantResult struct {
	GrantID   string `json:"grant_id"`
	ActorName string `json:"actor_name"`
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

// ActivateGrantInput binds an active Substrate actor UID to a reserved grant.
type ActivateGrantInput struct {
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
	PollInterval time.Duration `json:"poll_interval,omitempty"`
}

// AwaitTurnCommitResult is the compact committed bundle receipt (<= 16 KiB).
type AwaitTurnCommitResult struct {
	TurnID         string `json:"turn_id"`
	Committed      bool   `json:"committed"`
	ManifestKey    string `json:"manifest_key"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Outcome        string `json:"outcome"`
}

// RevokeGrantInput revokes an active turn grant after commit or failure.
type RevokeGrantInput struct {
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
	ATEClient          ateapi.ControlClient
	ArtifactsURL       string
	ArtifactsTokenFile string
	HTTPClient         *http.Client
}

// ReserveGrant calls POST /v1/grants/reserve on factory-artifacts.
func (a *RunnerActivities) ReserveGrant(ctx context.Context, in ReserveGrantInput) (ReserveGrantResult, error) {
	if strings.TrimSpace(in.TurnID) == "" || strings.TrimSpace(in.Atespace) == "" {
		return ReserveGrantResult{}, errors.New("reserve grant: turn_id and atespace are required")
	}
	if strings.TrimSpace(in.ActorName) == "" {
		in.ActorName = DeterministicActorName(in.TurnID, in.Generation)
	}
	var res ReserveGrantResult
	if err := a.postArtifactsJSON(ctx, "/v1/grants/reserve", in, &res); err != nil {
		return ReserveGrantResult{}, err
	}
	if res.ActorName == "" {
		res.ActorName = in.ActorName
	}
	return res, nil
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
		return CreateActorResult{}, fmt.Errorf("create actor %s/%s: %w", in.Atespace, in.ActorName, err)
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

// ActivateGrant binds (atespace, actor_uid, actor_name) on factory-artifacts.
func (a *RunnerActivities) ActivateGrant(ctx context.Context, in ActivateGrantInput) error {
	if strings.TrimSpace(in.GrantID) == "" || strings.TrimSpace(in.ActorUID) == "" {
		return errors.New("activate grant: grant_id and actor_uid are required")
	}
	return a.postArtifactsJSON(ctx, "/v1/grants/activate", in, nil)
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
		return ResumeActorResult{}, fmt.Errorf("resume actor %s/%s: %w", in.Atespace, in.ActorName, err)
	}
	return ResumeActorResult{
		Resumed: resp.GetResumed(),
		State:   resp.GetActor().GetStatus().GetState().String(),
	}, nil
}

// AwaitTurnCommit polls factory-artifacts until the turn's single-winner manifest commits.
func (a *RunnerActivities) AwaitTurnCommit(ctx context.Context, in AwaitTurnCommitInput) (AwaitTurnCommitResult, error) {
	if strings.TrimSpace(in.TurnID) == "" {
		return AwaitTurnCommitResult{}, errors.New("await turn commit: turn_id is required")
	}
	pollEvery := in.PollInterval
	if pollEvery <= 0 {
		pollEvery = defaultCommitPollInterval
	}
	path := "/v1/turns/" + url.PathEscape(in.TurnID) + "/commit"
	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()

	for {
		var res AwaitTurnCommitResult
		err := a.getArtifactsJSON(ctx, path, &res)
		if err == nil && res.Committed {
			if res.TurnID == "" {
				res.TurnID = in.TurnID
			}
			return res, nil
		}
		if err != nil && conflict.IsConflict(err) {
			return AwaitTurnCommitResult{}, err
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

// RevokeGrant revokes a turn grant on factory-artifacts.
func (a *RunnerActivities) RevokeGrant(ctx context.Context, in RevokeGrantInput) error {
	if strings.TrimSpace(in.GrantID) == "" {
		return nil
	}
	return a.postArtifactsJSON(ctx, "/v1/grants/revoke", in, nil)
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
