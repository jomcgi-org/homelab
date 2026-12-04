// invariant: HOME-278-1

// Package config loads the reviewer's settings from one YAML file, strictly:
// an unknown field is an error.
package config

import (
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/provenance"
	"gopkg.in/yaml.v3"
)

// DefaultPath is where the file is read when FACTORY_REVIEWER_CONFIG is unset.
const DefaultPath = "/etc/factory-reviewer/config.yaml"

// DefaultCheckName is the check run the reviewer posts.
const DefaultCheckName = "factory review"

// Config is the reviewer's whole configuration.
type Config struct {
	// Semgrep enables evidence from the Semgrep GitHub App; nil is off.
	Semgrep *Semgrep `yaml:"semgrep"`
	// Arbiter asks an independent agent about a head that weakens a
	// reliability or protocol invariant, and records its answer (HOME-1445).
	// Observe mode: the answer changes no verdict. Nil or not enabled is off.
	Arbiter *Arbiter `yaml:"arbiter"`
	// ReviewBrokerURL serves GitHub tokens and comments. BrokerURL serves quota and run accounting.
	ReviewBrokerURL       string `yaml:"reviewBrokerURL"`
	ReviewBrokerTokenFile string `yaml:"reviewBrokerTokenFile"`
	BrokerURL             string `yaml:"brokerURL"`
	BrokerTokenFile       string `yaml:"brokerTokenFile"`
	// KagentURL is the kagent controller's A2A gateway, called with the
	// projected token (audience kagent-invocation) in KagentTokenFile.
	KagentURL       string `yaml:"kagentURL"`
	KagentTokenFile string `yaml:"kagentTokenFile"`
	GitHubURL       string `yaml:"githubURL"`
	ItsaplanURL     string `yaml:"itsaplanURL"`
	ItsaplanKeyFile string `yaml:"itsaplanKeyFile"`
	MetricsAddr     string `yaml:"metricsAddr"`
	GoalCheckMode   string `yaml:"goalCheckMode"`
	// GoalReasonsAddr serves the goal check's private reasons to the
	// connector (review.GoalReasonsPath); empty serves nothing. Only a
	// network policy that admits the connector alone may expose it.
	GoalReasonsAddr string `yaml:"goalReasonsAddr"`
	// CheckName is the check run posted on every head; AppID is the reviewer
	// GitHub App's ID, which only that App's check runs carry.
	CheckName string `yaml:"checkName"`
	AppID     int64  `yaml:"appId"`
	// CommentAuthor is the reviewer App's bot login (jomcgi-factory-review[bot]).
	// When set, the reviewer keeps one comment on each PR it reviews, posted
	// with the broker's comment token and edited only when this login wrote
	// it. Empty posts no comments.
	CommentAuthor string `yaml:"commentAuthor"`
	ModelChecks   bool   `yaml:"modelChecks"`
	// ReuseUnchangedTree keeps the earlier reviewed head's code review for a
	// head with the same git tree, merge base and review inputs, and sends
	// no review task for it.
	ReuseUnchangedTree bool `yaml:"reuseUnchangedTree"`
	// HoldRulings makes the goal check read the connector's Arbiter relax
	// rulings on the goal issue as trusted decisions for the criteria they
	// name (review/hold_ruling.go). The chart sets it with the connector's
	// holdArbiter.
	HoldRulings bool `yaml:"holdRulings"`
	// QuotaProvider names the broker quota endpoint ("codex" or "claude");
	// empty defaults to "codex".
	QuotaProvider string `yaml:"quotaProvider"`
	// PauseOnQuotaWarning pauses dispatch while the broker reports a
	// provider quota warning (e.g. Anthropic allowed_warning for shed atespaces).
	PauseOnQuotaWarning bool `yaml:"pauseOnQuotaWarning"`
	// Concurrency bounds the reviews in flight across all bindings.
	Concurrency int       `yaml:"concurrency"`
	Intervals   Intervals `yaml:"intervals"`
	// RuleIDs are the rule slugs findings are counted under; any other rule
	// counts as "other", which keeps the metric's labels bounded.
	RuleIDs  []string  `yaml:"ruleIds"`
	Bindings []Binding `yaml:"bindings"`
}

