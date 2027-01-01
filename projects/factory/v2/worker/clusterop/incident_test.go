package clusterop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/activities"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/author"
)

// progress is a pipeline that ended its last stage so many seconds ago.
func progress(age float64, more map[string][]Sample) map[string][]Sample {
	out := map[string][]Sample{queryNoProgress: {sample(age)}, queryTelemetry: {sample(40)}}
	for query, rows := range more {
		out[query] = rows
	}
	return out
}

func TestDetector(t *testing.T) {
	oom := sample(1, "namespace", "apps", "pod", "web-5d9c7b6f4d-abcde", "container", "web", "created_by_kind", "ReplicaSet", "created_by_name", "web-5d9c7b6f4d")
	const wi = "wi/homelab/HOME/HOME-1"
	for _, tc := range []struct {
		name  string
		level float64
		rows  map[string][]Sample
		open  string
		want  string // the key and the action of each report
		stall time.Duration
	}{
		{name: "healthy", open: wi, rows: progress(60, nil)},
		{name: "OOM kill", rows: progress(60, map[string][]Sample{queryOOMOwners: {oom, oom}}), want: "oom-kill/apps/web/web remediate"},
		{name: "OOM kill without room", level: 1, rows: progress(60, map[string][]Sample{queryOOMOwners: {oom}}), want: "oom-kill/apps/web/web escalate"},
		{name: "DiskPressure", level: 2, rows: progress(60, map[string][]Sample{queryDiskPressure: {sample(1, "node", "a")}}), want: "disk-pressure/a escalate"},
		{name: "claim", rows: progress(60, map[string][]Sample{queryStuckPVC: {sample(1, "namespace", "apps", "persistentvolumeclaim", "data")}}), want: "stuck-pvc/apps/data remediate"},
		{name: "long shedding", level: 2, rows: progress(60, map[string][]Sample{queryLongShedding: {sample(2)}}), want: "repeated-shedding/cluster escalate"},
		{name: "repeated shedding", rows: progress(60, map[string][]Sample{queryShedEpisodes: {sample(3)}}), want: "repeated-shedding/cluster escalate"},
		{name: "stall", open: wi, rows: progress(1200, nil), want: "pipeline-stall/factory escalate", stall: 20 * time.Minute},
		{name: "stall of a review", open: "pr-review/o/r/7", rows: progress(1200, nil), want: "pipeline-stall/factory escalate", stall: 20 * time.Minute},
		{name: "no progress at all", open: wi, rows: progress(1.8e9, nil), want: "pipeline-stall/factory escalate", stall: stallLookback},
		{name: "15 minutes are no stall", open: wi, rows: progress(900, nil)},
		{name: "no open work", rows: progress(1200, nil)},
		{name: "a turn runs", open: wi, rows: progress(1200, map[string][]Sample{queryTurns: {sample(1)}})},
		{name: "no turn runs", open: wi, rows: progress(1200, map[string][]Sample{queryTurns: {sample(0)}}), want: "pipeline-stall/factory escalate", stall: 20 * time.Minute},
		{name: "a turn hangs", open: wi, rows: progress(3700, map[string][]Sample{queryTurns: {sample(1)}}), want: "pipeline-stall/factory escalate", stall: 3700 * time.Second},
		{name: "no quota", open: wi, rows: progress(1200, map[string][]Sample{queryQuotaOut: {sample(1)}})},
		{name: "the factory sheds", level: 2, open: wi, rows: progress(1200, nil)},
		{name: "backlog", rows: progress(60, map[string][]Sample{queryBacklog: {sample(4, "taskqueue", "review_apply")}}), want: "pipeline-stall/factory escalate", stall: StallAfter},
		{name: "backlog while the factory sheds", level: 2, rows: progress(1200, map[string][]Sample{queryBacklog: {sample(4, "taskqueue", "author_apply")}}), want: "pipeline-stall/factory escalate", stall: StallAfter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := cluster(.5, tc.level)
			for query, rows := range tc.rows {
				q.rows[query] = rows
			}
			got, err := Detector{Querier: q, ActiveWork: func(_ context.Context, age time.Duration) (string, error) {
				if age != StallAfter {
					t.Errorf("looked for work of %v", age)
				}
				return tc.open, nil
			}}.Detect(t.Context())
			if err != nil || got.StallUnknown {
				t.Fatal(err)
			}
			var keys []string
			for _, r := range got.Reports {
				keys = append(keys, r.Key()+" "+string(r.Action))
				escalates := len(r.Options) >= 2 && len(r.Options) <= 4 && strings.HasSuffix(r.Options[0], recommended)
				if len(r.Evidence) == 0 || (r.Action == ActionEscalate) != escalates {
					t.Errorf("got %+v", r)
				}
				if r.Trigger == IncidentDiskPressure && !strings.Contains(strings.Join(r.Options, " "), "apps/photos") {
					t.Errorf("the choices are not about the disk of the node: %q", r.Options)
				}
			}
			if strings.Join(keys, ",") != tc.want || got.Stall != tc.stall {
				t.Errorf("got %v and a stall of %v, want %q and %v", keys, got.Stall, tc.want, tc.stall)
			}
		})
	}
}

