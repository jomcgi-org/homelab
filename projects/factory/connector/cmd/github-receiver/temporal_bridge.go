package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
)

const (
	defaultTemporalNamespace       = "factory"
	defaultTemporalReviewTaskQueue = "reviewer-runner"

	prReviewWorkflowName  = "PRReviewWorkflow"
	signalPRHeadUpdated   = "pr-head-updated"
	maxTemporalPayloadLen = 16 * 1024
	payloadRejectedType   = "PayloadGuardRejected"
)

var forbiddenPayloadKeys = map[string]struct{}{
	"body":           {},
	"raw_body":       {},
	"prompt":         {},
	"raw_prompt":     {},
	"diff":           {},
	"raw_diff":       {},
	"transcript":     {},
	"raw_transcript": {},
}

// PRReviewSignal carries a compact webhook wakeup signal for PRReviewWorkflow.
// It holds only identifiers and small state flags; review-apply rereads
// authoritative GitHub state before acting.
type PRReviewSignal struct {
	HeadSHA        string `json:"head_sha,omitempty"`
	DeliveryID     string `json:"delivery_id"`
	EventKind      string `json:"event_kind"`
	Action         string `json:"action,omitempty"`
	Closed         bool   `json:"closed,omitempty"`
	Draft          bool   `json:"draft,omitempty"`
	MergeGroupHead string `json:"merge_group_head,omitempty"`
}

// PRReviewInput matches the compact start input of PRReviewWorkflow.
type PRReviewInput struct {
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	PRNumber     int    `json:"pr_number"`
	HeadSHA      string `json:"head_sha"`
	ReviewRounds int    `json:"review_rounds"`
	Closed       bool   `json:"closed,omitempty"`
}

type temporalConfig struct {
	Address         string
	Namespace       string
	ServerName      string
	TLSCert         string
	TLSKey          string
	TLSCA           string
	ReviewTaskQueue string
}

type signalStarter interface {
	SignalWithStartWorkflow(
		ctx context.Context,
		workflowID string,
		signalName string,
		signalArg any,
		options client.StartWorkflowOptions,
		workflow any,
		workflowArgs ...any,
	) (client.WorkflowRun, error)
	// SignalWorkflow never starts a workflow. An empty run ID is the open run.
	SignalWorkflow(ctx context.Context, workflowID, runID, signalName string, arg any) error
	Close()
}

type reviewSignalTarget struct {
	WorkflowID string
	Input      PRReviewInput
	Signal     PRReviewSignal
	// WorkItem says that WorkflowID is a WorkItemWorkflow. It gets the head, the
	// kind and the action of Signal, and it is never started.
	WorkItem bool
}

type (
	// findPRs returns the open PRs of a repository whose head is a commit.
	findPRs func(ctx context.Context, repo int64, head string) ([]prRef, error)
	// findWorkItem returns the issue key of the work item of a PR, or "".
	findWorkItem func(ctx context.Context, repo, number int64) (string, error)
)

type temporalBridge struct {
	client    signalStarter
	taskQueue string
	prs       findPRs
	workItem  findWorkItem // nil: a merge group wakes no work item
	queue     *signalQueue
}

func newBridge(c signalStarter, taskQueue string, prs findPRs) *temporalBridge {
	b := &temporalBridge{client: c, taskQueue: taskQueue, prs: prs}
	b.queue = newSignalQueue(b.signal)
	return b
}

