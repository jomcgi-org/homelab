// invariant: FACT-9
// invariant: FACT-10
package review

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	// CodeReviewModel is the Claude model that reviews each PR but those of
	// Renovate. v2.review.model names the model for Renovate PRs.
	CodeReviewModel = "claude-opus-5-6"

	// The Systrap template and model for one-shot Codex reviews.
	CodexFallbackTemplate = "reviewer-v2-systrap-r4"
	CodexFallbackModel    = "gpt-6.3-astra"

	// codexFallbackMaxUsedPercent leaves the rest of the Codex window to the
	// coders.
	codexFallbackMaxUsedPercent = 90

	cliClaude, cliCodex = "claude", "codex"
)

// CodexQuota says if a Codex turn can start while the window is used up to
// maxUsedPercent, and why not.
type CodexQuota interface {
	AllowCodex(ctx context.Context, maxUsedPercent int) (bool, string)
}

// CodexFallback is the reviewer that takes the place of a Claude reviewer
// without quota (HOME-2786).
type CodexFallback struct {
	Template string
	Model    string
	Quota    CodexQuota
}

// reviewer is what runs the turn of a review.
type reviewer struct {
	template, model, cli string
}

func isCodex(cli string) bool { return strings.EqualFold(strings.TrimSpace(cli), cliCodex) }

// isRenovate says if a Renovate App wrote the PR. GitHub gives an App as
// name[bot], and gh as app/name. No person can have either name.
func isRenovate(author string) bool {
	login := strings.ToLower(strings.TrimSpace(author))
	name, bot := strings.CutSuffix(login, "[bot]")
	if !bot {
		name, bot = strings.CutPrefix(login, "app/")
	}
	return bot && (name == "renovate" || name == "jomcgi-factory-renovate")
}

// configuredReviewer is the reviewer of a PR of author while there is quota. What
// the run names itself wins over the tiers.
func (a *ReviewApplyActivities) configuredReviewer(in PrepareReviewInput, author string) reviewer {
	r := reviewer{
		template: firstNonEmpty(in.ReviewerTemplate, a.ReviewerTemplate),
		model:    firstNonEmpty(in.ReviewerModel, a.ReviewerModel),
		cli:      firstNonEmpty(in.ReviewerCLI, a.ReviewerCLI),
	}
	if in.ReviewerModel == "" && a.CodeReviewerModel != "" && strings.EqualFold(r.cli, cliClaude) && !isRenovate(author) {
		r.model = a.CodeReviewerModel
	}
	return r
}

// fallbackReviewer is the Codex reviewer that can replace primary. ok is false
// when the run names its own reviewer, or when a file of the PR could give Codex
// instructions or settings. Such a PR waits for Claude.
func (a *ReviewApplyActivities) fallbackReviewer(in PrepareReviewInput, primary reviewer, files []PullRequestFile) (r reviewer, ok bool) {
	if a.CodexFallback == nil || a.CodexFallback.Quota == nil || !strings.EqualFold(primary.cli, cliClaude) ||
		in.ReviewerTemplate != "" || in.ReviewerModel != "" || in.ReviewerCLI != "" ||
		slices.ContainsFunc(files, controlsAgent) {
		return reviewer{}, false
	}
	return reviewer{template: a.CodexFallback.Template, model: a.CodexFallback.Model, cli: cliCodex}, true
}

// agentControlNames are the files and directories from which an agent CLI can
// load instructions, settings, hooks, MCP servers or skills.
var agentControlNames = []string{
	"agents.md", "agents.override.md", "claude.md", "claude.local.md",
	".mcp.json", ".codex", ".agents", ".claude",
}

// controlsAgent says if a file has an agentControlNames in its path, also at the
// path that it had before.
func controlsAgent(f PullRequestFile) bool {
	for _, name := range []string{f.Path, f.PreviousPath} {
		for part := range strings.SplitSeq(path.Clean(strings.ToLower(name)), "/") {
			if slices.Contains(agentControlNames, part) {
				return true
			}
		}
	}
	return false
}

// codexTakesOver says if the Codex reviewer gets the turn and not the Claude
// reviewer, whose quota is back at shedUntil. A finished turn that the run still
// has to publish keeps its reviewer.
func (a *ReviewApplyActivities) codexTakesOver(ctx context.Context, turnBasis, claudeBasis, codexBasis string, shedUntil time.Time) bool {
	switch turnBasis {
	case "":
	case claudeBasis:
		return false
	case codexBasis:
		return true
	}
	if shedUntil.IsZero() {
		return false
	}
	ok, _ := a.CodexFallback.Quota.AllowCodex(ctx, codexFallbackMaxUsedPercent)
	return ok
}

const (
	transcriptBlob = "transcript.jsonl.gz"

	// The limits of a transcript. What is above them opens no file.
	maxTranscriptBytes     = 256 << 20
	maxTranscriptLineBytes = 16 << 20
)

// codexCoverage adds the files that a Codex reviewer opened to its coverage.
// turn-agent counts the Read calls of Claude Code, and Codex has no such tool: it
// opens a file with a command. transcript is the blob whose hash the manifest
// has. This adds files only, so a degraded turn stays degraded.
func codexCoverage(cov CoverageReport, transcript []byte) CoverageReport {
	inspected := slices.Clone(cov.InspectedFiles)
	for _, f := range codexOpened(transcript) {
		if !slices.Contains(inspected, f) {
			inspected = append(inspected, f)
		}
	}
	if len(inspected) == len(cov.InspectedFiles) {
		return cov
	}
	slices.Sort(inspected)
	cov.InspectedFiles = inspected
	cov.SkippedFiles = slices.DeleteFunc(slices.Clone(cov.SkippedFiles), func(f string) bool {
		return slices.Contains(inspected, cleanRepoPath(f))
	})
	switch cov.Status {
	case "blind", "partial":
		cov.Status = "partial"
		if len(cov.SkippedFiles) == 0 && len(cov.DegradedReasons) == 0 {
			cov.Status = "complete"
		}
	}
	return cov
}