// Semgrep configures the scan check on each exact PR head.
type Semgrep struct {
	AppID     int64    `yaml:"appId"`
	CheckName string   `yaml:"checkName"`
	Wait      Duration `yaml:"wait"`
}

// Arbiter configures the arbiter session (reviewer/arbiter.md). VetoWindow,
// OverturnThreshold and OverturnWindow are the proposed defaults for Joe's
// veto (HOME-1445). The service validates and logs them; nothing enforces
// them in observe mode.
type Arbiter struct {
	Enabled bool `yaml:"enabled"`
	// KagentNamespace and KagentAgent name the arbiter's kagent Agent. It
	// is never a binding's review agent: the arbiter is an independent judge.
	KagentNamespace string `yaml:"kagentNamespace"`
	KagentAgent     string `yaml:"kagentAgent"`
	// Timeout bounds the wait for one answer. Past it the record is
	// "unavailable" and the review completes.
	Timeout Duration `yaml:"timeout"`
	// VetoWindow is how long Joe can veto an allowed weakening.
	VetoWindow Duration `yaml:"vetoWindow"`
	// The arbiter loses its authority after OverturnThreshold vetoes in its
	// last OverturnWindow decisions.
	OverturnThreshold int `yaml:"overturnThreshold"`
	OverturnWindow    int `yaml:"overturnWindow"`
	// The arbiter never decides on its own proposal. A PR is one when its
	// author is in ProposerLogins, its head branch starts with one of
	// ProposerBranchPrefixes, or the service resolves its issue's creator
	// to one of ProposerIssueAuthors (itsaplan usernames).
	ProposerLogins         []string `yaml:"proposerLogins"`
	ProposerBranchPrefixes []string `yaml:"proposerBranchPrefixes"`
	ProposerIssueAuthors   []string `yaml:"proposerIssueAuthors"`
}

// Arbiter defaults.
const (
	DefaultArbiterNamespace         = "factory-arbiter"
	DefaultArbiterAgent             = "arbiter"
	DefaultArbiterTimeout           = 15 * time.Minute
	DefaultArbiterVetoWindow        = 24 * time.Hour
	DefaultArbiterOverturnThreshold = 2
	DefaultArbiterOverturnWindow    = 10
)

// Intervals are the loop timings.
type Intervals struct {
	// Poll spaces the listings of each binding's open PRs.
	Poll Duration `yaml:"poll"`
	// TaskPoll spaces the reads of a running review task.
	TaskPoll Duration `yaml:"taskPoll"`
	// Reissue spaces resends of a review message kagent has not taken.
	Reissue Duration `yaml:"reissue"`
	// Timeout bounds one review attempt.
	Timeout Duration `yaml:"timeout"`
	// RetryBackoff spaces the attempts of one review after one ends without
	// a report (a failed, rejected or timed-out task, or an unusable reply).
	RetryBackoff Duration `yaml:"retryBackoff"`
}