func loadTemporalConfigFromEnv() temporalConfig {
	return temporalConfig{
		Address:         strings.TrimSpace(os.Getenv("TEMPORAL_ADDRESS")),
		Namespace:       envOrDefault("TEMPORAL_NAMESPACE", defaultTemporalNamespace),
		ServerName:      strings.TrimSpace(os.Getenv("TEMPORAL_SERVER_NAME")),
		TLSCert:         strings.TrimSpace(os.Getenv("TEMPORAL_TLS_CERT")),
		TLSKey:          strings.TrimSpace(os.Getenv("TEMPORAL_TLS_KEY")),
		TLSCA:           strings.TrimSpace(os.Getenv("TEMPORAL_TLS_CA")),
		ReviewTaskQueue: envOrDefault("TEMPORAL_REVIEW_TASK_QUEUE", defaultTemporalReviewTaskQueue),
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// newTemporalBridgeFromEnv returns nil when TEMPORAL_ADDRESS is empty so
// existing deployments without Temporal configuration remain no-ops.
func newTemporalBridgeFromEnv(prs findPRs) (*temporalBridge, error) {
	cfg := loadTemporalConfigFromEnv()
	if cfg.Address == "" {
		return nil, nil
	}
	return newTemporalBridge(cfg, prs)
}

func newTemporalBridge(cfg temporalConfig, prs findPRs) (*temporalBridge, error) {
	if cfg.Address == "" {
		return nil, nil
	}
	if cfg.Namespace == "" {
		cfg.Namespace = defaultTemporalNamespace
	}
	if cfg.ReviewTaskQueue == "" {
		cfg.ReviewTaskQueue = defaultTemporalReviewTaskQueue
	}
	guardedDC := newGuardedDataConverter(nil)
	guardInterceptor := newPayloadGuardInterceptor(guardedDC)

	clientOpts := client.Options{
		HostPort:      cfg.Address,
		Namespace:     cfg.Namespace,
		DataConverter: guardedDC,
		Interceptors:  []interceptor.ClientInterceptor{guardInterceptor},
	}
	if cfg.TLSCert != "" || cfg.TLSCA != "" {
		tlsCfg, err := buildTemporalTLS(cfg)
		if err != nil {
			return nil, err
		}
		clientOpts.ConnectionOptions = client.ConnectionOptions{TLS: tlsCfg}
	}
	// NewLazyClient validates options and defers the network dial until the
	// first webhook signal so transient Temporal outages cannot block v1 startup.
	c, err := client.NewLazyClient(clientOpts)
	if err != nil {
		return nil, fmt.Errorf("create Temporal client: %w", err)
	}
	return newBridge(c, cfg.ReviewTaskQueue, prs), nil
}

func buildTemporalTLS(cfg temporalConfig) (*tls.Config, error) {
	keyPath := cfg.TLSKey
	if keyPath == "" {
		keyPath = cfg.TLSCert
	}
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: cfg.ServerName,
	}
	if cfg.TLSCA != "" {
		if cfg.ServerName == "" {
			return nil, errors.New("TEMPORAL_TLS_CA needs TEMPORAL_SERVER_NAME")
		}
		if _, err := readTemporalCA(cfg.TLSCA); err != nil {
			return nil, err
		}
		// RootCAs keeps the first CA until the pod restarts. So VerifyConnection
		// checks the server instead, with the CA that the file has now.
		tlsCfg.InsecureSkipVerify = true //nolint:gosec // see VerifyConnection
		tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the Temporal server sent no certificate")
			}
			roots, err := readTemporalCA(cfg.TLSCA)
			if err != nil {
				return err
			}
			opts := x509.VerifyOptions{DNSName: cfg.ServerName, Roots: roots, Intermediates: x509.NewCertPool()}
			for _, cert := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(cert)
			}
			_, err = cs.PeerCertificates[0].Verify(opts)
			return err
		}
	}
	if cfg.TLSCert != "" {
		// Validate the credential bundle at startup and reload on each handshake
		// so podidentity certificate rotation works without restarting the pod.
		if _, err := tls.LoadX509KeyPair(cfg.TLSCert, keyPath); err != nil {
			return nil, fmt.Errorf("load Temporal client cert: %w", err)
		}
		certPath := cfg.TLSCert
		tlsCfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, err
			}
			return &cert, nil
		}
	}
	return tlsCfg, nil
}

func readTemporalCA(path string) (*x509.CertPool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read Temporal CA %q: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return nil, fmt.Errorf("parse Temporal CA %q", path)
	}
	return pool, nil
}

