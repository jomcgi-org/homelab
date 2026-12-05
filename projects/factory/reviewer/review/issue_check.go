package review

import (
	"context"
)

func init() { afterScope.register(20, issueEvidence) }

func issueEvidence(ctx context.Context, c evidenceContext) string {
	applyIssueFindings(c.report, c.inputs.issues)
	return ""
}