// Binding is one repository whose PRs into BaseBranch are reviewed by the
// kagent Agent KagentNamespace/KagentAgent. Unset lists take the defaults
// below; an empty list stays empty.
type Binding struct {
	Name            string   `yaml:"name"`
	Owner           string   `yaml:"owner"`
	Repo            string   `yaml:"repo"`
	BaseBranch      string   `yaml:"baseBranch"`
	KagentNamespace string   `yaml:"kagentNamespace"`
	InterdiffAgent  string   `yaml:"interdiffAgent"`
	KagentAgent     string   `yaml:"kagentAgent"`
	RequiredChecks  []Check  `yaml:"requiredChecks"`
	SkipLabels      []string `yaml:"skipLabels"`
	// AuthorApproved passes a new head without a model review when the PR
	// meets the authorship waiver (author and every pusher in HumanApprovers,
	// no hold). Off unless set (Joe, 2026-11-24).
	AuthorApproved bool `yaml:"authorApproved"`
	// ReviewAuthors are the only PR authors the reviewer reviews. Another
	// author's PR gets no check and no model review, like a skip label. Empty
	// reviews every author (Joe, 2026-11-24: not random PRs, only named actors).
	ReviewAuthors []string `yaml:"reviewAuthors"`
	// ReviewAfterChecks holds a new model review until every required check
	// has passed on the head, so a head that fails CI costs no review tokens
	// (Joe, 2026-11-24). A head with a verdict or a running review is not held.
	ReviewAfterChecks bool `yaml:"reviewAfterChecks"`
	// EnqueueAuthors are the PR authors whose passing heads the reviewer
	// enqueues; other authors' PRs get the check only. The connector
	// enqueues the factory's own PRs, since it sees their stops.
	EnqueueAuthors []string `yaml:"enqueueAuthors"`
	// HumanGatePaths (globs, ** for any directories) require exact-head
	// approval, including the verified authorship waiver (#8049).
	// HumanGateLabels always require an APPROVED review from HumanApprovers.
	HumanGatePaths  []string `yaml:"humanGatePaths"`
	HumanGateLabels []string `yaml:"humanGateLabels"`
	HumanApprovers  []string `yaml:"humanApprovers"`
	// TrustedCommenters are the logins whose PR comments reach the agent.
	TrustedCommenters []string `yaml:"trustedCommenters"`
	// ItsaplanProject binds issue reads; BranchPrefix matches the connector.
	ItsaplanProject        string   `yaml:"itsaplanProject"`
	BranchPrefix           string   `yaml:"branchPrefix"`
	TrustedItsaplanAuthors []string `yaml:"trustedItsaplanAuthors"`
	// ContextDocs are read from the base branch into every prompt.
	ContextDocs []string `yaml:"contextDocs"`
	// A PR whose diff, without GeneratedPaths, exceeds MaxDiffLines changed
	// lines or MaxDiffFiles files fails with a request to split it.
	GeneratedPaths []string `yaml:"generatedPaths"`
	MaxDiffLines   int      `yaml:"maxDiffLines"`
	MaxDiffFiles   int      `yaml:"maxDiffFiles"`
	// DeferAtReviewCap defers a factory PR's medium findings once the
	// connector marks it at its review-round cap (HOME-756). The chart sets
	// it from the connector binding; it stays off until merge-time filing of
	// deferred findings is live.
	DeferAtReviewCap bool `yaml:"deferAtReviewCap"`

	Runtime *provenance.Runtime `yaml:"runtime"`
}

