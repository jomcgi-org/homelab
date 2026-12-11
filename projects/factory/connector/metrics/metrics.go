// Package metrics holds the connector's Prometheus metrics. Every label takes
// values from a fixed set or from configuration, never from run data.
package metrics

import "github.com/prometheus/client_golang/prometheus"

// Metrics is the connector's metric set.
type Metrics struct {
	GuardProbeFailed        prometheus.Gauge
	ActivationVerdicts      *prometheus.CounterVec
	Claims                  *prometheus.CounterVec // agent, outcome
	Sends                   *prometheus.CounterVec // kind, outcome
	Heartbeats              *prometheus.CounterVec // outcome
	Results                 *prometheus.CounterVec // status
	Blocked                 *prometheus.CounterVec // class
	Retries                 *prometheus.CounterVec // class
	Cancellations           *prometheus.CounterVec // reason, state
	Events                  *prometheus.CounterVec // outcome
	DeferredStarted         prometheus.Counter
	Reassignments           prometheus.Counter
	WriterEpoch             prometheus.Gauge
	ToolLessons             *prometheus.CounterVec
	OutboxDue, OutboxOldest *prometheus.GaugeVec
	OutboxFirst             *prometheus.HistogramVec
	ItsaplanUnavailable     *prometheus.GaugeVec
	TickErrors              *prometheus.CounterVec // phase
	HeldRuns                prometheus.Gauge
	// ActivationReleases counts runs that admission started before a
	// blocker's activation finished (HOME-1741).
	ActivationReleases *prometheus.CounterVec // blocker, activation
	OldestHold         prometheus.Gauge

	PullRequests          *prometheus.CounterVec // outcome
	ReviewEvents          *prometheus.CounterVec // kind, disposition
	ReviewRounds          prometheus.Counter
	RebaseRounds          *prometheus.CounterVec // outcome
	SplitRounds           *prometheus.CounterVec // outcome
	IdleRounds            prometheus.Counter
	IdleRetries           prometheus.Counter
	MergeQueue            *prometheus.CounterVec // outcome
	QueueRemovals         *prometheus.CounterVec // reason, action
	QueueParks            prometheus.Counter
	CILogReads            *prometheus.CounterVec // outcome
	GoalReasonReads       *prometheus.CounterVec // outcome
	SessionRecoveries     *prometheus.CounterVec // kind
	SessionDeletesRefused prometheus.Gauge
	SessionsDeleted       *prometheus.CounterVec // reason
	StuckTurns            *prometheus.CounterVec // step
	AutoAttest            *prometheus.CounterVec // outcome
	WorkerWaits           *prometheus.CounterVec // outcome

	CredentialRefusals *prometheus.CounterVec // role, kind

	// Planner runs (HOME-549). Each run adds its counts once, when it
	// finishes; the last-run gauges hold the newest run's counts per schedule.
	PlannerRuns         *prometheus.CounterVec // schedule, outcome
	PlannerProposals    *prometheus.CounterVec // schedule, outcome
	PlannerLastRun      *prometheus.GaugeVec   // schedule, outcome
	PlannerTokens       *prometheus.CounterVec // schedule, direction
	PlannerLastTokens   *prometheus.GaugeVec   // schedule, direction
	PlannerBreakerOpen  *prometheus.GaugeVec   // schedule
	PlannerSessionError *prometheus.CounterVec // step

	// GitHub webhook facts (HOME-1096).
	GitHubFacts prometheus.Counter
	// SessionMerges counts the session merge healer's outcomes (HOME-1572).
	SessionMerges      *prometheus.CounterVec // outcome, reason
	SessionMergeScans  *prometheus.CounterVec // via
	SessionMergesStuck prometheus.Gauge
	// SessionMergesUnclosed counts issues that a merged PR closes and the
	// healer left open past its threshold, stuck or skipped (HOME-1706).
	SessionMergesUnclosed prometheus.Gauge
	// HoldRulings counts the Arbiter's rulings on coder holds by decision
	// and cause (dispatch/hold_arbiter.go).
	HoldRulings    *prometheus.CounterVec // decision, cause
	GitHubWoken    prometheus.Counter
	GitHubEventLag prometheus.Histogram
}

