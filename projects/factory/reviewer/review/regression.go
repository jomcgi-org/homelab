package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

const regressionCheck = "pr-checks/regression"

type regressionReceipt struct {
	Base, Head, Path, Name, BaseResult, HeadResult string
	Line                                           int
}

var testIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var jsTestPath = regexp.MustCompile(`\.(test|spec)\.[jt]sx?$`)

func (e *Engine) regressionEvidence(ctx context.Context, b *Binding, pr github.PullRequest, files []github.PullRequestFile) (*regressionReceipt, error) {
	for _, check := range b.RequiredChecks {
		if check.Name != regressionCheck {
			continue
		}
		if check.AppID <= 0 {
			return nil, errors.New("comparison publisher requires an App ID")
		}
		runs, err := e.gh.ListCheckRuns(ctx, b.repo(), pr.HeadSHA, github.CheckRunFilter{Name: regressionCheck, AppID: check.AppID})
		if err != nil {
			return nil, err
		}
		if len(runs) != 1 {
			return nil, errors.New("expected one current comparison")
		}
		r := runs[0]
		if r.AppID != check.AppID || r.Name != regressionCheck || r.HeadSHA != pr.HeadSHA || r.Status != "completed" || r.Conclusion != "success" {
			return nil, errors.New("comparison publisher or check mismatch")
		}
		var receipt regressionReceipt
		if err := json.Unmarshal([]byte(r.Summary), &receipt); err != nil {
			return nil, err
		}
		base, err := e.gh.MergeBase(ctx, b.repo(), pr.BaseSHA, pr.HeadSHA)
		if err != nil {
			return nil, err
		}
		if base == "" || receipt.Base != base || receipt.Head != pr.HeadSHA {
			return nil, errors.New("comparison revisions differ")
		}
		if receipt.Name == "" && receipt.Path == "" && receipt.BaseResult == "" && receipt.HeadResult == "" {
			return &receipt, nil
		}
		validResults := []string{"pass", "fail", "reported-pass", "reported-fail", "unverified"}
		if !slices.Contains(validResults, receipt.BaseResult) || !slices.Contains(validResults, receipt.HeadResult) {
			return nil, errors.New("invalid regression test result")
		}
		if (!testIdentifier.MatchString(receipt.Name) && !(jsTestPath.MatchString(receipt.Path) && len(receipt.Name) > 0 && len(receipt.Name) <= 200 && !strings.ContainsAny(receipt.Name, "\r\n"))) || !slices.ContainsFunc(files, func(f github.PullRequestFile) bool { return f.Path == receipt.Path && f.Status != "removed" }) {
			return nil, errors.New("comparison does not name a changed test")
		}
		source, err := e.gh.FileContent(ctx, b.repo(), receipt.Path, pr.HeadSHA)
		if err != nil {
			return nil, err
		}
		lines := strings.Split(string(source), "\n")
		if receipt.Line < 1 || receipt.Line > len(lines) {
			return nil, errors.New("invalid test line")
		}
		line := lines[receipt.Line-1]
		jsMatch := jsTestPath.MatchString(receipt.Path) && slices.ContainsFunc([]string{"it", "test"}, func(call string) bool {
			for _, quote := range []string{"\"", "'"} {
				if strings.HasPrefix(strings.TrimSpace(line), call+"("+quote+receipt.Name+quote+",") {
					return true
				}
			}
			return false
		})
		if !jsMatch && !(strings.HasSuffix(receipt.Path, ".go") && strings.HasPrefix(line, "func "+receipt.Name+"(") || strings.HasSuffix(receipt.Path, ".py") && strings.HasPrefix(line, "def "+receipt.Name+"(")) {
			return nil, errors.New("comparison test definition differs")
		}
		// Older publishers called process-controlled results pass or fail.
		receipt.BaseResult = reportedResult(receipt.BaseResult)
		receipt.HeadResult = reportedResult(receipt.HeadResult)
		return &receipt, nil
	}
	return nil, nil
}

// The existing reuse basis includes the prompt revision. Bind it to the
// exact comparison before comparing the new and stored bases.
func (r *regressionReceipt) revision(revision string) string {
	if revision == "" || r == nil {
		return revision
	}
	if r.Name == "" {
		// Reuse already requires equal source trees and merge bases.
		return revision + "\nregression skipped"
	}
	encoded, _ := json.Marshal(r)
	return revision + "\n" + string(encoded)
}

func reportedResult(value string) string {
	if value == "pass" || value == "fail" {
		return "reported-" + value
	}
	return value
}

func (r *regressionReceipt) detail() string {
	if r == nil || r.Name == "" {
		return ""
	}
	return fmt.Sprintf("%s (%s): merge base %s %s, head %s %s. Test execution is unverified.", r.Name, r.Path, r.Base, r.BaseResult, r.Head, r.HeadResult)
}

// invariant: FACT-REVIEW-2
func (r *regressionReceipt) apply(report *Report) {
	if r == nil || r.Name == "" {
		return
	}
	id := r.Path + ":regression-proof"
	report.Findings = slices.DeleteFunc(report.Findings, func(f Finding) bool { return f.ID == id })
	if r.BaseResult == "reported-pass" && r.HeadResult == "reported-pass" {
		report.Findings = append(report.Findings, Finding{ID: id, Severity: SeverityLow, Path: r.Path, Title: r.Name + " reported a pass on both revisions", Detail: r.detail()})
	}
}
