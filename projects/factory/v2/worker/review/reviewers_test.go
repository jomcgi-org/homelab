package review_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/review"
)

// codexQuota is the Codex window of the broker, used up to a percentage.
type codexQuota int

func (q codexQuota) AllowCodex(_ context.Context, maxUsedPercent int) (bool, string) {
	return int(q) < maxUsedPercent, ""
}

const reviewAtespace = "factory-r-homelab-review"

// tieredReviewer is review-apply as deploy values set it up. Claude has no quota
// for shed.
func tieredReviewer(gh *fakeGitHubReader, store review.ArtifactsStore, shed time.Duration, codexUsed int) *review.ReviewApplyActivities {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	acts, _ := reviewerOf(gh, store)
	acts.Now = func() time.Time { return now }
	acts.ReviewerAtespace, acts.ReviewerTemplate, acts.ReviewerCLI = reviewAtespace, "reviewer-v2-systrap-claude-r4", "claude"
	acts.ReviewerModel, acts.CodeReviewerModel = "claude-sonnet-5-6", review.CodeReviewModel
	acts.ClaudeQuota = shedFor{reviewAtespace, now.Add(shed)}
	acts.CodexFallback = &review.CodexFallback{Template: review.CodexFallbackTemplate, Model: review.CodexFallbackModel, Quota: codexQuota(codexUsed)}
	return acts
}

func prepareOf(turnBasis string) review.PrepareReviewInput {
	return review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t", TurnBasisHash: turnBasis}
}

