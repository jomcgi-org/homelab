package clusterop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The incidents that the responder detects.
const (
	IncidentOOMKill       = "oom-kill"
	IncidentDiskPressure  = "disk-pressure"
	IncidentStuckPVC      = "stuck-pvc"
	IncidentShedding      = "repeated-shedding"
	IncidentPipelineStall = "pipeline-stall"
)

// Incidents lists them in the order in which the responder files them.
var Incidents = []string{IncidentPipelineStall, IncidentDiskPressure, IncidentShedding, IncidentStuckPVC, IncidentOOMKill}

// Action is what the responder does about an incident.
type Action string

const (
	// ActionRemediate files an issue for a coding agent. Its pull request gets a
	// review as any other.
	ActionRemediate Action = "remediate"
	// ActionEscalate files a needs-human issue with choices for Joe.
	ActionEscalate Action = "escalate"
)

// IncidentReport is one detected incident.
type IncidentReport struct {
	Trigger string
	// Subject is the workload, node, claim or stage. With the trigger, it names
	// the incident, so it must not change while the incident lasts.
	Subject  string
	Action   Action
	Evidence []string
	// Options are the choices of an escalation.
	Options []string
}

// Key names the incident in the tracker.
func (r IncidentReport) Key() string { return r.Trigger + "/" + r.Subject }

const (
	// StallAfter is how long the pipeline may make no progress.
	StallAfter = 15 * time.Minute
	// stallInTurn is the same while a coder or a reviewer turn runs. A turn is one
	// long activity, and its end is its only progress.
	stallInTurn = time.Hour
	// stallLookback bounds the search for the last progress.
	stallLookback = 6 * time.Hour

	shedEpisodes = 3
	ksm          = `job="kube-state-metrics"`
	podOwner     = `max by (namespace, pod, created_by_kind, created_by_name) (kube_pod_info)`
	temporal     = `job="temporal-server",exported_namespace="factory"`
	// stageEnds are the activities that move an item to its next stage. A poll,
	// such as CheckDeliveryStatus, PrepareReview or InspectFeature, succeeds all
	// the time and moves nothing. VerifyAndPublishReview also runs for a refresh
	// of the gates, so the end of its turn counts in its place.
	stageEnds = `activity_success{` + temporal + `,workflowType=~"WorkItemWorkflow|FeatureWorkflow|PRReviewWorkflow",activityType=~"` +
		`ActivateGrant|AwaitTurnCommit|EvaluatePrePushReview|PublishVerifiedBundle|RunCandidateCI|EnqueuePullRequest|RecordOutcome"}`
	itemEnds = `workflow_success{` + temporal + `,workflowType=~"WorkItemWorkflow|FeatureWorkflow"}`
	backlog  = `approximate_backlog_count{` + temporal + `,task_type="Activity",taskqueue=~"(author|reviewer|review)_(runner|apply)"`
)

// StageActivities are the names in stageEnds.
var StageActivities = strings.Split(stageEnds[strings.LastIndex(stageEnds, `=~"`)+3:len(stageEnds)-2], "|")