// Without data, nobody knows that the pipeline is healthy.
func TestMissingProgressIsNotHealthy(t *testing.T) {
	for _, query := range []string{queryNoProgress, queryTelemetry} {
		for _, fails := range []bool{false, true} {
			q := cluster(.5, 0)
			for name, rows := range progress(60, nil) {
				q.rows[name] = rows
			}
			delete(q.rows, query)
			q.fails[query] = fails
			got, err := Detector{Querier: q}.Detect(t.Context())
			if err == nil || !got.StallUnknown || got.Stall != 0 {
				t.Errorf("%s: got %+v, %v", query, got, err)
			}
		}
	}
}

func TestDetectorKeepsTheGoodSources(t *testing.T) {
	q := cluster(.5, 0)
	for query, rows := range progress(1200, map[string][]Sample{queryDiskPressure: {sample(1, "node", "a")}}) {
		q.rows[query] = rows
	}
	q.fails[queryOOMOwners] = true
	got, err := Detector{Querier: q, ActiveWork: func(context.Context, time.Duration) (string, error) { return "", errors.New("no Temporal") }}.Detect(t.Context())
	if len(got.Reports) != 1 || !got.StallUnknown || err == nil || !strings.Contains(err.Error(), "OOM kills") || !strings.Contains(err.Error(), "no Temporal") {
		t.Errorf("got %+v, %v", got, err)
	}
}

// Each name must be an activity of the workflows, and none of them a poll.
func TestStageActivities(t *testing.T) {
	known := map[string]bool{}
	for _, acts := range []any{&activities.RunnerActivities{}, &author.AuthorApplyActivities{}} {
		for m := range reflect.TypeOf(acts).Methods() {
			known[m.Name] = true
		}
	}
	for _, name := range StageActivities {
		if !known[name] {
			t.Errorf("no activity %q", name)
		}
	}
	for _, poll := range []string{"CheckDeliveryStatus", "CheckBlockerAdmission", "PrepareReview", "VerifyAndPublishReview"} {
		if slices.Contains(StageActivities, poll) {
			t.Errorf("%s is a poll", poll)
		}
	}
}

