// Package config loads the connector's settings: endpoints and secret paths
// from the environment, bindings and intervals from a YAML file.
package config

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/connector/kagent"
	"github.com/jomcgi/homelab/projects/factory/connector/planner"
	"github.com/jomcgi/homelab/projects/factory/connector/provenance"
	"gopkg.in/yaml.v3"
)

// Config is the connector's whole configuration.
type Config struct {
	filePath   string
	fileDigest [sha256.Size]byte
	// From the environment.
	DatabaseURL      string // FACTORY_CONNECTOR_DATABASE_URL
	ItsaplanURL      string // FACTORY_CONNECTOR_ITSAPLAN_URL
	KagentURL        string // FACTORY_CONNECTOR_KAGENT_URL (A2A over HTTP)
	KagentGRPCTarget string // FACTORY_CONNECTOR_KAGENT_GRPC (host:port)
	KagentTokenFile  string // FACTORY_CONNECTOR_KAGENT_TOKEN_FILE
	KagentAuthority  string // FACTORY_CONNECTOR_KAGENT_AUTHORITY, exactly kagent's configured authority
	// BrokerURL turns delivery on: the connector's GitHub tokens come from
	// the broker, authenticated with the projected token in BrokerTokenFile.
	BrokerURL          string // FACTORY_CONNECTOR_BROKER_URL
	BrokerTokenFile    string // FACTORY_CONNECTOR_BROKER_TOKEN_FILE
	GitHubURL          string // FACTORY_CONNECTOR_GITHUB_URL, default https://api.github.com
	MetricsAddr        string // FACTORY_CONNECTOR_METRICS_ADDR, default :9090
	StatusAddr         string // FACTORY_CONNECTOR_STATUS_ADDR, default :8082
	Holder             string // POD_NAME, default hostname
	NotifyURL          string // FACTORY_CONNECTOR_NOTIFY_URL; empty disables notify
	NotifyPasswordFile string // FACTORY_CONNECTOR_NOTIFY_PASSWORD_FILE

	// TriageDigestWebhookFile holds the alert Discord webhook URL; empty
	// sends no triage digest to Discord (HOME-386).
	TriageDigestWebhookFile string // FACTORY_CONNECTOR_TRIAGE_DIGEST_WEBHOOK_FILE

	File File
}

// File is the YAML configuration file.
type File struct {
	Intervals   Intervals   `yaml:"intervals"`
	Coordinator Coordinator `yaml:"coordinator"`
	Agents      []Agent     `yaml:"agents"`
	Bindings    []Binding   `yaml:"bindings"`
	Links       Links       `yaml:"links"`

	PlannerSchedules []planner.Schedule `yaml:"plannerSchedules"`
	PlannerTracked   []planner.Tracked  `yaml:"plannerTracked"`
	// Planner, when set, starts planner sessions for itsaplan cron runs of
	// the planner agent (HOME-546). Absent, the connector starts none and
	// the stored-result filing path stays inert.
	Planner *Planner `yaml:"planner"`
	// BuildBuddy, when set, names a failed CI status's targets and tests in
	// revision prompts.
	BuildBuddy *BuildBuddy `yaml:"buildbuddy"`
	// ReviewerGoalURL, when set, is the reviewer's internal goal reasons
	// listener (http://<service>.<namespace>.svc:<port>): review rounds after
	// a goal finding read the goal check's reasons from it (HOME-251).
	ReviewerGoalURL string `yaml:"reviewerGoalURL"`
	// BosunRequests, when set, names the binding that files Bosun's factory
	// requests from Discord (HOME-941).
	BosunRequests string `yaml:"bosunRequests"`
	// BosunRequestsAssignee, when set, is the itsaplan member username that
	// gets each filed request with no delegate, so no coding run starts.
	// Empty delegates the request to the binding's coding agent.
	BosunRequestsAssignee string `yaml:"bosunRequestsAssignee"`
	// TriageQueue bounds first admissions to the top ready runs in triage
	// rank order (HOME-386). Zero selects 15; negative turns it off.
	TriageQueue int `yaml:"triageQueue"`
	// AlertTickets, when set, files a HOME issue for each alert that keeps
	// firing (HOME-1171). Absent, the connector reads no alerts.
	AlertTickets *AlertTickets `yaml:"alertTickets"`
	// FixVerdicts, when set, records a verdict for each delivery-metrics
	// fix (HOME-1522). Absent, the connector reads no Argo CD Application.
	FixVerdicts *FixVerdicts `yaml:"fixVerdicts"`
	// RecoveryAutoAttest, when set, attests recovery holds whose fencing
	// evidence is conclusive (HOME-1557). Absent, an operator attests each.
	RecoveryAutoAttest *RecoveryAutoAttest `yaml:"recoveryAutoAttest"`
	// SessionMerges, when set, closes the issues that merged session PRs
	// name in a Closes line (HOME-1572). Absent, a person closes them.
	SessionMerges *SessionMerges `yaml:"sessionMerges"`
	// HoldArbiter, when set, asks the Arbiter about each coder hold whose
	// round pushed nothing before the hold waits for Joe (holdruling).
	// Absent, every such hold waits for Joe's edit.
	HoldArbiter *HoldArbiter `yaml:"holdArbiter"`
}

