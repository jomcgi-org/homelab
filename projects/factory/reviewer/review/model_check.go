package review

import (
	"context"
	"slices"
)

func init() { afterScope.register(10, modelEvidence) }

func modelEvidence(ctx context.Context, c evidenceContext) string {
	e, b, pr, in, r, l := c.engine, c.binding, c.pr, c.inputs, c.report, c.log
	if e.cfg.ModelChecks && modelPaths(in.files) {
		// The service derives every required run from the diff and runs
		// it on its sidecar. An agent receipt for the same run is a
		// cross-check; the sidecar's own receipts replace the agent's
		// copies, so a published counterexample is always the verified one.
		verified, err := e.verifyModelRuns(ctx, b, pr.HeadSHA, serviceModelRuns(pr.HeadSHA, in.files, r.ModelRuns))
		if err != nil {
			return "incomplete independent model verification: " + err.Error()
		}
		// The pr-checks gate below covers the replay targets.
		r.ModelRuns, r.SimulationHead, r.modelFindings = verified, pr.HeadSHA, nil
		if err := r.applyModelRuns(pr.HeadSHA, in.files); err != nil {
			return err.Error()
		}
		if len(r.ModelRuns) > 0 && !slices.ContainsFunc(r.ModelRuns, func(run modelRun) bool {
			return run.Status == "violation" && !(run.Mode == "check" && run.Invariant != "" && expectedModelViolation[run.Config] == run.Invariant)
		}) {
			// Each model supplies data to its corresponding Go replay target.
			if !slices.ContainsFunc(b.RequiredChecks, func(c Check) bool { return c.Name == "pr-checks" }) {
				return "the binding has no required PR simulation check"
			}
			if green, err := e.requiredGreen(ctx, b, pr.HeadSHA, l); err != nil || !green {
				return "the PR simulation check has no successful result for this head"
			}
		}
	}

	return ""
}