func (b *temporalBridge) Close() {
	if b != nil {
		b.queue.close()
		b.client.Close()
	}
}

// notify queues a signal for each review that a delivery can change. A nil
// bridge does nothing.
func (b *temporalBridge) notify(ctx context.Context, kind, deliveryID string, p payload) {
	if b == nil {
		return
	}
	// A pending status cannot end a wait for CI, so only a final one is a wakeup.
	if kind == "status" && p.State != "pending" {
		prs, err := b.prs(ctx, p.Repository.ID, p.SHA)
		if err != nil {
			log.Printf("temporal bridge signal lost: event=%s delivery=%s: find the PRs of its commit: %v", kind, deliveryID, err)
		}
		p.StatusPRs = prs
	}
	for _, target := range buildReviewSignals(kind, deliveryID, p) {
		b.queue.add(target)
	}
	for _, target := range b.workItemSignals(ctx, kind, deliveryID, p) {
		b.queue.add(target)
	}
}

func (b *temporalBridge) signal(ctx context.Context, t reviewSignalTarget) error {
	if t.WorkItem {
		return b.signalWorkItem(ctx, t)
	}
	opts := client.StartWorkflowOptions{ID: t.WorkflowID, TaskQueue: b.taskQueue}
	_, err := b.client.SignalWithStartWorkflow(ctx, t.WorkflowID, signalPRHeadUpdated, t.Signal, opts, prReviewWorkflowName, t.Input)
	return err
}

func prReviewWorkflowID(owner, repo string, prNumber int64) string {
	return fmt.Sprintf("pr-review/%s/%s/%d", owner, repo, prNumber)
}

func splitRepoFullName(fullName string) (owner, repo string, ok bool) {
	owner, repo, found := strings.Cut(strings.TrimSpace(fullName), "/")
	if !found || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", false
	}
	return owner, repo, true
}

const (
	// factoryReviewAppID is the GitHub App ID for jomcgi-factory-review[bot]
	// (projects/factory/chart/gate/gate_config.json). Echoed webhooks from our
	// own review publications must not re-wake PRReviewWorkflow.
	factoryReviewAppID     int64 = 5758326
	factoryReviewCheckName       = "factory review"
	factoryReviewBotLogin        = "jomcgi-factory-review[bot]"
)

func isSelfReviewBot(login string) bool {
	return strings.EqualFold(strings.TrimSpace(login), factoryReviewBotLogin)
}

func isSelfReviewCheck(name string, appID int64) bool {
	if appID == factoryReviewAppID {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(name), factoryReviewCheckName)
}