// HoldArbiter names the Arbiter's kagent Agent and bounds one ruling.
type HoldArbiter struct {
	KagentNamespace string   `yaml:"kagentNamespace"`
	KagentAgent     string   `yaml:"kagentAgent"`
	Timeout         Duration `yaml:"timeout"`
	// MaxInFlight bounds the rulings in flight at once; 0 selects 2.
	MaxInFlight int `yaml:"maxInFlight"`
}

func (h *HoldArbiter) validate() error {
	if !k8sName.MatchString(h.KagentNamespace) || !k8sName.MatchString(h.KagentAgent) {
		return fmt.Errorf("config: holdArbiter needs kagentNamespace and kagentAgent names")
	}
	if h.Timeout < Duration(time.Minute) || h.Timeout > Duration(2*time.Hour) {
		return fmt.Errorf("config: holdArbiter.timeout must be 1m to 2h")
	}
	if h.MaxInFlight < 0 || h.MaxInFlight > 10 {
		return fmt.Errorf("config: holdArbiter.maxInFlight must be 0 (the default, 2) to 10")
	}
	return nil
}

// SessionMerges configures the session merge healer.
type SessionMerges struct {
	// Project is the one itsaplan project whose issues the healer closes.
	Project string `yaml:"project"`
	// Interval spaces scans; Lookback is the first scan's window; an issue
	// still open StuckAfter after its scan counts as stuck.
	Interval   Duration `yaml:"interval"`
	Lookback   Duration `yaml:"lookback"`
	StuckAfter Duration `yaml:"stuckAfter"`
	// SessionUser is the session account's itsaplan username.
	SessionUser string `yaml:"sessionUser"`
	// OwnerUser (itsaplan) and OwnerLogin (GitHub) name Joe: a `Closes`
	// line on his PR closes an issue assigned to him with no delegate
	// (HOME-1706). Set both or neither.
	OwnerUser  string `yaml:"ownerUser"`
	OwnerLogin string `yaml:"ownerLogin"`
}

func (s *SessionMerges) validate() error {
	if !regexp.MustCompile(`^[A-Z][A-Z0-9]*$`).MatchString(s.Project) {
		return fmt.Errorf("config: sessionMerges.project must be an itsaplan project key")
	}
	if s.Interval < Duration(time.Minute) || s.Lookback < Duration(time.Hour) || s.StuckAfter < Duration(10*time.Minute) {
		return fmt.Errorf("config: sessionMerges needs interval >= 1m, lookback >= 1h and stuckAfter >= 10m")
	}
	if (s.OwnerUser == "") != (s.OwnerLogin == "") {
		return fmt.Errorf("config: sessionMerges needs both ownerUser and ownerLogin, or neither")
	}
	return nil
}

// FixVerdicts names the Argo CD Application whose deployments verify a
// fix's rollout, and the chart that carries the fix.
type FixVerdicts struct {
	Chart           string `yaml:"chart"`
	ArgoNamespace   string `yaml:"argoNamespace"`
	ArgoApplication string `yaml:"argoApplication"`
}

