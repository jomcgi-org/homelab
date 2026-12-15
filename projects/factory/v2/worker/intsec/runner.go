package intsec

import (
	"context"
	"errors"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

// RunnerActivities implements the isolated intsec-runner Temporal activities
// strictly bound to Temporal namespace factory-intsec, atespace factory-intsec,
// factory-artifacts-intsec, and factory-intsec-bundles.
type RunnerActivities struct {
	Domain        DomainConfig
	Runner        *activities.RunnerActivities
	OrphanSweeper *schedules.OrphanSweeper
	AllowLoopback bool
}

func (a *RunnerActivities) validateDomain(atespace string) error {
	if err := ValidateRunnerDomain(a.Domain, a.AllowLoopback); err != nil {
		return err
	}
	if err := GuardAtespace(atespace); err != nil {
		return err
	}
	if a.Runner != nil {
		if err := GuardArtifactsURL(a.Runner.ArtifactsURL, a.AllowLoopback); err != nil {
			return err
		}
		if a.Runner.ArtifactsActorHost != "" {
			if err := GuardArtifactsActorHost(a.Runner.ArtifactsActorHost); err != nil {
				return err
			}
		}
		if a.Runner.ArtifactsAudience != "" {
			if err := GuardArtifactsAudience(a.Runner.ArtifactsAudience); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReserveIntsecGrant reserves a turn grant strictly on factory-artifacts-intsec
// for atespace factory-intsec.
func (a *RunnerActivities) ReserveIntsecGrant(ctx context.Context, in activities.ReserveGrantInput) (activities.ReserveGrantResult, error) {
	if err := a.validateDomain(in.Atespace); err != nil {
		return activities.ReserveGrantResult{}, err
	}
	if a.Runner == nil {
		return activities.ReserveGrantResult{}, errors.New("intsec-runner: underlying runner activities not configured")
	}
	if in.PoolNamespace != "" {
		if err := GuardPoolNamespace(in.PoolNamespace); err != nil {
			return activities.ReserveGrantResult{}, err
		}
	}
	return a.Runner.ReserveGrant(ctx, in)
}

// CreateIntsecActor creates a Substrate actor strictly in atespace factory-intsec.
func (a *RunnerActivities) CreateIntsecActor(ctx context.Context, in activities.CreateActorInput) (activities.CreateActorResult, error) {
	if err := a.validateDomain(in.Atespace); err != nil {
		return activities.CreateActorResult{}, err
	}
	if a.Runner == nil {
		return activities.CreateActorResult{}, errors.New("intsec-runner: underlying runner activities not configured")
	}
	return a.Runner.CreateActor(ctx, in)
}

// ActivateIntsecGrant binds (actor_uid, actor_name) strictly on factory-artifacts-intsec.
func (a *RunnerActivities) ActivateIntsecGrant(ctx context.Context, in activities.ActivateGrantInput) error {
	if err := a.validateDomain(in.Atespace); err != nil {
		return err
	}
	if a.Runner == nil {
		return errors.New("intsec-runner: underlying runner activities not configured")
	}
	return a.Runner.ActivateGrant(ctx, in)
}

// CreateIntsecEgressPolicy attaches an EgressPolicy targeting factory-artifacts-intsec
// with audience factory-artifacts-intsec only.
func (a *RunnerActivities) CreateIntsecEgressPolicy(ctx context.Context, in activities.CreateActorEgressPolicyInput) error {
	if err := a.validateDomain(in.Atespace); err != nil {
		return err
	}
	if a.Runner == nil {
		return errors.New("intsec-runner: underlying runner activities not configured")
	}
	if err := GuardArtifactsActorHost(a.Runner.ArtifactsActorHost); err != nil {
		return err
	}
	if err := GuardArtifactsAudience(a.Runner.ArtifactsAudience); err != nil {
		return err
	}
	return a.Runner.CreateActorEgressPolicy(ctx, in)
}

// ResumeIntsecActor resumes a scale-to-zero Systrap actor in factory-intsec.
func (a *RunnerActivities) ResumeIntsecActor(ctx context.Context, in activities.ResumeActorInput) (activities.ResumeActorResult, error) {
	if err := a.validateDomain(in.Atespace); err != nil {
		return activities.ResumeActorResult{}, err
	}
	if a.Runner == nil {
		return activities.ResumeActorResult{}, errors.New("intsec-runner: underlying runner activities not configured")
	}
	return a.Runner.ResumeActor(ctx, in)
}

// AwaitIntsecTurnCommit polls factory-artifacts-intsec until the turn commits.
func (a *RunnerActivities) AwaitIntsecTurnCommit(ctx context.Context, in activities.AwaitTurnCommitInput) (activities.AwaitTurnCommitResult, error) {
	if err := a.validateDomain(in.Atespace); err != nil {
		return activities.AwaitTurnCommitResult{}, err
	}
	if a.Runner == nil {
		return activities.AwaitTurnCommitResult{}, errors.New("intsec-runner: underlying runner activities not configured")
	}
	return a.Runner.AwaitTurnCommit(ctx, in)
}

// RevokeIntsecGrant revokes a grant on factory-artifacts-intsec.
func (a *RunnerActivities) RevokeIntsecGrant(ctx context.Context, in activities.RevokeGrantInput) error {
	if err := ValidateRunnerDomain(a.Domain, a.AllowLoopback); err != nil {
		return err
	}
	if a.Runner == nil {
		return errors.New("intsec-runner: underlying runner activities not configured")
	}
	if err := GuardArtifactsURL(a.Runner.ArtifactsURL, a.AllowLoopback); err != nil {
		return err
	}
	return a.Runner.RevokeGrant(ctx, in)
}

// DeleteIntsecActor deletes a Substrate actor strictly in factory-intsec.
func (a *RunnerActivities) DeleteIntsecActor(ctx context.Context, in activities.DeleteActorInput) error {
	if err := a.validateDomain(in.Atespace); err != nil {
		return err
	}
	if a.Runner == nil {
		return errors.New("intsec-runner: underlying runner activities not configured")
	}
	return a.Runner.DeleteActor(ctx, in)
}

// SweepIntsecOrphans sweeps orphan actors strictly inside atespace factory-intsec.
func (a *RunnerActivities) SweepIntsecOrphans(ctx context.Context, in schedules.OrphanSweepInput) (schedules.OrphanSweepResult, error) {
	if err := ValidateRunnerDomain(a.Domain, a.AllowLoopback); err != nil {
		return schedules.OrphanSweepResult{}, err
	}
	if len(in.Atespaces) == 0 {
		in.Atespaces = []string{Atespace}
	}
	for _, sp := range in.Atespaces {
		if err := GuardAtespace(sp); err != nil {
			return schedules.OrphanSweepResult{}, err
		}
	}
	if a.OrphanSweeper == nil {
		return schedules.OrphanSweepResult{}, errors.New("intsec-runner: orphan sweeper not configured")
	}
	return a.OrphanSweeper.Sweep(ctx, in)
}