// Binding defaults.
var (
	DefaultEnqueueAuthors = []string{"jomcgi"}
	// DefaultHumanGatePaths are what could weaken the gate itself: the
	// rules, the reviewer's verdict, gate and rule-loading code, its config
	// defaults (these lists), the Apps' permission config and CODEOWNERS
	// (Joe, 2026-11-14: #7817 comment 6884458635), and the CI scripts that
	// choose what pr-checks runs. Busy files that only partly set the gate
	// (deploy values, chart templates, engine.go) get normal review: chart/gate
	// pins their rendered gate config, and verdict_boundary_test keeps passing
	// verdicts in gated files (Joe's decision HOME-1769). The agent reports the
	// rest of REVIEW.md "Joe decides" wherever else it is set.
	DefaultHumanGatePaths = []string{
		"REVIEW.md", "**/REVIEW.md", ".github/CODEOWNERS",
		"projects/factory/reviewer/config/**", "projects/factory/reviewer/review/report.go",
		"projects/factory/reviewer/review/gate.go", "projects/factory/reviewer/review/rules.go",
		"projects/factory/reviewer/review/issues.go",
		"projects/factory/broker/config/**",
		"projects/factory/reviewer/review/verdict.go",
		"projects/factory/reviewer/review/verdict_boundary_test.go",
		"projects/factory/chart/gate/**",
		".bazelrc", ".bazelignore", "bazel/tools/pytest/**",
		"projects/factory/reviewer/review/authorapproved.go",
		"projects/factory/reviewer/cmd/**",
		"buildbuddy.yaml",
		"bazel/tools/ci/local-affected-test.sh",
		"bazel/tools/ci/affected-targets.sh",
		"bazel/tools/ci/ratchets.sh",
		"AGENTS.md",
		"renovate.json",
		// The Arbiter's authority over coder holds: its contract and hard
		// limits, the connector's caller, and the goal check's trust in a
		// relax ruling (ARCHITECTURE.md "Arbiter first on coder holds").
		"projects/factory/connector/holdruling/**",
		"projects/factory/connector/dispatch/hold_arbiter.go",
		"projects/factory/reviewer/review/hold_ruling.go",
	}
	DefaultHumanGateLabels        = []string{"human", "needs-human"}
	DefaultMachineCommentMarkers  = []string{"<!-- helm-manifest-diff -->"}
	DefaultHumanApprovers         = []string{"jomcgi"}
	DefaultTrustedItsaplanAuthors = []string{"joe", "joesessions"}
	DefaultContextDocs            = []string{"AGENTS.md", "docs/agents/reference.md"}
	DefaultGeneratedPaths         = []string{
		"**/*.lock", "**/*.lock.json", "**/*-lock.json", "**/*-lock.yaml", "**/go.sum",
		"**/render.sha256", "**/BUILD", "**/BUILD.bazel", "**/charts/*.tgz",
	}
)

const (
	DefaultMaxDiffLines = 2500
	DefaultMaxDiffFiles = 150
)

// Check must succeed on a head before it is enqueued: a check run named
// Name from the GitHub App AppID, or a commit status with context Name set
// by the login StatusCreator.
type Check struct {
	Name          string `yaml:"name"`
	AppID         int64  `yaml:"appId"`
	StatusCreator string `yaml:"statusCreator"`
}