var (
	chartDir = regexp.MustCompile(`^projects/[a-z0-9._/-]+/chart$`)
	k8sName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

func (f *FixVerdicts) validate() error {
	if !chartDir.MatchString(f.Chart) || strings.Contains(f.Chart, "..") {
		return fmt.Errorf("config: fixVerdicts.chart must be a chart directory such as projects/factory/chart")
	}
	if !k8sName.MatchString(f.ArgoNamespace) || !k8sName.MatchString(f.ArgoApplication) {
		return fmt.Errorf("config: fixVerdicts needs argoNamespace and argoApplication names")
	}
	return nil
}

// RecoveryAutoAttest reads kagent's quiescence claims from Prometheus.
type RecoveryAutoAttest struct {
	// PrometheusURL is an in-cluster http://<service>.<namespace>.svc:<port>.
	PrometheusURL string   `yaml:"prometheusURL"`
	Tries         int      `yaml:"tries"`
	Interval      Duration `yaml:"interval"`
}

func (r *RecoveryAutoAttest) validate() error {
	if !inClusterHTTP(r.PrometheusURL) {
		return fmt.Errorf("config: recoveryAutoAttest.prometheusURL must be a plain in-cluster http://<service>.<namespace>.svc:<port> URL")
	}
	if r.Tries < 1 || r.Tries > 20 || r.Interval < Duration(time.Minute) {
		return fmt.Errorf("config: recoveryAutoAttest needs tries 1 to 20 and interval >= 1m")
	}
	return nil
}

func inClusterHTTP(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && u.Host != "" && strings.HasSuffix(u.Hostname(), ".svc") &&
		(u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.User == nil
}

// AlertTickets reads Prometheus's alerts and files issues as the coordinator.
type AlertTickets struct {
	// PrometheusURL is an in-cluster http://<service>.<namespace>.svc:<port>.
	PrometheusURL string   `yaml:"prometheusURL"`
	GrafanaURL    string   `yaml:"grafanaURL"`
	Project       string   `yaml:"project"`
	Label         string   `yaml:"label"`
	Interval      Duration `yaml:"interval"`
	MinFiring     Duration `yaml:"minFiring"`
	Window        Duration `yaml:"window"`
	ResolveAfter  Duration `yaml:"resolveAfter"`
	MaxWrites     int      `yaml:"maxWrites"`
}

func (a *AlertTickets) validate() error {
	if !inClusterHTTP(a.PrometheusURL) {
		return fmt.Errorf("config: alertTickets.prometheusURL must be a plain in-cluster http://<service>.<namespace>.svc:<port> URL")
	}
	if g, err := url.Parse(a.GrafanaURL); a.GrafanaURL != "" && (err != nil || g.Scheme != "https" || g.Host == "") {
		return fmt.Errorf("config: alertTickets.grafanaURL must be an https URL")
	}
	if a.Project == "" || a.Label == "" {
		return fmt.Errorf("config: alertTickets needs project and label")
	}
	if a.Interval < Duration(time.Minute) || a.MinFiring <= 0 || a.ResolveAfter <= 0 || a.Window < a.MinFiring {
		return fmt.Errorf("config: alertTickets needs interval >= 1m, positive minFiring and resolveAfter, and window >= minFiring")
	}
	if a.MaxWrites < 1 || a.MaxWrites > 20 {
		return fmt.Errorf("config: alertTickets.maxWrites must be 1 to 20")
	}
	return nil
}

// Links are URL templates for PR bodies and Done comments; see dispatch.Links.
type Links struct {
	Issue   string `yaml:"issue"`
	Run     string `yaml:"run"`
	Session string `yaml:"session"`
}

// Intervals are the loop timings.
type Intervals struct {
	Poll            Duration `yaml:"poll"`
	Heartbeat       Duration `yaml:"heartbeat"`
	ReissueInterval Duration `yaml:"reissueInterval"`
	DispatchWindow  Duration `yaml:"dispatchWindow"`
	AcquireRetry    Duration `yaml:"acquireRetry"`
	ReviewPoll      Duration `yaml:"reviewPoll"`
	// QuotaStall is how long a running turn may go without a task event
	// while the broker reads the Codex quota exhausted.
	QuotaStall Duration `yaml:"quotaStall"`
	// The liveness lease (HOME-141): TaskLease is how long a send may go
	// without a kagent task. ProgressLease is how long a running turn may go
	// without a task event, and ToolLease how long while a tool call is open
	// (HOME-159). ForceDelete is how long a cancellation waits for kagent
	// before the session is deleted with force.
	// WorkerWait is how long a send waits for its WorkerPool to have a free
	// worker before it goes anyway. Zero turns the wait off (worker pool
	// autoscaling, ARCHITECTURE.md).
	WorkerWait    Duration `yaml:"workerWait"`
	TaskLease     Duration `yaml:"taskLease"`
	ProgressLease Duration `yaml:"progressLease"`
	ToolLease     Duration `yaml:"toolLease"`
	ForceDelete   Duration `yaml:"forceDelete"`
}

// MinDispatchWindow covers the coder send deadline (kagent.CoderSendTimeout
// after sent_at), kagent's two-minute dispatch reservation and 30 s of clock
// skew (specs/README.md, assumption T1).
const MinDispatchWindow = kagent.CoderSendTimeout + 2*time.Minute + 30*time.Second

// Coordinator is the itsaplan agent that reads runs and comments.
type Coordinator struct {
	Key        string `yaml:"key"`
	APIKeyFile string `yaml:"apiKeyFile"`
}

// Agent is an itsaplan external agent whose runs the connector claims.
// A drain agent claims no new runs. The connector keeps its key so the runs
// it already holds can heartbeat, report and close after its retirement.
type Agent struct {
	Key         string `yaml:"key"`
	APIKeyFile  string `yaml:"apiKeyFile"`
	Concurrency int    `yaml:"concurrency"`
	Drain       bool   `yaml:"drain"`
}

// Planner is the planner runtime: the itsaplan agent whose cron runs the
// connector claims, and the kagent Agent that analyses. The Agent lives in its
// own namespace, never a coding or review namespace.
type Planner struct {
	AgentKey        string   `yaml:"agentKey"`
	APIKeyFile      string   `yaml:"apiKeyFile"`
	KagentNamespace string   `yaml:"kagentNamespace"`
	KagentAgent     string   `yaml:"kagentAgent"`
	RunTimeout      Duration `yaml:"runTimeout"`
	// Agents names more kagent Agents. A planner schedule selects one with
	// its `agent` field and otherwise runs on the Agent above. Each lives in
	// its own namespace too. The itsaplan agent and the one planner slot
	// stay shared.
	Agents map[string]PlannerAgent `yaml:"agents"`
}

// PlannerAgent is one kagent Agent a planner schedule can select.
type PlannerAgent struct {
	KagentNamespace string `yaml:"kagentNamespace"`
	KagentAgent     string `yaml:"kagentAgent"`
}

// DefaultPlannerRunTimeout bounds one planner session.
const DefaultPlannerRunTimeout = 20 * time.Minute

// Binding is one repository binding.
type Binding struct {
	LiveObserveReads      bool     `yaml:"liveObserveReads"`
	StoppedPRGrace        Duration `yaml:"stoppedPRGrace"`
	Name                  string   `yaml:"name"`
	Owner                 string   `yaml:"owner"`
	Repo                  string   `yaml:"repo"`
	BaseBranch            string   `yaml:"baseBranch"`
	ItsaplanProject       string   `yaml:"itsaplanProject"`
	BranchPrefix          string   `yaml:"branchPrefix"`
	Agents                []string `yaml:"agents"`
	KagentNamespace       string   `yaml:"kagentNamespace"`
	KagentAgent           string   `yaml:"kagentAgent"`
	MaxEngineeringRetries *int     `yaml:"maxEngineeringRetries"`

	// A zero cutoff disables the hold. Keep the activation timestamp stable across restarts.
	CriteriaHoldFrom time.Time `yaml:"criteriaHoldFrom"`

	// Review policy: who and what the connector trusts on the binding's PRs.
	TrustedReviewers []string `yaml:"trustedReviewers"`
	RequiredChecks   []Check  `yaml:"requiredChecks"`
	ReviewerCheck    *Check   `yaml:"reviewerCheck"`
	MaxReviewRounds  *int     `yaml:"maxReviewRounds"`
	MaxRebaseRounds  *int     `yaml:"maxRebaseRounds"`
	MaxSplitRounds   *int     `yaml:"maxSplitRounds"`
	// DeferAtReviewCap marks a PR at the review-round cap for the reviewer,
	// which then defers its medium findings (HOME-756). The merge files them
	// as follow-up issues (#8446).
	DeferAtReviewCap bool `yaml:"deferAtReviewCap"`
	// MaxRecuts bounds re-cuts of a PR whose review at the cap still has a
	// critical or high finding (HOME-756, default 2). 0 stops delivery at
	// the first such review instead.
	MaxRecuts *int `yaml:"maxRecuts"`
	// IdleRetry repeats an idle round once in a fresh session (default true).
	// Only a review retry spends a round from the budget.
	IdleRetry  *bool  `yaml:"idleRetry"`
	DoneColumn string `yaml:"doneColumn"`

	// HOME routes human-gate issues to joe by default. Other projects opt in;
	// an explicit empty string disables the integration for a binding.
	HumanGateAssignee *string `yaml:"humanGateAssignee"`

	ComplexityMap provenance.ComplexityMap `yaml:"complexityMap"`
	Arms          []provenance.Arm         `yaml:"arms"`
	Runtime       *provenance.Runtime      `yaml:"runtime"`
}

// BuildBuddy is the CI whose invocation logs revision rounds read.
type BuildBuddy struct {
	// APIURL is the organisation's base URL: https://<org>.buildbuddy.io.
	APIURL string `yaml:"apiURL"`
	// InvocationPrefix is what a status link holds before the invocation
	// ID: https://<org>.buildbuddy.io/invocation/.
	InvocationPrefix string `yaml:"invocationPrefix"`
	// APIKeyFile holds a read-only API key.
	APIKeyFile string `yaml:"apiKeyFile"`
}

func (b *BuildBuddy) validate() error {
	for _, field := range []struct{ name, raw string }{{"apiURL", b.APIURL}, {"invocationPrefix", b.InvocationPrefix}} {
		name, raw := field.name, field.raw
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("config: buildbuddy.%s must be a plain https URL", name)
		}
	}
	if u, _ := url.Parse(b.APIURL); u.Path != "" && u.Path != "/" {
		return fmt.Errorf("config: buildbuddy.apiURL must have no path")
	}
	if !strings.HasSuffix(b.InvocationPrefix, "/") {
		return fmt.Errorf("config: buildbuddy.invocationPrefix must end with /")
	}
	if b.APIKeyFile == "" {
		return fmt.Errorf("config: buildbuddy.apiKeyFile is required")
	}
	return nil
}

// Check is a trusted check: a check run from the GitHub App appId, or a
// commit status set by the login statusCreator.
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

// Load reads the environment and the file it names.
func Load(getenv func(string) string) (*Config, error) {
	c := &Config{
		DatabaseURL:        getenv("FACTORY_CONNECTOR_DATABASE_URL"),
		ItsaplanURL:        strings.TrimSuffix(getenv("FACTORY_CONNECTOR_ITSAPLAN_URL"), "/"),
		KagentURL:          strings.TrimSuffix(getenv("FACTORY_CONNECTOR_KAGENT_URL"), "/"),
		KagentGRPCTarget:   getenv("FACTORY_CONNECTOR_KAGENT_GRPC"),
		KagentTokenFile:    getenv("FACTORY_CONNECTOR_KAGENT_TOKEN_FILE"),
		KagentAuthority:    getenv("FACTORY_CONNECTOR_KAGENT_AUTHORITY"),
		BrokerURL:          strings.TrimSuffix(getenv("FACTORY_CONNECTOR_BROKER_URL"), "/"),
		BrokerTokenFile:    getenv("FACTORY_CONNECTOR_BROKER_TOKEN_FILE"),
		GitHubURL:          strings.TrimSuffix(getenv("FACTORY_CONNECTOR_GITHUB_URL"), "/"),
		MetricsAddr:        getenv("FACTORY_CONNECTOR_METRICS_ADDR"),
		StatusAddr:         getenv("FACTORY_CONNECTOR_STATUS_ADDR"),
		Holder:             getenv("POD_NAME"),
		NotifyURL:          getenv("FACTORY_CONNECTOR_NOTIFY_URL"),
		NotifyPasswordFile: getenv("FACTORY_CONNECTOR_NOTIFY_PASSWORD_FILE"),

		TriageDigestWebhookFile: getenv("FACTORY_CONNECTOR_TRIAGE_DIGEST_WEBHOOK_FILE"),
	}
	if c.MetricsAddr == "" {
		c.MetricsAddr = ":9090"
	}
	if c.StatusAddr == "" {
		c.StatusAddr = ":8082"
	}
	if c.KagentTokenFile == "" {
		c.KagentTokenFile = "/var/run/secrets/kagent/token"
	}
	if c.BrokerTokenFile == "" {
		c.BrokerTokenFile = "/var/run/secrets/factory-broker/token"
	}
	if c.GitHubURL == "" {
		c.GitHubURL = "https://api.github.com"
	}
	if c.Holder == "" {
		c.Holder, _ = os.Hostname()
	}
	path := getenv("FACTORY_CONNECTOR_CONFIG")
	if path == "" {
		path = "/etc/factory-connector/config.yaml"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := Parse(b)
	if err != nil {
		return nil, err
	}
	c.File = *f
	c.filePath = path
	c.fileDigest = sha256.Sum256(b)
	for name, v := range map[string]string{
		"FACTORY_CONNECTOR_DATABASE_URL":     c.DatabaseURL,
		"FACTORY_CONNECTOR_ITSAPLAN_URL":     c.ItsaplanURL,
		"FACTORY_CONNECTOR_KAGENT_URL":       c.KagentURL,
		"FACTORY_CONNECTOR_KAGENT_GRPC":      c.KagentGRPCTarget,
		"FACTORY_CONNECTOR_KAGENT_AUTHORITY": c.KagentAuthority,
	} {
		if v == "" {
			return nil, fmt.Errorf("config: %s is required", name)
		}
	}
	return c, nil
}

// FileChanged reports when the mounted file differs from the version loaded
// at startup. A failed read leaves the running configuration in effect.
func (c *Config) FileChanged() bool {
	data, err := os.ReadFile(c.filePath)
	return err == nil && sha256.Sum256(data) != c.fileDigest
}

// KnownFields checks only values that survive a YAML merge. Walk the source
// mappings against their destination types to check shadowed field names too.
type mappingVisit struct {
	node *yaml.Node
	dest reflect.Type
}

func checkMappingKeys(n *yaml.Node, dest reflect.Type, visited map[mappingVisit]bool) error {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if dest.Kind() == reflect.Pointer {
		dest = dest.Elem()
	}
	v := mappingVisit{n, dest}
	if visited[v] {
		return nil
	}
	visited[v] = true
	switch n.Kind {
	case yaml.SequenceNode:
		// Merge sequences contain mappings of the same destination type.
		if dest.Kind() == reflect.Slice {
			dest = dest.Elem()
		}
		for _, child := range n.Content {
			if err := checkMappingKeys(child, dest, visited); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind == yaml.AliasNode {
				key = key.Alias
			}
			var name string
			if err := key.Decode(&name); err != nil {
				return err
			}
			if seen[name] {
				return fmt.Errorf("config: duplicate key %q on line %d", name, n.Content[i].Line)
			}
			seen[name] = true
			childType := dest
			switch {
			case isMergeKey(n.Content[i]):
				// A merge contributes fields to this same destination.
			case dest.Kind() == reflect.Map:
				childType = dest.Elem()
			default:
				childType = yamlFieldType(dest, name)
				if childType == nil {
					return fmt.Errorf("config: unknown field %q on line %d", name, key.Line)
				}
			}
			if err := checkMappingKeys(n.Content[i+1], childType, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

// Match yaml.v3's isMerge on the source key, before resolving aliases.
func isMergeKey(key *yaml.Node) bool {
	return key.Kind == yaml.ScalarNode && key.Value == "<<" &&
		(key.Tag == "" || key.Tag == "!" || key.ShortTag() == "!!merge")
}

func yamlFieldType(dest reflect.Type, name string) reflect.Type {
	if dest.Kind() == reflect.Struct {
		for i := range dest.NumField() {
			field := dest.Field(i)
			tag, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
			if tag == "" {
				tag = strings.ToLower(field.Name)
			}
			if field.IsExported() && tag != "-" && tag == name {
				return field.Type
			}
		}
	}
	return nil
}

// Parse decodes and validates a configuration file, applying defaults.
func Parse(b []byte) (*File, error) {
	var f File
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("config: expected a single YAML document")
		}
		return nil, fmt.Errorf("config: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if err := checkMappingKeys(doc.Content[0], reflect.TypeFor[File](), make(map[mappingVisit]bool)); err != nil {
		return nil, err
	}
	if err := f.validateAndDefault(); err != nil {
		return nil, err
	}
	return &f, nil
}

func (f *File) validateAndDefault() error {
	names := make(map[string]bool, len(f.PlannerSchedules))
	for _, schedule := range f.PlannerSchedules {
		if err := schedule.Validate(); err != nil {
			return fmt.Errorf("config: planner schedule %q: %w", schedule.Name, err)
		}
		if names[schedule.Name] {
			return fmt.Errorf("config: duplicate planner schedule %q", schedule.Name)
		}
		names[schedule.Name] = true
	}
	for _, t := range f.PlannerTracked {
		if err := t.Validate(); err != nil {
			return fmt.Errorf("config: planner tracked %q: %w", t.Fingerprint, err)
		}
	}
	if f.Intervals.Poll == 0 {
		f.Intervals.Poll = Duration(5 * time.Second)
	}
	if f.Intervals.Heartbeat == 0 {
		f.Intervals.Heartbeat = Duration(60 * time.Second)
	}
	if f.Intervals.DispatchWindow == 0 {
		f.Intervals.DispatchWindow = Duration(4 * time.Minute)
	}
	if time.Duration(f.Intervals.DispatchWindow) < MinDispatchWindow {
		return fmt.Errorf("config: dispatchWindow must be at least %s", MinDispatchWindow)
	}
	if f.Intervals.ReissueInterval == 0 {
		f.Intervals.ReissueInterval = Duration(15 * time.Second)
	}
	if hb := time.Duration(f.Intervals.Heartbeat); hb <= 0 || hb > 2*time.Minute {
		return fmt.Errorf("config: heartbeat must be positive and at most 2m against itsaplan's 300 s lease")
	}
	if f.Intervals.AcquireRetry == 0 {
		f.Intervals.AcquireRetry = Duration(5 * time.Second)
	}
	if f.Intervals.ReviewPoll == 0 {
		f.Intervals.ReviewPoll = Duration(60 * time.Second)
	}
	if f.Intervals.QuotaStall == 0 {
		f.Intervals.QuotaStall = Duration(10 * time.Minute)
	}
	if f.Intervals.TaskLease == 0 {
		f.Intervals.TaskLease = Duration(5 * time.Minute)
	}
	if f.Intervals.TaskLease < f.Intervals.DispatchWindow {
		return fmt.Errorf("config: taskLease must be at least dispatchWindow (%s)", time.Duration(f.Intervals.DispatchWindow))
	}
	if f.Intervals.ProgressLease == 0 {
		f.Intervals.ProgressLease = Duration(20 * time.Minute)
	}
	if f.Intervals.ToolLease == 0 {
		f.Intervals.ToolLease = Duration(60 * time.Minute)
	}
	if f.Intervals.ToolLease < 0 {
		return fmt.Errorf("config: toolLease must be positive")
	}
	if f.Intervals.WorkerWait < 0 {
		return fmt.Errorf("config: workerWait must not be negative")
	}
	if f.Intervals.ForceDelete == 0 {
		f.Intervals.ForceDelete = Duration(10 * time.Minute)
	}
	if f.BuildBuddy != nil {
		if err := f.BuildBuddy.validate(); err != nil {
			return err
		}
	}
	if f.FixVerdicts != nil {
		if err := f.FixVerdicts.validate(); err != nil {
			return err
		}
	}
	if f.AlertTickets != nil {
		if err := f.AlertTickets.validate(); err != nil {
			return err
		}
	}
	if f.RecoveryAutoAttest != nil {
		if err := f.RecoveryAutoAttest.validate(); err != nil {
			return err
		}
	}
	if f.SessionMerges != nil {
		if err := f.SessionMerges.validate(); err != nil {
			return err
		}
	}
	if f.HoldArbiter != nil {
		if err := f.HoldArbiter.validate(); err != nil {
			return err
		}
	}
	if f.ReviewerGoalURL != "" {
		u, err := url.Parse(f.ReviewerGoalURL)
		if err != nil || u.Scheme != "http" || u.Host == "" || !strings.HasSuffix(u.Hostname(), ".svc") ||
			(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			return fmt.Errorf("config: reviewerGoalURL must be a plain in-cluster http://<service>.<namespace>.svc:<port> URL")
		}
	}
	if f.BosunRequests != "" && !slices.ContainsFunc(f.Bindings, func(b Binding) bool { return b.Name == f.BosunRequests }) {
		return fmt.Errorf("config: bosunRequests names no binding")
	}
	if f.BosunRequestsAssignee != "" && f.BosunRequests == "" {
		return fmt.Errorf("config: bosunRequestsAssignee needs bosunRequests")
	}
	if f.Coordinator.Key == "" || f.Coordinator.APIKeyFile == "" {
		return fmt.Errorf("config: coordinator key and apiKeyFile are required")
	}
	agents := map[string]bool{}
	if p := f.Planner; p != nil {
		if p.AgentKey == "" || p.APIKeyFile == "" || p.KagentNamespace == "" || p.KagentAgent == "" {
			return fmt.Errorf("config: planner needs agentKey, apiKeyFile, kagentNamespace and kagentAgent")
		}
		if p.AgentKey == f.Coordinator.Key {
			return fmt.Errorf("config: planner agent %q is also the coordinator", p.AgentKey)
		}
		if p.RunTimeout == 0 {
			p.RunTimeout = Duration(DefaultPlannerRunTimeout)
		}
		if time.Duration(p.RunTimeout) < time.Minute {
			return fmt.Errorf("config: planner runTimeout must be at least one minute")
		}
		for _, name := range slices.Sorted(maps.Keys(p.Agents)) {
			a := p.Agents[name]
			if !planner.ValidAgentName(name) || a.KagentNamespace == "" || a.KagentAgent == "" {
				return fmt.Errorf("config: planner agent %q needs a lower-case name, kagentNamespace and kagentAgent", name)
			}
		}
		// Without the planner block no schedule runs, so its agent is not
		// checked: the chart renders a schedule with the runtime off.
		for _, s := range f.PlannerSchedules {
			if _, ok := p.Agents[s.Agent]; s.Agent != "" && !ok {
				return fmt.Errorf("config: planner schedule %q names unknown agent %q", s.Name, s.Agent)
			}
		}
	}
	drain := map[string]bool{}
	for i := range f.Agents {
		a := &f.Agents[i]
		if a.Key == "" || a.APIKeyFile == "" {
			return fmt.Errorf("config: agent %d needs key and apiKeyFile", i)
		}
		if agents[a.Key] {
			return fmt.Errorf("config: duplicate agent %q", a.Key)
		}
		if f.Planner != nil && a.Key == f.Planner.AgentKey {
			// The claim loop hands every claimed run to coding dispatch.
			return fmt.Errorf("config: planner agent %q is also a coding agent", a.Key)
		}
		agents[a.Key] = true
		if a.Drain {
			drain[a.Key] = true
		}
		if a.Concurrency <= 0 {
			a.Concurrency = 1
		}
	}
	projects := map[string]bool{}
	bindingNames := map[string]bool{}
	repositories := map[[2]string]bool{}
	for i := range f.Bindings {
		b := &f.Bindings[i]
		for j := range b.Arms {
			arm := &b.Arms[j]
			switch arm.Provider {
			case "":
				arm.Provider = "codex"
			case "codex", "claude":
			default:
				return fmt.Errorf("binding %s arm %s: unknown provider %q", b.Name, arm.Name, arm.Provider)
			}
		}
		if err := b.Runtime.Validate(); err != nil {
			return fmt.Errorf("binding %s: %w", b.Name, err)
		}
		for _, field := range []struct{ name, value string }{
			{"name", b.Name},
			{"owner", b.Owner},
			{"repo", b.Repo},
			{"baseBranch", b.BaseBranch},
			{"itsaplanProject", b.ItsaplanProject},
			{"kagentNamespace", b.KagentNamespace},
			{"kagentAgent", b.KagentAgent},
		} {
			if strings.ContainsRune(field.value, 0) || strings.ContainsRune(b.BranchPrefix, 0) {
				return fmt.Errorf("config: binding %d contains NUL", i)
			}
			if field.value == "" {
				return fmt.Errorf("config: binding %d: %s is required", i, field.name)
			}
		}
		if b.BaseBranch != "main" {
			return fmt.Errorf("config: binding %s: baseBranch must be main", b.Name)
		}
		repository := [2]string{b.Owner, b.Repo}
		if bindingNames[b.Name] || repositories[repository] {
			return fmt.Errorf("config: duplicate binding name or repository for %q", b.Name)
		}
		bindingNames[b.Name], repositories[repository] = true, true
		if projects[b.ItsaplanProject] {
			return fmt.Errorf("config: project %s has two bindings", b.ItsaplanProject)
		}
		projects[b.ItsaplanProject] = true
		if b.BranchPrefix == "" {
			b.BranchPrefix = "factory/"
		}
		if b.MaxEngineeringRetries == nil {
			two := 2
			b.MaxEngineeringRetries = &two
		}
		if *b.MaxEngineeringRetries < 0 || *b.MaxEngineeringRetries > math.MaxInt32 {
			return fmt.Errorf("config: binding %s: maxEngineeringRetries outside PostgreSQL integer range", b.Name)
		}
		if b.MaxReviewRounds == nil {
			three := 3
			b.MaxReviewRounds = &three
		}
		if b.StoppedPRGrace < 0 {
			return fmt.Errorf("config: binding %s: stoppedPRGrace must be non-negative", b.Name)
		}
		if b.MaxRebaseRounds == nil {
			three := 3
			b.MaxRebaseRounds = &three
		}
		if *b.MaxRebaseRounds < 0 {
			return fmt.Errorf("config: binding %s: maxRebaseRounds must be non-negative", b.Name)
		}
		if b.MaxRecuts == nil {
			two := 2
			b.MaxRecuts = &two
		}
		if *b.MaxRecuts < 0 {
			return fmt.Errorf("config: binding %s: maxRecuts must be non-negative", b.Name)
		}
		if b.IdleRetry == nil {
			on := true
			b.IdleRetry = &on
		}
		if b.MaxSplitRounds == nil {
			one := 1
			b.MaxSplitRounds = &one
		}
		if *b.MaxSplitRounds < 0 {
			return fmt.Errorf("config: binding %s: maxSplitRounds must be non-negative", b.Name)
		}
		if b.HumanGateAssignee == nil {
			assignee := ""
			if b.ItsaplanProject == "HOME" && b.Owner == "jomcgi-org" && b.Repo == "homelab" {
				assignee = "joe"
			}
			b.HumanGateAssignee = &assignee
		}
		checks := append([]Check(nil), b.RequiredChecks...)
		if b.ReviewerCheck != nil {
			checks = append(checks, *b.ReviewerCheck)
		}
		for _, c := range checks {
			if c.Name == "" || (c.AppID == 0) == (c.StatusCreator == "") {
				return fmt.Errorf("config: binding %s: a check needs a name and exactly one of appId and statusCreator", b.Name)
			}
		}
		if len(b.Agents) == 0 {
			return fmt.Errorf("config: binding %s names no agents", b.Name)
		}
		for _, a := range b.Agents {
			if !agents[a] {
				return fmt.Errorf("config: binding %s names unknown agent %q", b.Name, a)
			}
			if drain[a] {
				return fmt.Errorf("config: binding %s names drain agent %q, which takes no new work", b.Name, a)
			}
		}
	}
	return nil
}

// ReadKey reads an API key file. An empty file is an error: a Secret whose
// key is not written yet projects no file or an empty one.
func ReadKey(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	k := strings.TrimSpace(string(b))
	if k == "" {
		return "", fmt.Errorf("config: %s is empty", path)
	}
	return k, nil
}

// KeyFiles maps itsaplan agent keys to the files holding their API keys. It
// reads a file on every lookup, so a key rotated in its Secret takes effect
// without a restart.
type KeyFiles map[string]string

// KeyFiles returns the coordinator's and every agent's key file.
func (f *File) KeyFiles() KeyFiles {
	k := KeyFiles{f.Coordinator.Key: f.Coordinator.APIKeyFile}
	for _, a := range f.Agents {
		k[a.Key] = a.APIKeyFile
	}
	if f.Planner != nil {
		k[f.Planner.AgentKey] = f.Planner.APIKeyFile
	}
	return k
}

// Key reads the API key of agent.
func (k KeyFiles) Key(agent string) (string, error) {
	path, ok := k[agent]
	if !ok {
		return "", fmt.Errorf("config: no API key file for agent %q", agent)
	}
	return ReadKey(path)
}

// Missing lists the key files that cannot be read yet, sorted.
func (k KeyFiles) Missing() []string {
	var out []string
	for _, path := range k {
		if _, err := ReadKey(path); err != nil {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// WaitForKeys returns once every key file is readable. The itsaplan bootstrap
// writes the keys after the connector first starts, so on a fresh install or
// a restore the connector waits for them, retrying with backoff from 1 s up
// to maxWait and reporting what it still waits for.
func (k KeyFiles) WaitForKeys(ctx context.Context, maxWait time.Duration, report func(missing []string)) error {
	wait := time.Second
	for {
		missing := k.Missing()
		if len(missing) == 0 {
			return nil
		}
		report(missing)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, maxWait)
	}
}

// WatchFile requests shutdown when kubelet replaces the loaded configuration.
func (c *Config) WatchFile(ctx context.Context, interval time.Duration, stop func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if c.FileChanged() {
				stop()
				return
			}
		}
	}
}
