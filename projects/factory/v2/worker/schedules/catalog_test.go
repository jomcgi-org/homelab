package schedules_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/worker/payloadguard"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/roles"
	"github.com/jomcgi/homelab/projects/factory/v2/worker/schedules"
)

func TestCatalogCompletenessAndPlannerSchedules(t *testing.T) {
	planners := schedules.PlannerSchedules()
	if len(planners) != 8 {
		t.Fatalf("len(PlannerSchedules) = %d, want 8", len(planners))
	}

	wantPlanners := []string{
		schedules.PassDeliveryRetrospective,
		schedules.PassTrustDrift,
		schedules.PassDocumentationDrift,
		schedules.PassSimplifier,
		schedules.PassDeliveryMetrics,
		schedules.PassFable,
		schedules.PassStateMachines,
		schedules.PassFactoryMemoryAudit,
	}
	gotNames := make(map[string]schedules.PassSpec, len(planners))
	for _, p := range planners {
		gotNames[p.Name] = p
		if p.Atespace == "tool-guidance" {
			t.Fatalf("pass %q must not use retired tool-guidance pool", p.Name)
		}
	}
	for _, name := range wantPlanners {
		if _, ok := gotNames[name]; !ok {
			t.Errorf("missing planner schedule %q", name)
		}
	}

	// Verify tool-guidance prompt text is folded into static prompt text on
	// delivery-metrics (and there is no separate tool-guidance pass).
	if _, ok := schedules.LookupPass("tool-guidance"); ok {
		t.Fatal("retired tool-guidance pass must not exist as a standalone schedule")
	}
	dm, ok := schedules.LookupPass(schedules.PassDeliveryMetrics)
	if !ok {
		t.Fatal("delivery-metrics pass missing")
	}
	if !strings.Contains(dm.StaticPrompt, "factory_mandoline_calls_total") {
		t.Fatalf("delivery-metrics static prompt missing folded tool-guidance text")
	}
	if !strings.Contains(dm.StaticPrompt, "session_mesh") || dm.ActorTemplate != "planner-v2-r3" {
		t.Fatalf("delivery-metrics missing session-mesh guidance or planner-v2-r3 template: template=%q", dm.ActorTemplate)
	}
	for _, prompt := range []string{schedules.SessionMeshPlannerPrompt, schedules.SessionMeshIntsecPrompt} {
		for _, topic := range []string{`{"kind":"task","key":"<HOME-N>"}`, `{"kind":"pr","key":"<owner>/<repo>#<number>"}`, `{"kind":"area","key":"<area>"}`} {
			if !strings.Contains(prompt, topic) {
				t.Errorf("session-mesh prompt does not name the topic %s: %s", topic, prompt)
			}
		}
	}
	if !dm.FixVerdicts {
		t.Fatal("delivery-metrics must have FixVerdicts enabled")
	}

	// Verify aliases resolve cleanly.
	if p, ok := schedules.LookupPass("memory-audit"); !ok || p.Name != schedules.PassFactoryMemoryAudit {
		t.Fatalf("LookupPass(memory-audit) = (%+v, %v), want %q", p, ok, schedules.PassFactoryMemoryAudit)
	}
	if p, ok := schedules.LookupPass("fix_verdicts"); !ok || p.Name != schedules.PassFixVerdicts {
		t.Fatalf("LookupPass(fix_verdicts) = (%+v, %v), want %q", p, ok, schedules.PassFixVerdicts)
	}

	// Verify all required Slice 4 passes exist and pass payloadguard validation.
	required := []string{
		schedules.PassSimplifier,
		schedules.PassGitHubReconcile,
		schedules.PassItsaplanReconcile,
		schedules.PassOrphanSweep,
		schedules.PassSessionMergeCloses,
		schedules.PassEscapedDefectScan,
		schedules.PassFixVerdicts,
		schedules.PassTLAChecks,
		schedules.PassSemgrepSync,
		schedules.PassClusterOperatorIncident,
		schedules.PassFable,
		schedules.PassArbiter,
		schedules.PassFactoryMemoryAudit,
		schedules.PassIntsecTriage,
		schedules.PassIntsecAudit,
	}
	for _, name := range required {
		spec, ok := schedules.LookupPass(name)
		if !ok {
			t.Errorf("required pass %q missing from catalog", name)
			continue
		}
		if spec.WorkflowID("2026-12-15T12:00Z") != "pass/"+name+"/2026-12-15T12:00Z" {
			t.Errorf("unexpected WorkflowID for %q: %q", name, spec.WorkflowID("2026-12-15T12:00Z"))
		}
		arg := schedules.ScheduleWorkflowArg{
			PassName:        spec.Name,
			Bucket:          "scheduled",
			Mode:            string(spec.Mode),
			Namespace:       spec.Namespace,
			ApplyTaskQueue:  spec.ApplyTaskQueue,
			Atespace:        spec.Atespace,
			ActorTemplate:   spec.ActorTemplate,
			PoolNamespace:   spec.PoolNamespace,
			Pool:            spec.Pool,
			CLI:             spec.CLI,
			Model:           spec.Model,
			ReasoningEffort: spec.ReasoningEffort,
			MaxTurnSeconds:  spec.MaxTurnSeconds,
			MaxTurns:        spec.MaxTurns,
		}
		if spec.Mode != schedules.PassModeControlPlane {
			if spec.PoolNamespace == "" || spec.Pool == "" || spec.CLI == "" || spec.Model == "" {
				t.Errorf("agent/intsec pass %q missing HPA/model metadata: poolNS=%q pool=%q cli=%q model=%q",
					name, spec.PoolNamespace, spec.Pool, spec.CLI, spec.Model)
			}
			if spec.CLI == "codex" && spec.ReasoningEffort != "medium" && spec.ReasoningEffort != "high" {
				t.Errorf("codex scheduled pass %q must set bounded ReasoningEffort (medium/high), got %q",
					name, spec.ReasoningEffort)
			}
		}
		if err := payloadguard.ValidateValues(nil, arg); err != nil {
			t.Errorf("schedule workflow arg for %q failed payloadguard: %v", name, err)
		}
		if spec.MaxTurnSeconds > 3600 {
			t.Errorf("pass %q MaxTurnSeconds=%d exceeds 3600s child bound", name, spec.MaxTurnSeconds)
		}
	}
}

