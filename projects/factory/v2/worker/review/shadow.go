package review

import (
	"fmt"
	"strings"
	"time"
)

// ShadowComparisonInput provides v2's computed outcome and v1's read-only GitHub state.
type ShadowComparisonInput struct {
	Repository       string
	PRNumber         int
	HeadSHA          string
	BasisHash        string
	CheckName        string
	V2Verdict        VerdictResult
	SharedHead       bool
	MergeGroupActive bool
	RoundBlockers    []RoundBlocker
	V1CheckRuns      []CheckRun
	Now              time.Time
}

// ComputeShadowDiff compares v2's shadow-mode review result against v1's
// current GitHub check run on the same head (strictly read-only).
func ComputeShadowDiff(in ShadowComparisonInput) ShadowDiffRecord {
	checkName := strings.TrimSpace(in.CheckName)
	if checkName == "" {
		checkName = DefaultCheckName
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var latestV1 *CheckRun
	for i := range in.V1CheckRuns {
		c := &in.V1CheckRuns[i]
		if c.Name == checkName && c.HeadSHA == in.HeadSHA && c.Status == "completed" {
			if latestV1 == nil || c.ID > latestV1.ID {
				latestV1 = c
			}
		}
	}

	rec := ShadowDiffRecord{
		Repository:       in.Repository,
		PRNumber:         in.PRNumber,
		HeadSHA:          in.HeadSHA,
		BasisHash:        in.BasisHash,
		V2Verdict:        in.V2Verdict.Verdict,
		V2Conclusion:     in.V2Verdict.Conclusion,
		V2BlockingCount:  len(in.V2Verdict.BlockingFindings),
		V2HumanGate:      in.V2Verdict.HumanGatePending,
		SharedHead:       in.SharedHead,
		MergeGroupActive: in.MergeGroupActive,
		RoundBlockers:    in.RoundBlockers,
		RecordedAt:       now.UTC(),
	}

	if latestV1 == nil {
		rec.V1Verdict = "missing"
		rec.V1Conclusion = ""
		rec.Differences = append(rec.Differences, ShadowFieldDifference{
			Field:   "v1_check_run",
			V1Value: "missing",
			V2Value: rec.V2Verdict,
		})
		rec.ParityMatch = false
		return rec
	}

	rec.V1Conclusion = latestV1.Conclusion
	rec.V1HumanGate = isV1HumanGateRun(latestV1)
	rec.V1Verdict = classifyV1Verdict(latestV1, rec.V1HumanGate)

	if rec.V1Conclusion != rec.V2Conclusion {
		rec.Differences = append(rec.Differences, ShadowFieldDifference{
			Field:   "conclusion",
			V1Value: rec.V1Conclusion,
			V2Value: rec.V2Conclusion,
		})
	}
	if rec.V1Verdict != rec.V2Verdict {
		rec.Differences = append(rec.Differences, ShadowFieldDifference{
			Field:   "verdict",
			V1Value: rec.V1Verdict,
			V2Value: rec.V2Verdict,
		})
	}
	if rec.V1HumanGate != rec.V2HumanGate {
		rec.Differences = append(rec.Differences, ShadowFieldDifference{
			Field:   "human_gate",
			V1Value: fmt.Sprintf("%v", rec.V1HumanGate),
			V2Value: fmt.Sprintf("%v", rec.V2HumanGate),
		})
	}

	rec.ParityMatch = len(rec.Differences) == 0
	return rec
}

// Markers in the summary of a failed v1 check
// (projects/factory/reviewer/review/report.go).
const (
	v1GateOnlyMarker = "<!-- factory-review:human-gate-only -->"
	v1RetryMarker    = "<!-- factory-review:review-retry -->"
)

// noReportTitle is the title of the check when no turn gave a complete report.
const noReportTitle = "No review report"

// CheckVerdict is the verdict of a completed factory review check, from this
// reviewer or from v1. A failed check can also mean that the review waits.
func CheckVerdict(run *CheckRun) string {
	return classifyV1Verdict(run, isV1HumanGateRun(run))
}

func isV1HumanGateRun(run *CheckRun) bool {
	if run == nil {
		return false
	}
	lowerTitle := strings.ToLower(run.Title)
	return strings.Contains(lowerTitle, "waiting for a human review") ||
		strings.Contains(lowerTitle, "human approval") ||
		strings.Contains(run.Summary, v1GateOnlyMarker)
}

func classifyV1Verdict(run *CheckRun, humanGate bool) string {
	if run == nil {
		return "missing"
	}
	if run.Conclusion == ConclusionSuccess {
		if strings.EqualFold(strings.TrimSpace(run.Title), AuthorApprovedNote) {
			return VerdictAuthorApproved
		}
		return VerdictApproved
	}
	if humanGate {
		return VerdictWaitingHumanGate
	}
	if run.Title == noReportTitle {
		return VerdictNoReport
	}
	if strings.Contains(strings.ToLower(run.Title), "waiting for") && strings.Contains(strings.ToLower(run.Title), "check") ||
		strings.Contains(run.Summary, v1RetryMarker) {
		return VerdictWaitingCI
	}
	return VerdictChangesRequested
}
