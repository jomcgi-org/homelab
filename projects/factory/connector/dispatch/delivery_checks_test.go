package dispatch

import (
	"testing"

	"github.com/jomcgi/homelab/projects/factory/connector/github"
)

func TestRequiredCIFailingSameHeadReruns(t *testing.T) {
	policy := ReviewPolicy{RequiredChecks: []Check{{Name: "build", AppID: 42}, {Name: "tests", StatusCreator: "ci"}}}
	failed := github.CheckRun{ID: 1, Name: "build", AppID: 42, HeadSHA: "abc", Status: "completed", Conclusion: "failure"}
	retry := failed
	retry.ID, retry.Conclusion = 2, "success"
	checks := []github.CheckRun{retry, failed}
	status := github.Status{Context: "tests", Creator: "ci", SHA: "abc", State: "error"}
	if !requiredCIFailing(&policy, "abc", checks, []github.Status{status}) {
		t.Fatal("successful build hid failing tests")
	}
	success := status
	success.State = "success"
	statuses := []github.Status{success, status}
	if !requiredCIFailing(&policy, "abc", []github.CheckRun{failed}, statuses) {
		t.Fatal("successful tests hid failing build")
	}
	if requiredCIFailing(&policy, "abc", checks, statuses) {
		t.Fatal("successful retries retained old failures")
	}
}