// DispatchSnapshot holds the queue gauges for a single scrape.
type DispatchSnapshot struct {
	OpenWorkItems           *prometheus.GaugeVec
	UnresolvedPRCreates     prometheus.Gauge
	OldestPRCreateTimestamp prometheus.Gauge
	OldestRefusedSend       prometheus.Gauge
	BusyRuns                *prometheus.GaugeVec
	DispatchedRuns          *prometheus.GaugeVec
	RunnableRuns            prometheus.Gauge
	PendingRecoveryHolds    prometheus.Gauge
	GuardCleanupOverdue     prometheus.Gauge
	GuardCleanupPending     prometheus.Gauge
	OldestRecoveryHold      prometheus.Gauge
}

func NewDispatchSnapshot() *DispatchSnapshot {
	return &DispatchSnapshot{
		OpenWorkItems:           prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "factory_connector_open_work_items", Help: "Open work items by wait reason."}, []string{"wait"}),
		UnresolvedPRCreates:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_unresolved_pr_creates", Help: "Review items with an unacknowledged PR create."}),
		OldestPRCreateTimestamp: prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_oldest_pr_create_timestamp_seconds", Help: "Unix timestamp of the oldest unacknowledged review PR create, or zero."}),
		BusyRuns:                prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "factory_connector_busy_runs", Help: "Runs occupying scheduler slots by agent."}, []string{"agent"}),
		DispatchedRuns:          prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "factory_connector_dispatched_runs", Help: "Runs currently dispatched by agent."}, []string{"agent"}),
		RunnableRuns:            prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_runnable_runs", Help: "Queued runs without an admission, work item or grant block."}),
		PendingRecoveryHolds:    prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_recovery_holds_pending", Help: "Recovery holds that wait for a fencing attestation."}),
		GuardCleanupOverdue:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_guarded_push_cleanup_overdue", Help: "Number of unretired guarded push cleanup rows due for retry."}),
		GuardCleanupPending:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_guarded_push_cleanup_pending", Help: "Number of guarded push cleanup rows without retirement evidence."}),
		OldestRecoveryHold:      prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_oldest_recovery_hold_seconds", Help: "Age of the oldest recovery hold that waits for a fencing attestation, or zero."}),
		OldestRefusedSend:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_oldest_refused_send_timestamp_seconds", Help: "Unix timestamp of the first call of the oldest open run attempt whose every call kagent refused, or zero."}),
	}
}