func buildReviewSignals(kind, deliveryID string, p payload) []reviewSignalTarget {
	owner, repo, ok := splitRepoFullName(p.Repository.FullName)
	if !ok {
		return nil
	}
	makeTarget := func(prNumber int64, sig PRReviewSignal) reviewSignalTarget {
		return reviewSignalTarget{
			WorkflowID: prReviewWorkflowID(owner, repo, prNumber),
			Input: PRReviewInput{
				Owner:    owner,
				Repo:     repo,
				PRNumber: int(prNumber),
				HeadSHA:  sig.HeadSHA,
				Closed:   sig.Closed,
			},
			Signal: sig,
		}
	}
	switch kind {
	case "pull_request":
		if p.PR.Number <= 0 {
			return nil
		}
		return []reviewSignalTarget{makeTarget(p.PR.Number, PRReviewSignal{
			HeadSHA:        p.PR.Head.SHA,
			DeliveryID:     deliveryID,
			EventKind:      "pull_request",
			Action:         p.Action,
			Closed:         p.PR.State == "closed",
			Draft:          p.PR.Draft,
			MergeGroupHead: "",
		})}
	case "pull_request_review":
		if p.PR.Number <= 0 || isSelfReviewBot(p.Review.User.Login) {
			return nil
		}
		return []reviewSignalTarget{makeTarget(p.PR.Number, PRReviewSignal{
			HeadSHA:    p.Review.Commit,
			DeliveryID: deliveryID,
			EventKind:  "pull_request_review",
			Action:     p.Review.State,
		})}
	case "issue_comment":
		if p.Issue.PullRequest == nil || p.Issue.Number <= 0 || isSelfReviewBot(p.Comment.User.Login) {
			return nil
		}
		return []reviewSignalTarget{makeTarget(p.Issue.Number, PRReviewSignal{
			DeliveryID: deliveryID,
			EventKind:  "issue_comment",
			Action:     p.Action,
		})}
	case "merge_group":
		// The end of a group needs no review. Its event can also follow the request
		// for the next group of the PR, which would then get no check.
		m := queueRef.FindStringSubmatch(p.Group.HeadRef)
		if m == nil || p.Action != "checks_requested" {
			return nil
		}
		prNumber, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || prNumber <= 0 {
			return nil
		}
		return []reviewSignalTarget{makeTarget(prNumber, PRReviewSignal{
			HeadSHA:        "",
			DeliveryID:     deliveryID,
			EventKind:      "merge_group",
			Action:         p.Action,
			MergeGroupHead: p.Group.Head,
		})}
	case "check_run":
		if isSelfReviewCheck(p.Run.Name, p.Run.App.ID) {
			return nil
		}
		return buildCheckTargets(makeTarget, p.Run.PullRequests, p.Run.Head, deliveryID, "check_run", p.Run.Status)
	case "check_suite":
		if p.Suite.App.ID == factoryReviewAppID {
			return nil
		}
		return buildCheckTargets(makeTarget, p.Suite.PullRequests, p.Suite.Head, deliveryID, "check_suite", p.Suite.Status)
	case "status":
		// The signal of the reconcile pass: it wakes only a review that waits for
		// CI, so a review with another verdict starts no second paid turn. It
		// carries no head, because the stored head can be older than the workflow's.
		targets := buildCheckTargets(makeTarget, p.StatusPRs, p.SHA, deliveryID, "pull_request", "reconcile")
		for i := range targets {
			targets[i].Signal.HeadSHA = ""
		}
		return targets
	default:
		return nil
	}
}

func buildCheckTargets(
	makeTarget func(int64, PRReviewSignal) reviewSignalTarget,
	prs []prRef,
	headSHA, deliveryID, eventKind, action string,
) []reviewSignalTarget {
	if len(prs) == 0 {
		return nil
	}
	seen := make(map[int64]bool, len(prs))
	targets := make([]reviewSignalTarget, 0, len(prs))
	for _, ref := range prs {
		if ref.Number <= 0 || seen[ref.Number] {
			continue
		}
		seen[ref.Number] = true
		targets = append(targets, makeTarget(ref.Number, PRReviewSignal{
			HeadSHA:    headSHA,
			DeliveryID: deliveryID,
			EventKind:  eventKind,
			Action:     action,
		}))
	}
	return targets
}

// --- Guarded Temporal DataConverter & ClientInterceptor ---------------------
// Mirrors projects/factory/v2/worker/payloadguard (which has worker-local
// visibility) so no raw body, diff, prompt, transcript, or >16 KiB payload can
// leave github-receiver into Temporal history.

type guardedPayloadCodec struct{}

var _ converter.PayloadCodec = (*guardedPayloadCodec)(nil)

func (c *guardedPayloadCodec) Encode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	if err := validateTemporalPayloads(payloads); err != nil {
		return nil, err
	}
	return payloads, nil
}

func (c *guardedPayloadCodec) Decode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	if err := validateTemporalPayloads(payloads); err != nil {
		return nil, err
	}
	return payloads, nil
}

func newGuardedDataConverter(parent converter.DataConverter) converter.DataConverter {
	if parent == nil {
		parent = converter.GetDefaultDataConverter()
	}
	return converter.NewCodecDataConverter(parent, &guardedPayloadCodec{})
}