// codexOpened lists the files of /workspace that the commands of a transcript
// printed. A line that is no event, and all after a damaged part, opens nothing.
func codexOpened(transcript []byte) []string {
	gz, err := gzip.NewReader(bytes.NewReader(transcript))
	if err != nil {
		return nil
	}
	defer gz.Close()
	lines := bufio.NewScanner(io.LimitReader(gz, maxTranscriptBytes))
	lines.Buffer(nil, maxTranscriptLineBytes)
	var opened []string
	for lines.Scan() {
		var event struct {
			Type string `json:"type"`
			Item struct {
				Type     string `json:"type"`
				Command  string `json:"command"`
				Status   string `json:"status"`
				ExitCode *int   `json:"exit_code"`
			} `json:"item"`
		}
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			continue
		}
		if item := event.Item; event.Type == "item.completed" && item.Type == "command_execution" &&
			item.Status == "completed" && item.ExitCode != nil && *item.ExitCode == 0 {
			opened = append(opened, openedBy(item.Command)...)
		}
	}
	slices.Sort(opened)
	return slices.Compact(opened)
}

var (
	shellRE    = regexp.MustCompile(`^(?:/usr)?(?:/bin/)?(?:ba|z)?sh$`)
	shortFlag  = regexp.MustCompile(`^-[A-Za-z]+$`)
	sedRangeRE = regexp.MustCompile(`^([0-9]+),(?:[0-9]+|\$)p$`)
)

// openedBy lists the files of /workspace that a command with the exit code 0
// printed. It knows only `cat`, `nl` and `sed -n 'A,Bp'` with absolute paths,
// joined by `&&`: then the exit code speaks for each file. Any other command
// opens nothing, because its exit code can hide a file that it did not read.
func openedBy(command string) []string {
	outer, ok := shellWords(command)
	if !ok || len(outer) != 1 || len(outer[0]) != 3 || !shellRE.MatchString(outer[0][0]) ||
		outer[0][1] != "-lc" && outer[0][1] != "-c" {
		return nil
	}
	commands, ok := shellWords(strings.TrimSpace(outer[0][2]))
	if !ok {
		return nil
	}
	var opened []string
	for _, words := range commands {
		files, ok := printedFiles(words)
		if !ok {
			return nil
		}
		opened = append(opened, files...)
	}
	return opened
}

// printedFiles lists the files that one command prints. ok is false for a command
// that it does not know. A part of a file counts when it has the first line.
func printedFiles(words []string) (files []string, ok bool) {
	if len(words) < 2 {
		return nil, false
	}
	name, args, counts := words[0], words[1:], true
	switch name {
	case "cat", "nl":
		for len(args) > 0 && shortFlag.MatchString(args[0]) {
			args = args[1:]
		}
	case "sed":
		if len(args) < 2 || args[0] != "-n" {
			return nil, false
		}
		lines := sedRangeRE.FindStringSubmatch(args[1])
		if lines == nil {
			return nil, false
		}
		counts, args = lines[1] == "1", args[2:]
	default:
		return nil, false
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil, false
	}
	if name == "sed" && len(args) != 1 {
		// sed applies one line range across all input files as a single stream,
		// so later files may never be printed.
		return nil, false
	}
	for _, arg := range args {
		file, in := strings.CutPrefix(arg, "/workspace/")
		if !in || file == "" || path.Clean(arg) != arg {
			return nil, false
		}
		if counts {
			files = append(files, file)
		}
	}
	return files, true
}

// shellWords splits a command line into the words of its commands, which `&&`
// joins. ok is false for each thing that a shell expands, redirects or runs in
// another way.
func shellWords(line string) (commands [][]string, ok bool) {
	var words []string
	var word strings.Builder
	inWord := false
	end := func() {
		if inWord {
			words = append(words, word.String())
			word.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case ' ', '\t':
			end()
		case '\'':
			n := strings.IndexByte(line[i+1:], '\'')
			if n < 0 {
				return nil, false
			}
			word.WriteString(line[i+1 : i+1+n])
			inWord, i = true, i+1+n
		case '"':
			inWord = true
			for i++; i < len(line) && line[i] != '"'; i++ {
				switch {
				case line[i] == '$' || line[i] == '`':
					return nil, false
				case line[i] == '\\' && i+1 < len(line) && strings.IndexByte("$`\"\\", line[i+1]) >= 0:
					i++
				}
				word.WriteByte(line[i])
			}
			if i == len(line) {
				return nil, false
			}
		case '&':
			if !strings.HasPrefix(line[i:], "&&") {
				return nil, false
			}
			end()
			if len(words) == 0 {
				return nil, false
			}
			commands, words, i = append(commands, words), nil, i+1
		case ';', '|', '<', '>', '(', ')', '$', '`', '\\', '*', '?', '[', ']', '{', '}', '~', '#', '!', '\n', '\r':
			return nil, false
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	end()
	if len(words) == 0 {
		return nil, false
	}
	return append(commands, words), true
}
