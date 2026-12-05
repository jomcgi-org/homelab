package review

import (
	"context"
)

func init() {
	beforeScope.register(10, collectGoal)
	afterScope.register(30, goalEvidence)
}

func goalEvidence(ctx context.Context, c evidenceContext) string {
	if c.binding.ItsaplanProject != "" {
		applyGoal(c.report, c.prior, c.binding.ItsaplanProject, c.goalKey, c.inputs.goal)
	}
	return ""
}

func collectGoal(ctx context.Context, c evidenceContext) string {
	if c.goalKey == "" {
		c.inputs.goal = nil
	} else {
		c.inputs.goal = c.engine.goalCheck(ctx, c.binding, c.pr, c.round, c.inputs, c.report, headActivation(c.pr.HeadSHA, c.commits), c.log)
	}
	return ""
}