func TestCatalogNamespaceIsolation(t *testing.T) {
	factoryPasses := schedules.PassesForNamespace(roles.NamespaceFactory)
	intsecPasses := schedules.PassesForNamespace(roles.NamespaceFactoryIntsec)

	if len(factoryPasses) == 0 || len(intsecPasses) == 0 {
		t.Fatalf("expected non-empty pass lists: factory=%d intsec=%d", len(factoryPasses), len(intsecPasses))
	}
	for _, p := range factoryPasses {
		if p.Atespace == schedules.AtespaceIntsec || p.Mode == schedules.PassModeIntsec {
			t.Errorf("factory namespace pass %q leaks into INTSEC", p.Name)
		}
	}
	for _, p := range intsecPasses {
		if p.Atespace != schedules.AtespaceIntsec || p.Mode != schedules.PassModeIntsec {
			t.Errorf("factory-intsec pass %q has wrong atespace=%q mode=%q", p.Name, p.Atespace, p.Mode)
		}
		if p.RunnerTaskQueue != string(roles.RoleIntsecRunner) || p.ApplyTaskQueue != string(roles.RoleIntsecApply) {
			t.Errorf("factory-intsec pass %q has wrong task queues runner=%q apply=%q", p.Name, p.RunnerTaskQueue, p.ApplyTaskQueue)
		}
	}
}

func TestCatalogCodexPassesHaveBoundedEffort(t *testing.T) {
	codexCount := 0
	for _, spec := range schedules.AllPasses() {
		if spec.Mode == schedules.PassModeControlPlane {
			continue
		}
		if spec.CLI != "codex" {
			continue
		}
		codexCount++
		if spec.ReasoningEffort != "medium" && spec.ReasoningEffort != "high" {
			t.Errorf("codex scheduled pass %q must set bounded ReasoningEffort (medium/high), got %q",
				spec.Name, spec.ReasoningEffort)
		}
	}
	if codexCount == 0 {
		t.Fatal("expected at least one Codex scheduled pass")
	}
}

func TestConsolidatedPasses(t *testing.T) {
	for alias, want := range map[string]string{"storyboard-narrative": "delivery-retrospective", "delivery-health": "delivery-metrics"} {
		spec, ok := schedules.LookupPass(alias)
		if !ok || spec.Name != want {
			t.Errorf("%s resolves to %s", alias, spec.Name)
		}
	}
	for _, p := range schedules.AllPasses() {
		switch p.Name {
		case schedules.PassDeliveryRetrospective:
			if !p.DefaultPaused || p.PauseReason != "awaiting_bosun_notify_channel_or_storyboard_reader" {
				t.Errorf("unexpected delivery pause: %+v", p)
			}
		case "arbiter", "factory-memory-audit", "tla-checks", "semgrep-sync":
			if !p.DefaultPaused || p.PauseReason == "" {
				t.Errorf("missing pause for %s", p.Name)
			}
		case "storyboard-narrative", "delivery-health":
			t.Errorf("retired pass %s", p.Name)
		default:
			if p.DefaultPaused {
				t.Errorf("unexpected pause of %s", p.Name)
			}
		}
	}
}

func TestSimplifierSchedule(t *testing.T) {
	p, ok := schedules.LookupPass(schedules.PassSimplifier)
	if !ok || p.DefaultPaused || !p.PlannerSchedule || p.Mode != schedules.PassModeAgent || p.Namespace != roles.NamespaceFactory ||
		p.RunnerTaskQueue != string(roles.RoleAuthorRunner) || p.ApplyTaskQueue != string(roles.RoleAuthorApply) ||
		p.Cron != "35 5 * * 0" || p.PlannerNamespace != "homelab:simplify" || p.Ceiling != "delegate" ||
		p.MinInterval != 6*24*time.Hour || p.Cooldown != 336*time.Hour || p.PerRun != 2 || p.MaxPerDay != 2 || p.MaxPerWeek != 4 || p.MaxDelegatedPerDay != 2 ||
		!p.NetDeletionGate || p.Atespace != schedules.AtespacePlanner || p.ActorTemplate != "planner-v2-r3" || p.PoolNamespace != "substrate-planner-v2" || p.Pool != "planner-v2" ||
		p.CLI != "codex" || p.Model != "gpt-6.3-astra" || p.ReasoningEffort != "high" || p.MaxTurnSeconds != 1800 || p.MaxTurns != 1 {
		t.Fatalf("unexpected Subtractor contract: %+v", p)
	}
	for _, text := range []string{"Subtractor", "net code deletion", "human-owned", "held tickets", schedules.ToolGuidanceStaticPrompt, schedules.SessionMeshPlannerPrompt} {
		if !strings.Contains(p.StaticPrompt, text) {
			t.Errorf("missing %q", text)
		}
	}
}