// The queries of the responder. Each one is empty when there is no incident. Each
// one that holds a duration needs a sample at both ends of it, so a new series or
// a gap in the scrapes proves nothing. The responder keeps no state for them.
const (
	// As ContainerOOMKilled (container-memory.yml): the last state of a container
	// that started again, or the final state of a pod that does not.
	queryOOMKills = `(
  (time() - kube_pod_container_status_last_terminated_timestamp{` + ksm + `}
    and on (namespace, pod, container) kube_pod_container_status_last_terminated_reason{` + ksm + `,reason="OOMKilled"} == 1)
  or
  ((kube_pod_container_status_terminated_reason{` + ksm + `,reason="OOMKilled"} == 1)
    * on (namespace, pod) group_left () max by (namespace, pod) (time() - kube_pod_completion_time{` + ksm + `}))
) < 3600`
	queryOOMOwners = `max by (namespace, pod, container, created_by_kind, created_by_name) ((` + queryOOMKills + `) * on (namespace, pod) group_left (created_by_kind, created_by_name) ` + podOwner + `)`

	nodeDisk          = `kube_node_status_condition{condition="DiskPressure",status="true"}`
	queryDiskPressure = `max by (node) ((min_over_time(` + nodeDisk + `[5m]) == 1) and (` + nodeDisk + ` == 1) and (` + nodeDisk + ` offset 5m == 1))`
	// A claim that no pod uses waits for its first consumer, so it is not stuck.
	pendingClaim  = `kube_persistentvolumeclaim_status_phase{phase="Pending"}`
	queryStuckPVC = `max by (namespace, persistentvolumeclaim) ((min_over_time(` + pendingClaim + `[10m]) == 1) and (` + pendingClaim + ` == 1) and (` + pendingClaim + ` offset 10m == 1)) ` +
		`and on (namespace, persistentvolumeclaim) max by (namespace, persistentvolumeclaim) (kube_pod_spec_volumes_persistentvolumeclaims_info)`
	// Level 2 stops Tier 4.
	queryLongShedding = `(min_over_time(cluster_pressure_level[15m]) >= 2) and on () (cluster_pressure_level >= 2) and on () (cluster_pressure_level offset 15m >= 2)`
	// An episode is a step to level 2, which stops Tier 4. Level 1 stops only
	// Tier 5, which is there to give way. No metric counts the pods of Tier 3 that
	// the scheduler evicts, so Tier 3 shows only in the long episodes.
	queryShedEpisodes = `sum_over_time(((cluster_pressure_level >= bool 2) * (cluster_pressure_level offset 1m < bool 2))[1h:1m]) >= 3`

	// A counter that starts with its first event shows no increase, so a new
	// series counts with its value. Without any progress in the range, the result
	// is the whole Unix time.
	stageSteps      = `(sum(increase(` + stageEnds + `[3m])) or vector(0)) + (sum(` + stageEnds + ` unless ` + stageEnds + ` offset 3m) or vector(0)) + (sum(increase(` + itemEnds + `[3m])) or vector(0))`
	queryNoProgress = `time() - max_over_time((time() * ((` + stageSteps + `) > bool 0))[6h:1m])`
	// The passes of the factory end activities all the time, so without a series
	// the data is missing, and not the progress.
	queryTelemetry = `count(activity_success{` + temporal + `}) > 0`
	// Only the turns that stageEnds follows. A planner or an evaluator says
	// nothing about the delivery.
	queryTurns = `sum(max by (pool) (factory_worker_pool_demand{source="actors",pool=~"(coder|reviewer)-v2.*"}))`
	// The pause of an empty quota has alerts of its own. One provider with quota
	// is enough for progress.
	queryQuotaOut = `min(max by (provider) (factory_broker_quota_exhausted)) == 1`
	// Tasks wait in a queue, and no task of it ends: no worker takes them.
	queryBacklog = `((min_over_time(sum by (taskqueue) (` + backlog + `})[15m:1m]) > 0) and (sum by (taskqueue) (` + backlog + `}) > 0) and (sum by (taskqueue) (` + backlog + `} offset 15m) > 0)) ` +
		`unless on (taskqueue) (sum by (taskqueue) (increase(activity_success{` + temporal + `}[15m])) > 0)`
)

// Detector finds the incidents of the cluster.
type Detector struct {
	Querier Querier
	// ActiveWork names some open work that the factory itself must move: an item,
	// also before its admission, a feature or a review. It is empty when the open
	// work is newer than the age, or waits for a person or for CI.
	ActiveWork func(ctx context.Context, age time.Duration) (string, error)
}

// Detection is the result of one look at the cluster.
type Detection struct {
	Reports []IncidentReport
	// Stall is how long the pipeline has made no progress with open work. It is
	// zero without a stall.
	Stall time.Duration
	// StallUnknown says that the data for Stall is missing.
	StallUnknown bool
}

// stallChoices are for a person, because a stopped pipeline repairs nothing.
var stallChoices = []string{
	"Start a guided session that finds the stopped stage and repairs it." + recommended,
	"Restart the author and review workers, and look again after 15 minutes.",
	"Stop new factory work until the cause is known.",
}