// Duration parses Go duration strings in YAML.
type Duration time.Duration

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Load reads the file FACTORY_REVIEWER_CONFIG names, or DefaultPath.
func Load(getenv func(string) string) (*Config, error) {
	path := getenv("FACTORY_REVIEWER_CONFIG")
	if path == "" {
		path = DefaultPath
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse decodes and validates a configuration file, applying defaults.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.BrokerURL = strings.TrimSuffix(c.BrokerURL, "/")
	c.KagentURL = strings.TrimSuffix(c.KagentURL, "/")
	c.GitHubURL = strings.TrimSuffix(c.GitHubURL, "/")
	c.ItsaplanURL = strings.TrimSuffix(c.ItsaplanURL, "/")
	if c.ItsaplanURL != "" && c.ItsaplanKeyFile == "" {
		c.ItsaplanKeyFile = "/var/run/secrets/itsaplan/apiKey"
	}
	for field, v := range map[string]string{"brokerURL": c.BrokerURL, "kagentURL": c.KagentURL} {
		if v == "" {
			return nil, fmt.Errorf("config: %s is required", field)
		}
	}
	if c.AppID <= 0 {
		return nil, fmt.Errorf("config: appId is required: only the reviewer App's check runs count")
	}
	if c.ReviewBrokerURL == "" {
		c.ReviewBrokerURL = "http://factory-review-broker.factory-review-broker.svc:8081"
	}
	if c.ReviewBrokerTokenFile == "" {
		c.ReviewBrokerTokenFile = "/var/run/secrets/factory-review-broker/token"
	}
	if c.BrokerTokenFile == "" {
		c.BrokerTokenFile = "/var/run/secrets/factory-broker/token"
	}
	if c.KagentTokenFile == "" {
		c.KagentTokenFile = "/var/run/secrets/kagent/token"
	}
	if c.GitHubURL == "" {
		c.GitHubURL = "https://api.github.com"
	}
	switch c.GoalCheckMode {
	case "", "off", "observe", "enforce":
	default:
		return nil, fmt.Errorf("config: invalid goalCheckMode %q", c.GoalCheckMode)
	}
	if c.MetricsAddr == "" {
		c.MetricsAddr = ":9090"
	}
	if c.CheckName == "" {
		c.CheckName = DefaultCheckName
	}
	if s := c.Semgrep; s != nil {
		if s.AppID <= 0 || strings.TrimSpace(s.CheckName) == "" {
			return nil, fmt.Errorf("config: semgrep needs appId and checkName")
		}
		if s.Wait < 0 {
			return nil, fmt.Errorf("config: semgrep.wait must be positive")
		}
		if s.Wait == 0 {
			s.Wait = Duration(10 * time.Minute)
		}
	}
	if a := c.Arbiter; a != nil {
		if a.KagentNamespace == "" {
			a.KagentNamespace = DefaultArbiterNamespace
		}
		if a.KagentAgent == "" {
			a.KagentAgent = DefaultArbiterAgent
		}
		for _, d := range []struct {
			v   *Duration
			def time.Duration
		}{{&a.Timeout, DefaultArbiterTimeout}, {&a.VetoWindow, DefaultArbiterVetoWindow}} {
			if *d.v == 0 {
				*d.v = Duration(d.def)
			}
			if *d.v < 0 {
				return nil, fmt.Errorf("config: arbiter durations must be positive")
			}
		}
		if a.OverturnThreshold == 0 {
			a.OverturnThreshold = DefaultArbiterOverturnThreshold
		}
		if a.OverturnWindow == 0 {
			a.OverturnWindow = DefaultArbiterOverturnWindow
		}
		if a.OverturnThreshold < 1 || a.OverturnWindow < a.OverturnThreshold {
			return nil, fmt.Errorf("config: arbiter.overturnThreshold must be from 1 to overturnWindow")
		}
		// With no proposer named, the service cannot tell the arbiter's own
		// proposal from another, so it must not ask the arbiter at all.
		if a.Enabled && len(a.ProposerLogins)+len(a.ProposerBranchPrefixes)+len(a.ProposerIssueAuthors) == 0 {
			return nil, fmt.Errorf("config: arbiter.enabled needs a proposer list (proposerLogins, proposerBranchPrefixes or proposerIssueAuthors)")
		}
		for _, list := range [][]string{a.ProposerLogins, a.ProposerBranchPrefixes, a.ProposerIssueAuthors} {
			for _, v := range list {
				if strings.TrimSpace(v) == "" {
					return nil, fmt.Errorf("config: arbiter proposer lists must not hold an empty value")
				}
			}
		}
	}
	c.CommentAuthor = strings.TrimSpace(c.CommentAuthor)
	if strings.ContainsAny(c.CommentAuthor, " \t\n/") {
		return nil, fmt.Errorf("config: commentAuthor %q is not a GitHub login", c.CommentAuthor)
	}
	switch c.QuotaProvider {
	case "":
		c.QuotaProvider = "codex"
	case "codex", "claude":
	default:
		return nil, fmt.Errorf("config: quotaProvider %q must be codex or claude", c.QuotaProvider)
	}
	if c.Concurrency == 0 {
		c.Concurrency = 2
	}
	if c.Concurrency < 0 {
		return nil, fmt.Errorf("config: concurrency must be positive")
	}
	iv := &c.Intervals
	for _, d := range []struct {
		v   *Duration
		def time.Duration
	}{
		{&iv.Poll, 30 * time.Second},
		{&iv.TaskPoll, 15 * time.Second},
		{&iv.Reissue, 15 * time.Second},
		{&iv.Timeout, 45 * time.Minute},
		{&iv.RetryBackoff, 5 * time.Minute},
	} {
		if *d.v == 0 {
			*d.v = Duration(d.def)
		}
		if *d.v < 0 {
			return nil, fmt.Errorf("config: intervals must be positive")
		}
	}
	if len(c.Bindings) == 0 {
		return nil, fmt.Errorf("config: no bindings")
	}
	names, repos := map[string]bool{}, map[string]bool{}
	for i := range c.Bindings {
		b := &c.Bindings[i]
		if err := b.Runtime.Validate(); err != nil {
			return nil, fmt.Errorf("binding %s: %w", b.Name, err)
		}
		if b.ItsaplanProject != "" && c.ItsaplanURL == "" {
			return nil, fmt.Errorf("config: binding %s: itsaplanProject needs itsaplanURL", b.Name)
		}
		if b.BranchPrefix == "" {
			b.BranchPrefix = "factory/"
		}
		if a := c.Arbiter; a != nil && a.KagentNamespace == b.KagentNamespace && a.KagentAgent == b.KagentAgent {
			return nil, fmt.Errorf("config: binding %s: the arbiter must not be the binding's review agent", b.Name)
		}
		for field, v := range map[string]string{
			"name": b.Name, "owner": b.Owner, "repo": b.Repo, "baseBranch": b.BaseBranch,
			"kagentNamespace": b.KagentNamespace, "kagentAgent": b.KagentAgent,
		} {
			if v == "" {
				return nil, fmt.Errorf("config: binding %d: %s is required", i, field)
			}
		}
		if names[b.Name] {
			return nil, fmt.Errorf("config: duplicate binding %q", b.Name)
		}
		names[b.Name] = true
		key := strings.ToLower(b.Owner + "/" + b.Repo + ":" + b.BaseBranch)
		if repos[key] {
			return nil, fmt.Errorf("config: binding %s: %s/%s %s is bound twice", b.Name, b.Owner, b.Repo, b.BaseBranch)
		}
		repos[key] = true
		for _, d := range []struct {
			v   *[]string
			def []string
		}{
			{&b.EnqueueAuthors, DefaultEnqueueAuthors},
			{&b.HumanGatePaths, DefaultHumanGatePaths},
			{&b.HumanGateLabels, DefaultHumanGateLabels},
			{&b.HumanApprovers, DefaultHumanApprovers},
			{&b.TrustedCommenters, DefaultHumanApprovers},
			{&b.TrustedItsaplanAuthors, DefaultTrustedItsaplanAuthors},
			{&b.ContextDocs, DefaultContextDocs},
			{&b.GeneratedPaths, DefaultGeneratedPaths},
		} {
			if *d.v == nil {
				*d.v = append([]string(nil), d.def...)
			}
		}
		for _, g := range append(append([]string(nil), b.HumanGatePaths...), b.GeneratedPaths...) {
			for _, seg := range strings.Split(g, "/") {
				if _, err := path.Match(seg, ""); err != nil || g == "" {
					return nil, fmt.Errorf("config: binding %s: bad path glob %q", b.Name, g)
				}
			}
		}
		if len(b.HumanGatePaths)+len(b.HumanGateLabels) > 0 && len(b.HumanApprovers) == 0 {
			return nil, fmt.Errorf("config: binding %s: a human gate needs humanApprovers", b.Name)
		}
		if b.MaxDiffLines == 0 {
			b.MaxDiffLines = DefaultMaxDiffLines
		}
		if b.MaxDiffFiles == 0 {
			b.MaxDiffFiles = DefaultMaxDiffFiles
		}
		if b.MaxDiffLines < 0 || b.MaxDiffFiles < 0 {
			return nil, fmt.Errorf("config: binding %s: diff budgets must be positive", b.Name)
		}
		for _, ch := range b.RequiredChecks {
			if ch.Name == "" || (ch.AppID == 0) == (ch.StatusCreator == "") {
				return nil, fmt.Errorf("config: binding %s: a required check needs a name and exactly one of appId and statusCreator", b.Name)
			}
			if strings.EqualFold(ch.Name, c.CheckName) {
				return nil, fmt.Errorf("config: binding %s: the review check %q cannot also be a required check", b.Name, c.CheckName)
			}
		}
	}
	return &c, nil
}