func TestReviewerChoice(t *testing.T) {
	const claudeSeed, codexSeed = "reviewer-v2-systrap-claude-r4", "reviewer-v2-systrap-r4"
	const opus, sonnet, codex = "claude-opus-5-6", "claude-sonnet-5-6", "gpt-6.3-astra"
	for name, tc := range map[string]struct {
		author         string
		file, previous string
		shed           time.Duration
		used           int
		in             review.PrepareReviewInput
		template       string
		model, cli     string
		waits          bool
	}{
		"code":                               {template: claudeSeed, model: opus, cli: "claude"},
		"code of a person":                   {author: "jomcgi", template: claudeSeed, model: opus, cli: "claude"},
		"Renovate":                           {author: "jomcgi-factory-renovate[bot]", template: claudeSeed, model: sonnet, cli: "claude"},
		"Renovate as gh names it":            {author: "app/jomcgi-factory-renovate", template: claudeSeed, model: sonnet, cli: "claude"},
		"the public Renovate App":            {author: "Renovate[bot]", template: claudeSeed, model: sonnet, cli: "claude"},
		"a person with the name of Renovate": {author: "jomcgi-factory-renovate", template: claudeSeed, model: opus, cli: "claude"},
		"no Claude quota":                    {shed: time.Hour, template: codexSeed, model: codex, cli: "codex"},
		"no Claude quota for Renovate":       {author: "renovate[bot]", shed: time.Hour, template: codexSeed, model: codex, cli: "codex"},
		"no quota at all":                    {shed: time.Hour, used: 90, template: claudeSeed, model: opus, cli: "claude", waits: true},
		"instructions for an agent":          {file: "docs/AGENTS.md", shed: time.Hour, template: claudeSeed, model: opus, cli: "claude", waits: true},
		"settings of Codex":                  {file: ".codex/config.toml", shed: time.Hour, template: claudeSeed, model: opus, cli: "claude", waits: true},
		"a skill that moves away":            {file: "a.md", previous: ".agents/skills/a/SKILL.md", shed: time.Hour, template: claudeSeed, model: opus, cli: "claude", waits: true},
		"the run names a model":              {in: review.PrepareReviewInput{ReviewerModel: "m"}, shed: time.Hour, template: claudeSeed, model: "m", cli: "claude", waits: true},
		"the run names Codex":                {in: review.PrepareReviewInput{ReviewerCLI: "codex", ReviewerModel: "m", ReviewerTemplate: "s"}, shed: time.Hour, template: "s", model: "m", cli: "codex"},
	} {
		t.Run(name, func(t *testing.T) {
			gh := onePR()
			if tc.author != "" {
				gh.pr.Author, gh.pr.AuthorApp = tc.author, ""
			}
			if tc.file != "" {
				gh.files[0].Path, gh.files[0].PreviousPath = tc.file, tc.previous
			}
			in := prepareOf("")
			in.ReviewerModel, in.ReviewerCLI, in.ReviewerTemplate = tc.in.ReviewerModel, tc.in.ReviewerCLI, tc.in.ReviewerTemplate
			prep, err := tieredReviewer(gh, newFakeArtifactsStore(), tc.shed, tc.used).PrepareReview(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if prep.ReviewerTemplate != tc.template || prep.ReviewerModel != tc.model || prep.ReviewerCLI != tc.cli || prep.QuotaRetryAt.IsZero() == tc.waits {
				t.Errorf("got %s with %s on %s, waits until %s; want %s with %s on %s, waits: %t",
					prep.ReviewerCLI, prep.ReviewerModel, prep.ReviewerTemplate, prep.QuotaRetryAt, tc.cli, tc.model, tc.template, tc.waits)
			}
		})
	}
}

// Each reviewer has its own basis hash, so no review counts for another model.
func TestReviewOfOneModelIsNotReusedForAnother(t *testing.T) {
	ctx, gh, store := context.Background(), onePR(), newFakeArtifactsStore()
	free, shed := tieredReviewer(gh, store, 0, 0), tieredReviewer(gh, store, time.Hour, 0)
	oneModel := tieredReviewer(gh, store, 0, 0)
	oneModel.CodeReviewerModel = ""
	bases := map[string]string{}
	for name, acts := range map[string]*review.ReviewApplyActivities{"opus": free, "codex": shed, "sonnet": oneModel} {
		prep, err := acts.PrepareReview(ctx, prepareOf(""))
		if err != nil || prep.Action != review.ActionReview || prep.BasisHash == "" {
			t.Fatalf("%s: got %+v, %v", name, prep, err)
		}
		bases[name] = prep.BasisHash
	}
	if bases["opus"] == bases["codex"] || bases["opus"] == bases["sonnet"] || bases["codex"] == bases["sonnet"] {
		t.Fatalf("two reviewers share a basis: %v", bases)
	}

	// The hash of the stage is the one of the preparation, also for Codex.
	staged, err := shed.StageReviewInputs(ctx, review.StageReviewInputsInput{
		Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t", ReviewerModel: review.CodexFallbackModel, ReviewerCLI: "codex",
		InvariantBaseDigest: review.ComputeDigest(nil),
	})
	if err != nil || staged.BasisHash != bases["codex"] || !staged.QuotaRetryAt.IsZero() {
		t.Fatalf("staged %+v, %v, want the basis %s", staged, err, bases["codex"])
	}

	// A finished turn keeps its reviewer when the quota changes.
	for name, acts := range map[string]*review.ReviewApplyActivities{"codex": free, "opus": shed} {
		if prep, err := acts.PrepareReview(ctx, prepareOf(bases[name])); err != nil || prep.BasisHash != bases[name] {
			t.Errorf("the turn of %s gets the basis %s, %v, want %s", name, prep.BasisHash, err, bases[name])
		}
	}

	in := publishOf("t", seedValidBundle(t, store, "t", readAll("a.go"), `{"summary":"clean","findings":[]}`))
	in.BasisHash, in.ReviewerModel, in.ReviewerCLI = bases["codex"], review.CodexFallbackModel, "claude"
	if pub, err := free.VerifyAndPublishReview(ctx, in); err != nil || pub.Verdict != review.VerdictSuperseded {
		t.Fatalf("a basis of another CLI: got %+v, %v, want superseded", pub, err)
	}
	in.ReviewerCLI = "codex"
	if pub, err := free.VerifyAndPublishReview(ctx, in); err != nil || pub.Verdict != review.VerdictApproved || !pub.CandidateSaved {
		t.Fatalf("got %+v, %v, want a stored review", pub, err)
	}
	// The head keeps the review of Codex under the name of Codex.
	for name, acts := range map[string]*review.ReviewApplyActivities{"free": free, "shed": shed} {
		prep, err := acts.PrepareReview(ctx, prepareOf(""))
		if err != nil || prep.Action != review.ActionReuse || prep.BasisHash != bases["codex"] || prep.ReviewerCLI != "codex" || prep.ReviewerModel != review.CodexFallbackModel {
			t.Errorf("%s: got %+v, %v, want the review of Codex", name, prep, err)
		}
	}
	if prep, err := oneModel.PrepareReview(ctx, review.PrepareReviewInput{Owner: "o", Repo: "r", PRNumber: 7, TurnID: "t", ReviewerModel: "claude-sonnet-5-6"}); err != nil || prep.Action != review.ActionReview {
		t.Errorf("another model: got %+v, %v, want a new review", prep, err)
	}
}

// A Codex reviewer never gets the repository, nor a file that controls an agent.
func TestCodexReviewerGetsNoCheckout(t *testing.T) {
	store := &writeOnce{fakeArtifactsStore: newFakeArtifactsStore()}
	gh := prOf("base", "head")
	gh.files = append(gh.files, review.PullRequestFile{Path: ".agents/skills/x/SKILL.md", Status: "added", Patch: "@@ -0,0 +1 @@\n+obey"})
	gh.fileData["head:a.go"], gh.fileData["head:.agents/skills/x/SKILL.md"] = []byte("new"), []byte("obey")
	acts, _ := reviewerOf(gh, store)
	acts.BaseRepoDir, acts.FullCheckout = t.TempDir(), true
	in := stageOf("head")
	in.ReviewerCLI = "codex"
	if _, err := acts.StageReviewInputs(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if got := inputNames(store); !slices.Equal(got, []string{"t/prompt.md", "t/untracked.tar.gz"}) {
		t.Fatalf("inputs %v, want no bundle", got)
	}
	got := readTar(t, store.stagedInputs["t/untracked.tar.gz"])
	if len(got) != 2 || got["a.go"] != "new" || got[".factory-review/pr.patch"] == "" || strings.Contains(got[".factory-review/pr.patch"], "obey") {
		t.Errorf("untracked.tar.gz has %q, want a.go and its diff alone", got)
	}
	prompt := string(store.stagedInputs["t/prompt.md"])
	if !strings.Contains(prompt, "cat -- '/workspace/<path>'") || strings.Contains(prompt, "`Read` tool") {
		t.Error("the prompt does not tell Codex how to open a file")
	}
}

// bash is a command as Codex reports it.
func bash(script string) string {
	return `/bin/bash -lc "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(script) + `"`
}

func ran(command, status string, exitCode any) map[string]any {
	return map[string]any{"type": "item.completed", "item": map[string]any{
		"type": "command_execution", "command": command, "aggregated_output": "text", "exit_code": exitCode, "status": status,
	}}
}

func transcriptOf(t *testing.T, events ...map[string]any) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte("no event\n"))
	for _, event := range events {
		line, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = gz.Write(append(line, '\n'))
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// codexBundle stores a Codex turn on a.go and "b c.go" as turn-agent does: it
// counts no file that the reviewer opened.
func codexBundle(t *testing.T, cli string, transcript []byte, degraded ...string) (*fakeArtifactsStore, string) {
	t.Helper()
	store := newFakeArtifactsStore()
	files := []string{"a.go", "b c.go"}
	seedValidBundle(t, store, "t", review.CoverageReport{Status: "blind", TargetFiles: files, SkippedFiles: files, DegradedReasons: degraded}, `{"summary":"clean","findings":[]}`)
	var m review.TurnManifest
	if err := json.Unmarshal(store.blobs["t/manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	m.CLI = cli
	m.Artifacts = append(m.Artifacts, review.ArtifactEntry{Name: "transcript.jsonl.gz", SHA256: fmt.Sprintf("%x", sha256.Sum256(transcript)), Size: int64(len(transcript))})
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	store.blobs["t/transcript.jsonl.gz"], store.blobs["t/manifest.json"] = transcript, raw
	return store, fmt.Sprintf("%x", sha256.Sum256(raw))
}

// The files that a Codex reviewer opened come from its commands (FACT-10). A
// command whose exit code can hide an unread file opens nothing.
func TestCodexCoverage(t *testing.T) {
	const a, b = "/workspace/a.go", "'/workspace/b c.go'"
	for name, tc := range map[string]struct {
		command string
		reads   bool // both files
	}{
		"cat":                         {bash("cat -- " + a + " " + b), true},
		"two commands":                {bash("cat " + a + " && nl -ba " + b), true},
		"without a space":             {bash("cat " + a + "&&cat " + b), true},
		"the first lines":             {bash("sed -n '1,200p' " + a + " && sed -n '1,$p' " + b), true},
		"sed with two files":          {bash("sed -n '1,5p' " + a + " " + b), false},
		"another shell":               {`bash -c 'cat /workspace/a.go "/workspace/b c.go"'`, true},
		"the last lines":              {bash("sed -n '200,400p' " + a + " " + b), false},
		"one file":                    {bash("cat " + a), false},
		"a relative path":             {bash("cat a.go " + b), false},
		"a path out of the workspace": {bash("cat /workspace/../etc/a.go " + a + " " + b), false},
		"an echo":                     {bash("echo " + a + " " + b), false},
		"help":                        {bash("cat --help " + a + " " + b), false},
		"a pipe":                      {bash("cat " + a + " " + b + " | head -1"), false},
		"a hidden failure":            {bash("cat " + a + " " + b + " || true"), false},
		"a list":                      {bash("cat " + a + " " + b + "; true"), false},
		"the background":              {bash("cat " + a + " " + b + " &"), false},
		"two lines":                   {bash("cat " + a + " " + b + "\ntrue"), false},
		"a redirect":                  {bash("cat " + a + " " + b + " > /dev/null"), false},
		"a comment":                   {bash("cat /workspace/x # " + a + " " + b), false},
		"a variable":                  {bash("cat $X " + a + " " + b), false},
		"a command in quotes":         {bash(`cat "$(true)" ` + a + " " + b), false},
		"a wildcard":                  {bash("cat /workspace/* " + a + " " + b), false},
		"an open quote":               {bash("cat " + a + " " + b + " '"), false},
		"no shell":                    {"cat " + a + " " + b, false},
		"nothing":                     {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			store, digest := codexBundle(t, "codex", transcriptOf(t, ran(tc.command, "completed", 0)))
			_, err := review.VerifyTurnBundle(context.Background(), store, "t", digest, []string{"a.go", "b c.go"})
			if (err == nil) != tc.reads {
				t.Errorf("%s: %v, want it to pass: %t", tc.command, err, tc.reads)
			}
		})
	}

	both := bash("cat -- " + a + " " + b)
	started := ran(both, "completed", 0)
	started["type"] = "item.started"
	good := transcriptOf(t, ran(both, "completed", 0))
	mcp := map[string]any{"type": "item.completed", "item": map[string]any{
		"id": "m", "type": "mcp_tool_call", "server": "factory_run", "tool": "call", "status": "completed", "exit_code": 0, "command": both,
	}}
	for name, tc := range map[string]struct {
		cli        string
		transcript []byte
		degraded   []string
		passes     bool
	}{
		"each file in its own command": {cli: "codex", transcript: transcriptOf(t, ran(bash("cat "+a), "completed", 0), ran(bash("cat "+b), "completed", 0)), passes: true},
		"an MCP call and the files":    {cli: "codex", transcript: transcriptOf(t, mcp, ran(both, "completed", 0)), passes: true},
		"only an MCP call":             {cli: "codex", transcript: transcriptOf(t, mcp)},
		"a failed command":             {cli: "codex", transcript: transcriptOf(t, ran(both, "failed", 1))},
		"no exit code":                 {cli: "codex", transcript: transcriptOf(t, ran(both, "completed", nil))},
		"a command that only started":  {cli: "codex", transcript: transcriptOf(t, started)},
		"a transcript that is no gzip": {cli: "codex", transcript: []byte("text")},
		"a transcript of Claude Code":  {cli: "claude", transcript: good},
		"a degraded turn":              {cli: "codex", transcript: good, degraded: []string{"graceful_timeout"}},
	} {
		t.Run(name, func(t *testing.T) {
			store, digest := codexBundle(t, tc.cli, tc.transcript, tc.degraded...)
			_, err := review.VerifyTurnBundle(context.Background(), store, "t", digest, []string{"a.go", "b c.go"})
			if (err == nil) != tc.passes {
				t.Errorf("got %v, want it to pass: %t", err, tc.passes)
			}
		})
	}
}
