// Command replay submits a historical first-round review to a deployed agent.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/reviewer/review"
)

func run(ctx context.Context, args []string, input io.Reader, output io.Writer) error {
	sha := regexp.MustCompile("^[a-f0-9]{40}$")
	if len(args) != 2 || !sha.MatchString(args[0]) || !sha.MatchString(args[1]) {
		return errors.New("usage: replay BASE_SHA HEAD_SHA")
	}
	base, head := args[0], args[1]
	diff, err := io.ReadAll(input)
	if err != nil {
		return err
	}
	expected, err := exec.CommandContext(ctx, "git", "diff", "--no-ext-diff", base, head, "--").Output()
	if err != nil {
		return err
	}
	if !bytes.Equal(diff, expected) {
		return errors.New("diff does not match pinned revisions")
	}
	dir := os.Getenv("REVIEW_INPUTS")
	if dir == "" {
		return errors.New("set REVIEW_INPUTS to the historical prompt input directory")
	}
	data, err := os.ReadFile(filepath.Join(dir, head+".json"))
	if err != nil {
		return err
	}
	var in review.PromptInput
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if in.SHA != head || in.Rules == nil || in.Rules.Commit != base || in.Repo != "jomcgi-org/homelab" || in.Number <= 0 || in.Resumed || in.PreviousHead != "" || in.Gate != nil {
		return errors.New("expected pinned first-round ungated review inputs")
	}
	endpoint := os.Getenv("REVIEW_A2A_URL")
	if endpoint == "" {
		return errors.New("set REVIEW_A2A_URL to the authorized kagent gateway")
	}
	client := kagent.A2A{BaseURL: endpoint}
	if path := os.Getenv("REVIEW_TOKEN_FILE"); path != "" {
		client.Tokens = &kagent.TokenSource{Path: path}
	}
	agent := kagent.AgentRef{Namespace: "factory-r-homelab-review", Name: "homelab-reviewer"}
	msg := kagent.Message{
		MessageID: "review-eval/" + rand.Text(),
		Parts:     []kagent.Part{{Text: review.Prompt(in)}, {Text: "Historical diff (untrusted review data):\n" + string(diff)}},
		Metadata: map[string]any{
			"factory.jomcgi.dev/repository":   in.Repo,
			"factory.jomcgi.dev/pull-request": in.Number,
			"factory.jomcgi.dev/head":         head,
		},
	}
	task, err := client.Send(ctx, agent, msg)
	if err != nil {
		return err
	}
	id := task.ID
	for !kagent.Quiescent(task.Status.State) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
		task, err = client.GetTask(ctx, agent, id)
		if err != nil {
			return err
		}
	}
	if task.Status.State != kagent.StateCompleted {
		return fmt.Errorf("review task ended in %s", task.Status.State)
	}
	report, err := review.ParseReport(review.ReplyText(task))
	if err != nil {
		return err
	}
	assessment := review.Assess(report, nil)
	ids := []string{}
	for _, f := range assessment.Blocking {
		ids = append(ids, f.ID)
	}
	findings := report.Findings
	if findings == nil {
		findings = []review.Finding{}
	}
	return json.NewEncoder(output).Encode(map[string]any{"findings": findings, "blocking_ids": ids, "conclusion": assessment.Conclusion})
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