// The queries run in promtool on series that show each incident and its opposite.
func TestIncidentQueries(t *testing.T) {
	tool := os.Getenv("PROMTOOL")
	if tool == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("bazel.toml must give this test PROMTOOL")
		}
		var err error
		if tool, err = exec.LookPath("promtool"); err != nil {
			t.Skip("Bazel supplies promtool")
		}
	}
	if !filepath.IsAbs(tool) && os.Getenv("TEST_SRCDIR") != "" {
		tool = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE"), tool)
	}
	const (
		pod     = `namespace="n",pod="p"`
		claim   = `namespace="n",persistentvolumeclaim="c"`
		server  = `job="temporal-server",exported_namespace="factory"`
		backlog = `approximate_backlog_count{` + server + `,task_type="Activity",taskqueue="author_apply"}`
	)
	ends := func(activity string) string {
		return `activity_success{` + server + `,workflowType="WorkItemWorkflow",activityType="` + activity + `",taskqueue="author_apply"}`
	}
	info := [2]string{`kube_pod_info{` + pod + `,created_by_kind="ReplicaSet",created_by_name="r"}`, "1x120"}
	var suite strings.Builder
	suite.WriteString("evaluation_interval: 1m\ntests:\n")
	check := func(name, query string, samples int, series ...[2]string) {
		fmt.Fprintf(&suite, "- name: %q\n  interval: 1m\n  input_series:\n", name)
		for _, s := range series {
			fmt.Fprintf(&suite, "    - {series: '%s', values: '%s'}\n", s[0], s[1])
		}
		fmt.Fprintf(&suite, "  promql_expr_test:\n    - expr: %q\n      eval_time: 2h\n", `count(`+query+`) or vector(0)`)
		fmt.Fprintf(&suite, "      exp_samples: [{labels: '{}', value: %d}]\n", samples)
	}
	last := `kube_pod_container_status_last_terminated_reason{` + ksm + `,` + pod + `,container="k",reason="OOMKilled"}`
	at := `kube_pod_container_status_last_terminated_timestamp{` + ksm + `,` + pod + `,container="k"}`
	ended := `kube_pod_container_status_terminated_reason{` + ksm + `,` + pod + `,container="k",reason="OOMKilled"}`
	completed := `kube_pod_completion_time{` + ksm + `,` + pod + `}`
	check("a kill 10 minutes ago", queryOOMOwners, 1, info, [2]string{last, "1x120"}, [2]string{at, "6600x120"})
	check("a kill 90 minutes ago", queryOOMOwners, 0, info, [2]string{last, "1x120"}, [2]string{at, "1800x120"})
	check("an old kill after a gap in the scrapes", queryOOMOwners, 0, info, [2]string{last, "1x40 _x70 1x10"}, [2]string{at, "1800x40 _x70 1800x10"})
	check("a Job ended 20 minutes ago", queryOOMOwners, 1, info, [2]string{ended, "_x100 1x20"}, [2]string{completed, "_x100 6000x20"})
	check("a Job ended long ago", queryOOMOwners, 0, info, [2]string{ended, "1x120"}, [2]string{completed, "600x120"})
	check("an old Job after a gap in the scrapes", queryOOMOwners, 0, info, [2]string{ended, "1x40 _x70 1x10"}, [2]string{completed, "600x40 _x70 600x10"})

	disk := `kube_node_status_condition{node="a",condition="DiskPressure",status="true"}`
	check("DiskPressure", queryDiskPressure, 1, [2]string{disk, "0x100 1x20"})
	check("a short DiskPressure", queryDiskPressure, 0, [2]string{disk, "0x118 1x2"})
	check("the first sample of a node", queryDiskPressure, 0, [2]string{disk, "_x119 1"})
	check("DiskPressure after a gap in the scrapes", queryDiskPressure, 0, [2]string{disk, "1x80 _x37 1x3"})
	check("DiskPressure that ended", queryDiskPressure, 0, [2]string{disk, "1x119 0"})

	phase, used := `kube_persistentvolumeclaim_status_phase{`+claim+`,phase="Pending"}`, [2]string{`kube_pod_spec_volumes_persistentvolumeclaims_info{` + claim + `,pod="p"}`, "1x120"}
	check("a stuck claim", queryStuckPVC, 1, used, [2]string{phase, "0x100 1x20"})
	check("a new claim", queryStuckPVC, 0, used, [2]string{phase, "_x115 1x5"})
	check("the first sample of a claim", queryStuckPVC, 0, used, [2]string{phase, "_x119 1"})
	check("a claim without a pod", queryStuckPVC, 0, [2]string{phase, "1x120"})

	level := func(values string) [2]string { return [2]string{"cluster_pressure_level", values} }
	check("long shedding", queryLongShedding, 1, level("0x100 2x20"))
	check("shedding for 10 minutes", queryLongShedding, 0, level("0x110 2x10"))
	check("the first sample of the level", queryLongShedding, 0, level("_x119 2"))
	check("a level after a gap in the scrapes", queryLongShedding, 0, level("2x80 _x35 2x5"))
	check("shedding of Tier 5 only", queryLongShedding, 0, level("1x120"))
	check("level 1 and 2 in turn", queryShedEpisodes, 1, level("1x70 2x5 1x5 2x5 1x5 2x5 1x25"))
	check("level 0 and 1 in turn", queryShedEpisodes, 0, level("0x70 1x5 0x5 1x5 0x5 1x5 0x25"))
	check("level 0 and 2 in turn", queryShedEpisodes, 1, level("0x70 2x5 0x5 2x5 0x5 2x5 0x25"))
	check("two episodes", queryShedEpisodes, 0, level("1x70 2x5 1x5 2x5 1x35"))
	check("level 2 all the time", queryShedEpisodes, 0, level("2x120"))

	stalled, moves := queryNoProgress+" > 900", queryNoProgress+" < 300"
	poll := [2]string{ends("CheckDeliveryStatus"), "0+4x120"}
	check("20 minutes of polls", stalled, 1, poll, [2]string{ends("RecordOutcome"), "0+1x100 100x20"})
	check("only polls", stalled, 1, poll)
	check("the telemetry of the polls", queryTelemetry, 1, poll)
	check("no telemetry", queryTelemetry, 0)
	check("a stage ends now", moves, 1, poll, [2]string{ends("AwaitTurnCommit"), "5x119 6"})
	check("the first end of a stage", moves, 1, poll, [2]string{ends("EnqueuePullRequest"), "_x119 1"})
	check("an item ends now", moves, 1, poll, [2]string{`workflow_success{` + server + `,workflowType="WorkItemWorkflow"}`, "5x119 6"})
	check("a pass ends now", stalled, 1, poll, [2]string{`workflow_success{` + server + `,workflowType="ScheduledPassWorkflow"}`, "5x119 6"})

	actors := func(pool string) [2]string {
		return [2]string{`factory_worker_pool_demand{source="actors",pool="` + pool + `"}`, "1x120"}
	}
	check("a planner is no turn of the delivery", queryTurns, 0, actors("planner-v2"), actors("evaluator-v2"))
	check("a coder is one", queryTurns+" == 1", 1, actors("planner-v2"), actors("coder-v2-systrap"))
	quota := func(provider, values string) [2]string {
		return [2]string{`factory_broker_quota_exhausted{provider="` + provider + `"}`, values}
	}
	check("one provider has quota", queryQuotaOut, 0, quota("claude", "1x120"), quota("codex", "0x120"))
	check("no provider has quota", queryQuotaOut, 1, quota("claude", "1x120"), quota("codex", "1x120"))

	idle := [2]string{ends("RecordOutcome"), "5x120"}
	check("a backlog without an end", queryBacklog, 1, idle, [2]string{backlog, "0x90 3x30"})
	check("a backlog that moves", queryBacklog, 0, [2]string{ends("RecordOutcome"), "0+1x120"}, [2]string{backlog, "3x120"})
	check("the first sample of a backlog", queryBacklog, 0, idle, [2]string{backlog, "_x119 3"})
	check("a backlog after a gap in the scrapes", queryBacklog, 0, idle, [2]string{backlog, "3x80 _x35 3x5"})

	file := filepath.Join(t.TempDir(), "incidents.yml")
	if err := os.WriteFile(file, []byte(suite.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(tool, "test", "rules", file).CombinedOutput(); err != nil {
		t.Fatalf("promtool: %v: %s", err, output)
	}
}