func validateTemporalPayloads(payloads []*commonpb.Payload) error {
	var totalBytes int
	for i, p := range payloads {
		if p == nil {
			continue
		}
		n := len(p.GetData())
		if n > maxTemporalPayloadLen {
			return rejectPayloadf("payload[%d] size %d bytes exceeds limit of %d bytes", i, n, maxTemporalPayloadLen)
		}
		totalBytes += n
		if totalBytes > maxTemporalPayloadLen {
			return rejectPayloadf("aggregate payload size %d bytes exceeds limit of %d bytes", totalBytes, maxTemporalPayloadLen)
		}
		if err := inspectTemporalPayload(p.GetData(), i); err != nil {
			return err
		}
	}
	return nil
}

func validateTemporalValues(dc converter.DataConverter, args ...any) error {
	if len(args) == 0 {
		return nil
	}
	if dc == nil {
		dc = converter.GetDefaultDataConverter()
	}
	payloads, err := dc.ToPayloads(args...)
	if err != nil {
		var appErr *temporal.ApplicationError
		if errors.As(err, &appErr) && appErr.Type() == payloadRejectedType {
			return err
		}
		return rejectPayloadf("encode payloads for validation: %v", err)
	}
	if payloads == nil {
		return nil
	}
	return validateTemporalPayloads(payloads.GetPayloads())
}

func inspectTemporalPayload(data []byte, idx int) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil
	}
	var parsed any
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil
	}
	if badPath, badKey, found := findForbiddenPayloadKey(parsed, ""); found {
		return rejectPayloadf("payload[%d] contains forbidden raw content key %q at %s", idx, badKey, badPath)
	}
	return nil
}

func findForbiddenPayloadKey(v any, path string) (string, string, bool) {
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			childPath := k
			if path != "" {
				childPath = path + "." + k
			}
			if _, forbidden := forbiddenPayloadKeys[strings.ToLower(strings.TrimSpace(k))]; forbidden {
				return childPath, k, true
			}
			if p, bk, found := findForbiddenPayloadKey(val, childPath); found {
				return p, bk, true
			}
		}
	case []any:
		for i, elem := range node {
			childPath := fmt.Sprintf("%s[%d]", path, i)
			if p, bk, found := findForbiddenPayloadKey(elem, childPath); found {
				return p, bk, true
			}
		}
	}
	return "", "", false
}

func rejectPayloadf(format string, args ...any) error {
	return temporal.NewNonRetryableApplicationError(fmt.Sprintf(format, args...), payloadRejectedType, nil)
}

type payloadGuardInterceptor struct {
	interceptor.ClientInterceptorBase
	dc converter.DataConverter
}

func newPayloadGuardInterceptor(dc converter.DataConverter) *payloadGuardInterceptor {
	if dc == nil {
		dc = converter.GetDefaultDataConverter()
	}
	return &payloadGuardInterceptor{dc: dc}
}

func (g *payloadGuardInterceptor) InterceptClient(next interceptor.ClientOutboundInterceptor) interceptor.ClientOutboundInterceptor {
	return &guardedClientOutbound{
		ClientOutboundInterceptorBase: interceptor.ClientOutboundInterceptorBase{Next: next},
		dc:                            g.dc,
	}
}

type guardedClientOutbound struct {
	interceptor.ClientOutboundInterceptorBase
	dc converter.DataConverter
}

func (c *guardedClientOutbound) SignalWithStartWorkflow(ctx context.Context, in *interceptor.ClientSignalWithStartWorkflowInput) (client.WorkflowRun, error) {
	if in.SignalArg != nil {
		if err := validateTemporalValues(c.dc, in.SignalArg); err != nil {
			return nil, err
		}
	}
	if err := validateTemporalValues(c.dc, in.Args...); err != nil {
		return nil, err
	}
	return c.Next.SignalWithStartWorkflow(ctx, in)
}

func (c *guardedClientOutbound) SignalWorkflow(ctx context.Context, in *interceptor.ClientSignalWorkflowInput) error {
	if in.Arg != nil {
		if err := validateTemporalValues(c.dc, in.Arg); err != nil {
			return err
		}
	}
	return c.Next.SignalWorkflow(ctx, in)
}