// New registers the metrics with reg; a nil reg leaves them unregistered.
func New(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		GuardProbeFailed:   prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_guarded_push_probe_failed", Help: "Latest post-rollout shared coder probe failed."}),
		ActivationVerdicts: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "factory_connector_activation_verdicts_total", Help: "Recognized verdicts on activation turns completed without a pull request."}, []string{"verdict"}),
		HeldRuns: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_connector_held_runs",
			Help: "Runs waiting for admission (issue brief or dependencies).",
		}),
		ActivationReleases: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_admission_activation_releases_total",
			Help: "Runs admitted while a blocker's delivery had merged and only its Activate follow-up was open, by blocker and follow-up key (HOME-1741).",
		}, []string{"blocker", "activation"}),
		OldestHold: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_connector_oldest_hold_seconds",
			Help: "Age of the oldest current admission hold, zero when none are held.",
		}),
		Claims: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_claims_total",
			Help: "itsaplan claims by agent key and outcome (new, redelivery, duplicate, empty, error).",
		}, []string{"agent", "outcome"}),
		Sends: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_sends_total",
			Help: "kagent sends by kind (initial, continuation) and outcome (accepted, ambiguous, not_accepted, not_found, reissued).",
		}, []string{"kind", "outcome"}),
		Heartbeats: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_heartbeats_total",
			Help: "itsaplan heartbeats by outcome (ok, not_found, error).",
		}, []string{"outcome"}),
		Results: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_results_total",
			Help: "Run results delivered to itsaplan by status.",
		}, []string{"status"}),
		Blocked: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_blocked_total",
			Help: "Work items blocked by error class (credential, quota).",
		}, []string{"class"}),
		Retries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_retries_total",
			Help: "Engineering retry decisions by outcome (sent, exhausted).",
		}, []string{"outcome"}),
		Cancellations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_cancellations_total",
			Help: "kagent cancellations by reason and state (requested, confirmed, withdrawn).",
		}, []string{"reason", "state"}),
		Events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_event_batches_total",
			Help: "itsaplan run event batches by outcome (ok, conflict, not_found, error).",
		}, []string{"outcome"}),
		DeferredStarted: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_deferred_started_total",
			Help: "Deferred issues delegated on or after their UTC start date.",
		}),
		Reassignments: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_reassignments_total",
			Help: "Runs that moved a work item to another agent key.",
		}),
		WriterEpoch: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_connector_writer_epoch",
			Help: "The writer epoch this process holds, 0 when it is not the writer.",
		}),
		ToolLessons:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "factory_connector_tool_lessons_total", Help: "Tool-usage lessons observed by processing stage and reason."}, []string{"stage", "reason"}),
		OutboxDue:    prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "factory_connector_outbox_due", Help: "Eligible due items at the start of the outbox phase."}, []string{"kind"}),
		OutboxOldest: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "factory_connector_outbox_oldest_due_seconds", Help: "Seconds the oldest eligible item has been due."}, []string{"kind"}),
		OutboxFirst:  prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "factory_connector_outbox_first_attempt_seconds", Help: "Seconds from enqueue to first delivery attempt.", Buckets: []float64{1, 5, 15, 30, 60, 120, 180, 240, 300, 600, 1800, 3600}}, []string{"kind"}),
		ItsaplanUnavailable: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_connector_itsaplan_unavailable", Help: "One while a dispatch phase is failing on itsaplan.",
		}, []string{"phase"}),
		TickErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_tick_errors_total",
			Help: "Errors by dispatch phase (heartbeats, deferred, claims, quota, admissions, runs, cancellations, delivery, outbox, sessions, admission_metrics, pool_demand).",
		}, []string{"phase"}),
		PullRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_pull_requests_total",
			Help: "PR syncs after a finished turn by outcome (created, adopted, updated, no_commits).",
		}, []string{"outcome"}),
		ReviewEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_review_events_total",
			Help: "Review events recorded by kind and disposition (acted, stale_head, untrusted, duplicate, round_limit).",
		}, []string{"kind", "disposition"}),
		ReviewRounds: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_review_rounds_total",
			Help: "Review rounds the connector started.",
		}),
		RebaseRounds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_rebase_rounds_total",
			Help: "Rebase round outcomes (started, idle, limited). Limited counts once per work item.",
		}, []string{"outcome"}),
		SplitRounds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_split_rounds_total",
			Help: "Split round outcomes (started, idle, limited) for PRs over the reviewer's size budget. Limited counts once per work item.",
		}, []string{"outcome"}),
		IdleRounds: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_idle_review_rounds_total",
			Help: "Review rounds that closed with the PR still at the head they were asked to change and parked it for new feedback or a person.",
		}),
		IdleRetries: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_idle_round_retries_total",
			Help: "Rounds repeated once in a new session because the previous round on the same head pushed no commit.",
		}),
		CILogReads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_ci_log_reads_total",
			Help: "CI invocation log reads for revision prompts by outcome (ok, or the failure class).",
		}, []string{"outcome"}),
		GoalReasonReads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_goal_reason_reads_total",
			Help: "Reads of the reviewer's goal check reasons for revision rounds by outcome (ok, none, other_issue, error).",
		}, []string{"outcome"}),
		MergeQueue: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_merge_queue_total",
			Help: "Merge queue outcomes (enqueued, enqueue_error, ejected, merged).",
		}, []string{"outcome"}),
		QueueRemovals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_merge_queue_removals_total",
			Help: "Merge queue removals by GitHub reason and the connector's action (requeued, rebase_round, review_round, capped, round_limit, held). capped and round_limit need a person.",
		}, []string{"reason", "action"}),
		QueueParks: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_merge_queue_parks_total",
			Help: "Rounds that ended without a new commit on a head the merge queue removed, or that conflicts, so the PR needs a person.",
		}),
		SessionRecoveries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_session_recoveries_total",
			Help: "kagent session recoveries by kind (revert, replace).",
		}, []string{"kind"}),
		SessionDeletesRefused: prometheus.NewGauge(prometheus.GaugeOpts{Name: "factory_connector_session_deletes_refused", Help: "Sessions whose deletion has been refused for over one hour."}),
		SessionsDeleted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_sessions_deleted_total",
			Help: "kagent sessions the connector deleted by reason: its work item is done, stopped or waited in review, or it was replaced.",
		}, []string{"reason"}),
		StuckTurns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_stuck_turns_total",
			Help: "Steps that free a turn past its liveness lease (HOME-141): lease, not_started, force_delete, " +
				"refused, revert, deleted.",
		}, []string{"step"}),
		AutoAttest: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_recovery_auto_attest_total",
			Help: "Automatic fencing checks of recovery holds by outcome (HOME-1557): attested, delete_requested, unproven, error, gave_up.",
		}, []string{"outcome"}),
		WorkerWaits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_worker_waits_total",
			Help: "Send decisions against a pool's free workers by outcome: ready, waiting (send held), timeout (sent after the wait bound) and unknown (no fresh reading; sent).",
		}, []string{"outcome"}),
		CredentialRefusals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_credential_refusals_total",
			Help: "itsaplan 401 and 403 answers by key role (agent, coordinator) and kind: an outbox kind " +
				"(result, comment, issue_done, deferred_start), a lookup (admission, replacement, brief, issue_check, run_check, deferred_poll) or a runner call " +
				"(claim, heartbeat, events).",
		}, []string{"role", "kind"}),
		PlannerRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_planner_runs_total",
			Help: "Planner runs by schedule and outcome: admitted, refused, completed, failed.",
		}, []string{"schedule", "outcome"}),
		PlannerProposals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_planner_proposals_total",
			Help: "Proposals of finished planner runs by schedule and outcome: created (reserved), delegated, joe, backlog, dropped, deduplicated.",
		}, []string{"schedule", "outcome"}),
		PlannerLastRun: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_connector_planner_last_run_proposals",
			Help: "The newest finished planner run's proposal counts, by the same outcomes.",
		}, []string{"schedule", "outcome"}),
		PlannerTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_planner_tokens_total",
			Help: "Tokens the broker measured for finished planner sessions, by direction (input, output). A run with no measured usage adds nothing.",
		}, []string{"schedule", "direction"}),
		PlannerLastTokens: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_connector_planner_last_run_tokens",
			Help: "The newest finished planner run's measured tokens, by direction.",
		}, []string{"schedule", "direction"}),
		PlannerBreakerOpen: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "factory_connector_planner_breaker_open",
			Help: "1 while an enabled planner schedule's breaker is tripped (low-yield score of four), else 0.",
		}, []string{"schedule"}),
		PlannerSessionError: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_planner_step_errors_total",
			Help: "Planner runtime step failures by step: claim, session, send, read, report, delete.",
		}, []string{"step"}),
		GitHubFacts: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_github_facts_total",
			Help: "GitHub webhook facts the connector read above its checkpoint.",
		}),
		SessionMerges: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_session_merges_total",
			Help: "Issues that merged session PRs close, by outcome (done, followup, skipped, error) and, for skipped, reason (HOME-1572).",
		}, []string{"outcome", "reason"}),
		SessionMergeScans: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_session_merge_scans_total",
			Help: "Session merge scans by trigger: start, periodic or webhook (HOME-1572).",
		}, []string{"via"}),
		SessionMergesStuck: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_connector_session_merges_stuck",
			Help: "Issues that a merged session PR closes and that the healer has not closed or skipped past its stuck threshold (HOME-1572).",
		}),
		SessionMergesUnclosed: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "factory_connector_session_merges_unclosed",
			Help: "Issues that a merged session PR closes and that are still open past the stuck threshold: stuck, or skipped as human_owned or factory_active in the last 24 h with no later status change (HOME-1706).",
		}),
		HoldRulings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "factory_connector_hold_rulings_total",
			Help: "Rulings on coder holds by decision (relax, narrow, escalate) and cause (arbiter, a hard limit, unavailable or invalid).",
		}, []string{"decision", "cause"}),
		GitHubWoken: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "factory_connector_github_prs_woken_total",
			Help: "Owned PRs that GitHub webhook facts made due for a poll.",
		}),
		GitHubEventLag: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "factory_connector_github_event_lag_seconds",
			Help:    "Time from the receiver's commit of a GitHub fact to the connector tick that made its PR due.",
			Buckets: []float64{0.25, 0.5, 1, 2, 5, 10, 30, 60, 120, 300, 600},
		}),
	}
	for _, o := range []string{"attested", "delete_requested", "unproven", "error", "gave_up"} {
		m.AutoAttest.WithLabelValues(o)
	}
	for _, o := range []string{"done", "followup", "error"} {
		m.SessionMerges.WithLabelValues(o, "")
	}
	for _, d := range []string{"relax", "narrow", "escalate"} {
		m.HoldRulings.WithLabelValues(d, "arbiter")
	}
	for _, v := range []string{"start", "periodic", "webhook"} {
		m.SessionMergeScans.WithLabelValues(v)
	}
	// Establish the counter baseline before the first successful dispatch.
	m.Sends.WithLabelValues("initial", "accepted")
	m.Sends.WithLabelValues("continuation", "accepted")
	// Create the needs-person removal series at zero, so increase() sees the
	// first capped or round_limit removal after a restart and the alert fires.
	for _, reason := range []string{"failed_checks", "merge_conflict", "invalid_merge_commit", "manual", "merged", "unread", "other"} {
		for _, action := range []string{"capped", "round_limit"} {
			m.QueueRemovals.WithLabelValues(reason, action)
		}
	}
	if reg != nil {
		reg.MustRegister(m.GuardProbeFailed, m.PlannerRuns, m.PlannerProposals, m.PlannerLastRun, m.PlannerTokens, m.PlannerLastTokens, m.PlannerBreakerOpen, m.PlannerSessionError, m.Claims, m.Sends, m.Heartbeats, m.Results, m.Blocked, m.Retries,
			m.DeferredStarted, m.Cancellations, m.Events, m.Reassignments, m.WriterEpoch, m.ToolLessons, m.OutboxDue, m.OutboxOldest, m.OutboxFirst, m.ItsaplanUnavailable, m.TickErrors,
			m.ActivationVerdicts, m.PullRequests, m.ReviewEvents, m.ReviewRounds, m.RebaseRounds, m.SplitRounds, m.IdleRounds, m.IdleRetries, m.MergeQueue, m.QueueRemovals, m.QueueParks, m.CILogReads, m.GoalReasonReads, m.SessionRecoveries, m.SessionsDeleted, m.SessionDeletesRefused, m.StuckTurns, m.AutoAttest, m.WorkerWaits, m.CredentialRefusals,
			m.HeldRuns, m.ActivationReleases, m.OldestHold, m.GitHubFacts, m.GitHubWoken, m.GitHubEventLag,
			m.SessionMerges, m.SessionMergeScans, m.SessionMergesStuck, m.SessionMergesUnclosed, m.HoldRulings)
	}
	return m
}