// Detect returns the incidents that it can prove. An error names the sources that
// failed, and the reports of the other sources are still good.
func (d Detector) Detect(ctx context.Context) (Detection, error) {
	r := &reader{q: d.Querier}
	var out Detection
	now := readPressure(ctx, r)
	giveWay := func(sources []Constraint) []string {
		return TradeOff(now.Candidates, sources, "Keep all workloads, and accept that new delivery waits while the cluster is full.")
	}

	// More memory for a container needs a cluster that has some.
	kills := map[string]*IncidentReport{}
	for _, s := range r.read(ctx, "OOM kills", queryOOMOwners) {
		owner := cmp.Or(ownerName(s.Labels["created_by_kind"], s.Labels["created_by_name"]), s.Labels["pod"])
		subject := fmt.Sprintf("%s/%s/%s", s.Labels["namespace"], owner, s.Labels["container"])
		if kills[subject] == nil {
			kills[subject] = &IncidentReport{Trigger: IncidentOOMKill, Subject: subject, Action: ActionRemediate}
		}
		k := kills[subject]
		k.Evidence = append(k.Evidence, fmt.Sprintf("Container %s of pod %s/%s was OOMKilled in the last hour.", s.Labels["container"], s.Labels["namespace"], s.Labels["pod"]))
	}
	for _, k := range kills {
		if now.Level >= 1 {
			k.Action, k.Options = ActionEscalate, giveWay(now.Sources)
			k.Evidence = append(k.Evidence, fmt.Sprintf("The cluster pressure level is %d, so a higher memory limit has no room.", now.Level))
		}
		out.Reports = append(out.Reports, *k)
	}
	// DiskPressure sets level 2, which stops new delivery. No coding agent would
	// start the repair.
	for _, s := range r.read(ctx, "DiskPressure", queryDiskPressure) {
		out.Reports = append(out.Reports, IncidentReport{
			Trigger: IncidentDiskPressure, Subject: s.Labels["node"], Action: ActionEscalate,
			Evidence: []string{fmt.Sprintf("Node %s has reported DiskPressure for 5 minutes or longer. New delivery waits until it ends.", s.Labels["node"])},
			Options:  giveWay([]Constraint{{Resource: ResourceDisk, Node: s.Labels["node"]}}),
		})
	}
	for _, s := range r.read(ctx, "pending claims", queryStuckPVC) {
		claim := s.Labels["namespace"] + "/" + s.Labels["persistentvolumeclaim"]
		out.Reports = append(out.Reports, IncidentReport{
			Trigger: IncidentStuckPVC, Subject: claim, Action: ActionRemediate,
			Evidence: []string{fmt.Sprintf("PersistentVolumeClaim %s has been Pending for 10 minutes or longer, and a pod uses it.", claim)},
		})
	}

	var shed []string
	if len(r.read(ctx, "long shedding", queryLongShedding)) > 0 {
		shed = append(shed, "The cluster has shed Tier 4 (level 2) for 15 minutes or longer.")
	}
	for _, s := range r.read(ctx, "shed episodes", queryShedEpisodes) {
		shed = append(shed, fmt.Sprintf("The cluster began to shed Tier 4 (level 2) %.0f times in the last hour. The limit is %d.", s.Value, shedEpisodes-1))
	}
	if len(shed) > 0 {
		out.Reports = append(out.Reports, IncidentReport{
			Trigger: IncidentShedding, Subject: "cluster", Action: ActionEscalate,
			Evidence: append(shed, fmt.Sprintf("The cluster pressure level is %d now.", now.Level)),
			Options:  giveWay(now.Sources),
		})
	}

	evidence, age, err := d.stall(ctx, r, now.Level)
	if age > 0 {
		out.Reports = append(out.Reports, IncidentReport{
			Trigger: IncidentPipelineStall, Subject: "factory", Action: ActionEscalate, Evidence: evidence, Options: slices.Clone(stallChoices),
		})
	}
	out.Stall, out.StallUnknown = age, err != nil
	slices.SortFunc(out.Reports, func(a, b IncidentReport) int {
		return cmp.Or(cmp.Compare(slices.Index(Incidents, a.Trigger), slices.Index(Incidents, b.Trigger)), strings.Compare(a.Subject, b.Subject))
	})
	return out, errors.Join(append(r.errs, err)...)
}

// stall finds a pipeline that makes no progress, with the evidence. The age is
// zero without a stall. An error says that the data does not prove a healthy
// pipeline.
func (d Detector) stall(ctx context.Context, r *reader, level int) (evidence []string, age time.Duration, err error) {
	failed := len(r.errs)
	for _, s := range r.read(ctx, "task backlog", queryBacklog) {
		evidence = append(evidence, fmt.Sprintf("Tasks have waited in the queue %s for 15 minutes or longer, and none of them ended.", s.Labels["taskqueue"]))
		age = StallAfter
	}
	open, idle, err := d.idle(ctx, r, level)
	if idle > 0 {
		evidence = append(evidence, fmt.Sprintf("No work item, feature or review has ended a stage for %.0f minutes. The limit is %.0f minutes, and polls do not count. Work is open: %s.", idle.Minutes(), StallAfter.Minutes(), open))
		age = max(age, idle)
	}
	if err == nil && len(r.errs) > failed {
		err = errors.New("pipeline stall: a query failed")
	}
	return evidence, age, err
}

// idle is the time since the last end of a stage, with some work that is open. It
// is zero when that is no stall: the time is short, no work is open, or the
// factory pauses on purpose.
func (d Detector) idle(ctx context.Context, r *reader, level int) (open string, age time.Duration, err error) {
	last := r.must(ctx, "last progress", queryNoProgress)
	if telemetry := r.must(ctx, "activity counts", queryTelemetry); len(last) == 0 || len(telemetry) == 0 {
		return "", 0, errors.New("pipeline stall: Prometheus has no progress data")
	}
	age = stallLookback
	if s := last[0].Value; s < stallLookback.Seconds() {
		age = time.Duration(max(s, 0) * float64(time.Second))
	}
	if age <= StallAfter || level >= 2 {
		return "", 0, nil
	}
	turns := 0.0
	for _, s := range r.read(ctx, "running turns", queryTurns) {
		turns = s.Value
	}
	if len(r.read(ctx, "model quota", queryQuotaOut)) > 0 || turns > 0 && age <= stallInTurn {
		return "", 0, nil
	}
	if d.ActiveWork == nil {
		return "", 0, errors.New("pipeline stall: no list of the open work")
	}
	open, err = d.ActiveWork(ctx, StallAfter)
	if err != nil {
		return "", 0, fmt.Errorf("list the open work: %w", err)
	}
	if open == "" {
		return "", 0, nil
	}
	return open, age, nil
}
