package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// Config holds the runtime configuration for turn-agent.
type Config struct {
	Mode              string
	ArtifactsURL      string
	WorkspaceDir      string
	WorkDir           string
	MaxLifetimeSec    int
	HealthzAddr       string
	SeedConfigs       []string
	CheckpointPath    string
	SpecEnvironPath   string
	ProcRoot          string
	HeartbeatInterval time.Duration
}

func loadConfigFromEnvAndFlags(args []string) (Config, error) {
	fs := flag.NewFlagSet("turn-agent", flag.ContinueOnError)
	cfg := Config{
		Mode:              envOr("TURN_AGENT_MODE", "direct"),
		ArtifactsURL:      os.Getenv("FACTORY_ARTIFACTS_URL"),
		WorkspaceDir:      envOr("TURN_AGENT_WORKSPACE", "/workspace"),
		WorkDir:           envOr("TURN_AGENT_WORK", "/work"),
		HealthzAddr:       envOr("TURN_AGENT_HEALTHZ_ADDR", defaultHealthzAddr),
		CheckpointPath:    envOr("TURN_AGENT_CHECKPOINT_PATH", defaultCheckpointPath),
		SpecEnvironPath:   envOr("TURN_AGENT_SPEC_ENVIRON_PATH", defaultSpecEnvironPath),
		ProcRoot:          envOr("TURN_AGENT_PROC_ROOT", defaultProcRoot),
		HeartbeatInterval: 15 * time.Second,
	}
	if v := strings.TrimSpace(os.Getenv("TURN_AGENT_MAX_LIFETIME_SEC")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.MaxLifetimeSec = n
		}
	}
	seedCfgRaw := os.Getenv("TURN_AGENT_SEED_CONFIG")

	fs.StringVar(&cfg.Mode, "mode", cfg.Mode, "execution mode: seed or direct")
	fs.StringVar(&cfg.ArtifactsURL, "artifacts-url", cfg.ArtifactsURL, "factory-artifacts base URL (from FACTORY_ARTIFACTS_URL)")
	fs.StringVar(&cfg.WorkspaceDir, "workspace", cfg.WorkspaceDir, "workspace directory")
	fs.StringVar(&cfg.WorkDir, "work", cfg.WorkDir, "ephemeral work directory")
	fs.IntVar(&cfg.MaxLifetimeSec, "max-lifetime-sec", cfg.MaxLifetimeSec, "actor max lifetime in seconds")
	fs.StringVar(&cfg.HealthzAddr, "healthz-addr", cfg.HealthzAddr, "healthz listen address (default :80)")
	fs.StringVar(&seedCfgRaw, "seed-config", seedCfgRaw, "comma-separated static seed config paths to verify in seed mode")
	fs.StringVar(&cfg.CheckpointPath, "checkpoint-path", cfg.CheckpointPath, "gVisor checkpoint trigger path")
	fs.StringVar(&cfg.SpecEnvironPath, "spec-environ-path", cfg.SpecEnvironPath, "gVisor spec_environ path")
	fs.StringVar(&cfg.ProcRoot, "proc-root", cfg.ProcRoot, "procfs root path")

	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if strings.TrimSpace(seedCfgRaw) != "" {
		for _, p := range strings.Split(seedCfgRaw, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				cfg.SeedConfigs = append(cfg.SeedConfigs, trimmed)
			}
		}
	}
	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func main() {
	if len(os.Args) >= 5 && os.Args[1] == historySubcommand {
		log.Fatalf("turn-agent: protect history: %v", historyMain(os.Args[2], os.Args[3], os.Args[4:]))
	}
	if len(os.Args) == 3 && os.Args[1] == inboxHookCommand {
		// The hook never fails a tool call of the model.
		if err := runInboxHook(os.Args[2], os.Stdout); err != nil {
			log.Printf("turn-agent: %s: %v", inboxHookCommand, err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == evaluation.Subcommand {
		evaluateMain(os.Args[2])
		return
	}
	if len(os.Args) == 5 && os.Args[1] == isolatedSubcommand {
		os.Exit(isolatedMain(os.Args[2], os.Args[3], os.Args[4]))
	}
	if len(os.Args) == 5 && os.Args[1] == replayCaseSubcommand {
		os.Exit(replayCaseMain(os.Args[2], os.Args[3], os.Args[4]))
	}
	if len(os.Args) == 5 && os.Args[1] == replaySandboxSubcommand {
		os.Exit(replaySandboxMain(os.Args[2], os.Args[3], os.Args[4]))
	}
	cfg, err := loadConfigFromEnvAndFlags(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		log.Fatalf("turn-agent: %v", err)
	}
	if err := Run(context.Background(), cfg); err != nil {
		log.Fatalf("turn-agent: %v", err)
	}
}

// Run executes either seed boot (checkpoint -> restore -> spec_environ ->
// healthz -> turn) or direct mode (healthz -> turn).
func Run(ctx context.Context, cfg Config) error {
	switch strings.ToLower(strings.TrimSpace(cfg.Mode)) {
	case "seed":
		if _, err := VerifyStaticConfigs(cfg.SeedConfigs); err != nil {
			return fmt.Errorf("seed config check failed: %w", err)
		}
		if err := VerifyPreCheckpointIsolation(cfg.ProcRoot); err != nil {
			return fmt.Errorf("pre-checkpoint isolation check failed: %w", err)
		}
		if err := CheckpointAndWait(cfg.CheckpointPath); err != nil {
			return fmt.Errorf("checkpoint wait failed: %w", err)
		}
		specEnv, err := LoadSpecEnviron(cfg.SpecEnvironPath)
		if err != nil {
			return fmt.Errorf("load spec_environ: %w", err)
		}
		if err := ApplySpecEnviron(specEnv); err != nil {
			return fmt.Errorf("apply spec_environ: %w", err)
		}
		// Refresh runtime settings supplied by forkd after restore.
		if v := strings.TrimSpace(specEnv["FACTORY_ARTIFACTS_URL"]); v != "" {
			cfg.ArtifactsURL = v
		}
		if v := strings.TrimSpace(specEnv["TURN_AGENT_WORKSPACE"]); v != "" {
			cfg.WorkspaceDir = v
		}
		if v := strings.TrimSpace(specEnv["TURN_AGENT_WORK"]); v != "" {
			cfg.WorkDir = v
		}
		if v := strings.TrimSpace(specEnv["TURN_AGENT_MAX_LIFETIME_SEC"]); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				cfg.MaxLifetimeSec = n
			}
		}
		if v := strings.TrimSpace(specEnv["TURN_AGENT_HEALTHZ_ADDR"]); v != "" {
			cfg.HealthzAddr = v
		}

	case "direct":
		// Systrap / non-fork mode skips /proc/gvisor/checkpoint.

	default:
		return fmt.Errorf("unknown mode %q (expected seed or direct)", cfg.Mode)
	}

	healthzSrv, _, err := StartHealthzServer(cfg.HealthzAddr)
	if err != nil {
		return err
	}
	defer ShutdownHealthz(healthzSrv)

	client, err := NewArtifactsClient(cfg.ArtifactsURL, nil)
	if err != nil {
		return err
	}
	return RunTurn(ctx, cfg, client)
}

// uploadWindow is how long a turn that is out of time goes on with its upload.
// The bundle is paid for, and a workflow that gives up deletes the actor.
const uploadWindow = 10 * time.Minute

// RunTurn performs one full outbound turn against factory-artifacts:
// assignment -> hydrate -> CLI execution -> session validation -> artifact
// capture -> SHA-256 blob uploads -> single-winner manifest commit.
func RunTurn(ctx context.Context, cfg Config, client *ArtifactsClient) error {
	started := time.Now()
	client.giveUp = started.Add(startWindow)
	assignment, err := client.GetAssignment(ctx)
	if err != nil {
		return err
	}
	stopT3MCP, err := startT3MCP(client, assignment)
	if err != nil {
		return err
	}
	defer stopT3MCP()
	if opts, ok := residentOptionsFor(cfg, assignment); ok {
		return newResident(cfg, client, assignment, opts).run(ctx)
	}

	postPhase(ctx, client, assignment.TurnID, "hydrating")

	if err := HydrateWorkspace(ctx, cfg.WorkspaceDir, cfg.WorkDir, assignment, client); err != nil {
		return fmt.Errorf("hydrate workspace: %w", err)
	}

	cliStateGz, err := fetchStagedInputs(ctx, client, assignment)
	if err != nil {
		return err
	}

	ephCfg, err := PrepareEphemeralConfigDir(
		cfg.WorkDir,
		cfg.WorkspaceDir,
		assignment.CLI,
		assignment.StaticConfigPath,
		assignment.SessionID,
		cliStateGz,
		time.Now().UTC(),
	)
	if err != nil {
		return fmt.Errorf("prepare ephemeral config dir: %w", err)
	}
	meshURL, err := resolveSessionMeshURL(assignment)
	if err != nil {
		return err
	}
	factoryRunURL, err := resolveFactoryRunURL(assignment)
	if err != nil {
		return err
	}
	if (meshURL != "" || factoryRunURL != "" || assignment.T3MCPURL != "") && strings.EqualFold(strings.TrimSpace(assignment.CLI), "claude") {
		mcpPath, err := WriteClaudeMCPConfig(ephCfg.ConfigDir, meshURL, factoryRunURL, assignment.T3MCPURL)
		if err != nil {
			return fmt.Errorf("write claude mcp config: %w", err)
		}
		assignment.MCPConfigPath = mcpPath
	}
	if meshURL != "" {
		startMeshSession(ctx, meshURL, assignment, meshStartTimeout)
	}

	maxLife := lifetimeSeconds(cfg, assignment)
	// The workflow waits for the turn from the start of the actor.
	deadline := started.Add(GracefulDeadline(maxLife))
	budget := time.Until(deadline)
	if budget <= 0 {
		return fmt.Errorf("no time for the model: the start took %s of %d seconds", time.Since(started).Round(time.Second), maxLife)
	}

	postPhase(ctx, client, assignment.TurnID, "running")

	execRes, err := ExecuteTurnCommand(
		ctx,
		assignment,
		cfg.WorkspaceDir,
		ephCfg.Env,
		budget,
		cfg.HeartbeatInterval,
		client,
	)
	if err != nil {
		return fmt.Errorf("execute turn command: %w", err)
	}
	client.giveUp = started.Add(time.Duration(maxLife)*time.Second + uploadWindow)

	postPhase(ctx, client, assignment.TurnID, "capturing")

	turn, err := captureTurn(ctx, cfg, assignment, ephCfg.ConfigDir, execRes, deadline)
	if err != nil {
		return err
	}

	postPhase(ctx, client, assignment.TurnID, "uploading")

	turn.manifest.Artifacts, err = uploadBlobs(ctx, client, "", turn.blobs)
	if err != nil {
		return err
	}

	// Commit manifest.json last in one transaction.
	if err := client.Commit(ctx, turn.manifest); err != nil {
		return fmt.Errorf("commit manifest: %w", err)
	}
	return nil
}

// fetchStagedInputs fills an empty prompt of the assignment from its inputs, and
// returns the optional native CLI state.
func fetchStagedInputs(ctx context.Context, client *ArtifactsClient, assignment *Assignment) ([]byte, error) {
	// Fetch staged prompt input (prompt.md or prompt.txt) when assignment.Prompt
	// is empty so Temporal workflow histories never carry raw prompt text.
	if strings.TrimSpace(assignment.Prompt) == "" {
		for _, inp := range assignment.Inputs {
			if inp == "prompt.md" || inp == "prompt.txt" {
				var buf bytes.Buffer
				found, err := client.GetInput(ctx, inp, &buf)
				if err != nil {
					return nil, fmt.Errorf("fetch %s: %w", inp, err)
				}
				if found {
					assignment.Prompt = buf.String()
				}
				break
			}
		}
	}

	// Fetch optional native CLI state for resume.
	var cliStateGz []byte
	for _, inp := range assignment.Inputs {
		if inp == "cli_state.jsonl.gz" || inp == "session/cli_state.jsonl.gz" {
			var buf bytes.Buffer
			found, err := client.GetInput(ctx, inp, &buf)
			if err != nil {
				return nil, fmt.Errorf("fetch %s: %w", inp, err)
			}
			if found {
				cliStateGz = buf.Bytes()
			}
			break
		}
	}
	return cliStateGz, nil
}

// lifetimeSeconds is the lower limit of the process and the assignment.
func lifetimeSeconds(cfg Config, assignment *Assignment) int {
	maxLife := cfg.MaxLifetimeSec
	if assignment.MaxLifetimeSeconds > 0 {
		if maxLife <= 0 || assignment.MaxLifetimeSeconds < maxLife {
			maxLife = assignment.MaxLifetimeSeconds
		}
	}
	if maxLife <= 0 {
		maxLife = defaultLifetimeSeconds
	}
	return maxLife
}

// postPhase reports a phase of the turn. It is best effort.
func postPhase(ctx context.Context, client *ArtifactsClient, turnID, phase string) {
	_, _ = client.PostProgress(ctx, ProgressReport{
		TurnID:    turnID,
		Phase:     phase,
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
	})
}

// capturedTurn is what one CLI run leaves: its blobs, and the manifest without
// the entries of those blobs.
type capturedTurn struct {
	blobs    map[string][]byte
	manifest Manifest
}

// captureTurn archives the workspace, the native CLI session and the result of
// one CLI run.
func captureTurn(ctx context.Context, cfg Config, assignment *Assignment, configDir string, execRes *ExecResult, deadline time.Time) (*capturedTurn, error) {
	checks := preBundle(ctx, cfg.WorkspaceDir, assignment, execRes, deadline)
	wsArtifacts, err := CaptureWorkspace(ctx, cfg.WorkspaceDir, cfg.WorkDir, assignment.BaseSHA)
	if err != nil {
		return nil, fmt.Errorf("capture workspace: %w", err)
	}

	// Validate native CLI .jsonl session file for Claude/Codex before archiving.
	sessionID := assignment.SessionID
	if execRes.DetectedSession != "" {
		sessionID = execRes.DetectedSession
	}
	var sessionArchived bool
	var handoffBriefUsed bool
	var fallbackReason string
	var sessionGz []byte
	var handoffBrief []byte

	cliLower := strings.ToLower(strings.TrimSpace(assignment.CLI))
	if cliLower == "claude" || cliLower == "codex" {
		sessionPath, findErr := FindNativeSessionFile(configDir, cliLower, cfg.WorkspaceDir, sessionID)
		if findErr == nil {
			rawSession, readErr := os.ReadFile(sessionPath)
			if readErr != nil {
				handoffBriefUsed = true
				fallbackReason = fmt.Sprintf("read native session file: %v", readErr)
			} else {
				observedVer := detectCLIVersion(ctx, cliLower)
				valRes := ValidateSessionJSONL(rawSession, ValidationOptions{
					CLI:                cliLower,
					SourcePath:         sessionPath,
					ExpectedCLIVersion: assignment.CLIVersion,
					ObservedCLIVersion: observedVer,
					ContextWindow:      assignment.ContextWindow,
				})
				if valRes.Valid {
					sessionArchived = true
					sessionGz = valRes.GzippedData
				} else {
					handoffBriefUsed = true
					fallbackReason = strings.Join(valRes.Reasons, "; ")
					lastOutputs := valRes.LastToolOutputs
					if len(lastOutputs) == 0 {
						lastOutputs = execRes.LastToolOutputs
					}
					handoffBrief = BuildHandoffBrief(HandoffInfo{
						TurnID:          assignment.TurnID,
						Role:            assignment.Role,
						CLI:             assignment.CLI,
						BaseSHA:         assignment.BaseSHA,
						HeadSHA:         wsArtifacts.HeadSHA,
						Reasons:         valRes.Reasons,
						GitStatus:       wsArtifacts.GitStatus,
						GitDiffStat:     wsArtifacts.GitDiffStat,
						LastToolOutputs: lastOutputs,
					})
				}
			}
		} else if !errors.Is(findErr, os.ErrNotExist) {
			handoffBriefUsed = true
			fallbackReason = fmt.Sprintf("locate native session file: %v", findErr)
			handoffBrief = BuildHandoffBrief(HandoffInfo{
				TurnID:          assignment.TurnID,
				Role:            assignment.Role,
				CLI:             assignment.CLI,
				BaseSHA:         assignment.BaseSHA,
				HeadSHA:         wsArtifacts.HeadSHA,
				Reasons:         []string{fallbackReason},
				GitStatus:       wsArtifacts.GitStatus,
				GitDiffStat:     wsArtifacts.GitDiffStat,
				LastToolOutputs: execRes.LastToolOutputs,
			})
		}
	}

	// Build blobs to upload.
	blobs := make(map[string][]byte)
	if len(wsArtifacts.PatchBundle) > 0 {
		blobs["patch.bundle"] = wsArtifacts.PatchBundle
	}
	if len(wsArtifacts.WIPPatch) > 0 {
		blobs["wip.patch"] = wsArtifacts.WIPPatch
	}
	if len(wsArtifacts.UntrackedTarGz) > 0 {
		blobs["untracked.tar.gz"] = wsArtifacts.UntrackedTarGz
	}
	if len(execRes.TranscriptGz) > 0 {
		blobs["transcript.jsonl.gz"] = execRes.TranscriptGz
	}
	if sessionArchived && len(sessionGz) > 0 {
		blobs["session/cli_state.jsonl.gz"] = sessionGz
	}
	if handoffBriefUsed && len(handoffBrief) > 0 {
		blobs["handoff_brief.md"] = handoffBrief
	}

	usageBytes, err := json.MarshalIndent(execRes.Usage, "", "  ")
	if err != nil {
		return nil, err
	}
	blobs["usage.json"] = usageBytes

	if isCoverageRole(assignment.Role) {
		cov := buildCoverageReport(assignment, execRes, cfg.WorkspaceDir)
		covBytes, err := json.MarshalIndent(cov, "", "  ")
		if err != nil {
			return nil, err
		}
		blobs["coverage.json"] = covBytes
	}
	if assignment.Role == evaluation.Role {
		reports, err := evaluatorBlobs(cfg.WorkDir)
		if err != nil {
			return nil, fmt.Errorf("read the evaluation report: %w", err)
		}
		maps.Copy(blobs, reports)
	}

	status := "completed"
	if execRes.Aborted {
		status = "aborted"
	} else if execRes.TimedOut {
		status = "timed_out"
	} else if execRes.ExitCode != 0 {
		status = "failed"
	}
	resultObj := TurnResult{
		TurnID:           assignment.TurnID,
		Role:             assignment.Role,
		CLI:              assignment.CLI,
		SessionID:        sessionID,
		Status:           status,
		ExitCode:         execRes.ExitCode,
		TimedOut:         execRes.TimedOut,
		Aborted:          execRes.Aborted,
		FinalText:        execRes.FinalText,
		Error:            execRes.StderrExcerpt,
		BaseSHA:          assignment.BaseSHA,
		HeadSHA:          wsArtifacts.HeadSHA,
		TreeSHA:          wsArtifacts.TreeSHA,
		SessionArchived:  sessionArchived,
		HandoffBriefUsed: handoffBriefUsed,
		FallbackReason:   fallbackReason,
	}
	resultBytes, err := json.MarshalIndent(resultObj, "", "  ")
	if err != nil {
		return nil, err
	}
	blobs["result.json"] = resultBytes

	return &capturedTurn{blobs: blobs, manifest: Manifest{
		TurnID:           assignment.TurnID,
		Role:             assignment.Role,
		CLI:              assignment.CLI,
		SessionID:        sessionID,
		BaseSHA:          assignment.BaseSHA,
		HeadSHA:          wsArtifacts.HeadSHA,
		TreeSHA:          wsArtifacts.TreeSHA,
		ExitCode:         execRes.ExitCode,
		TimedOut:         execRes.TimedOut,
		Aborted:          execRes.Aborted,
		SessionArchived:  sessionArchived,
		HandoffBriefUsed: handoffBriefUsed,
		FallbackReason:   fallbackReason,
		PreBundle:        checks,
	}}, nil
}

// uploadBlobs uploads the blobs under prefix, in deterministic sorted order with
// SHA-256 verification.
func uploadBlobs(ctx context.Context, client *ArtifactsClient, prefix string, blobs map[string][]byte) ([]ArtifactEntry, error) {
	names := make([]string, 0, len(blobs))
	for name := range blobs {
		names = append(names, name)
	}
	sort.Strings(names)

	entries := make([]ArtifactEntry, 0, len(names))
	for _, name := range names {
		data := blobs[name]
		sumHex, err := client.PutBlob(ctx, prefix+name, data)
		if err != nil {
			return nil, fmt.Errorf("upload %s: %w", prefix+name, err)
		}
		entries = append(entries, ArtifactEntry{Name: prefix + name, SHA256: sumHex, Size: int64(len(data))})
	}
	return entries, nil
}

func isCoverageRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	return strings.Contains(r, "review") || strings.Contains(r, "intsec") || strings.Contains(r, "scan") || strings.Contains(r, "audit")
}

func normalizeCoveragePath(raw, workspaceDir string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(filepath.Clean(p))
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		ws = "/workspace"
	}
	ws = strings.TrimRight(filepath.ToSlash(filepath.Clean(ws)), "/")
	if ws != "" && strings.HasPrefix(p, ws+"/") {
		p = strings.TrimPrefix(p, ws+"/")
	}
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimPrefix(p, "/")
	if p == "." || p == "" {
		return ""
	}
	return p
}

func buildCoverageReport(a *Assignment, execRes *ExecResult, workspaceDir string) CoverageReport {
	inspectedSet := make(map[string]bool, len(execRes.InspectedFiles))
	inspected := make([]string, 0, len(execRes.InspectedFiles))
	for _, f := range execRes.InspectedFiles {
		norm := normalizeCoveragePath(f, workspaceDir)
		if norm == "" || inspectedSet[norm] {
			continue
		}
		inspectedSet[norm] = true
		inspected = append(inspected, norm)
	}
	sort.Strings(inspected)

	targetSet := make(map[string]bool, len(a.TargetFiles))
	targets := make([]string, 0, len(a.TargetFiles))
	for _, target := range a.TargetFiles {
		norm := normalizeCoveragePath(target, workspaceDir)
		if norm == "" || targetSet[norm] {
			continue
		}
		targetSet[norm] = true
		targets = append(targets, norm)
	}
	sort.Strings(targets)

	var skipped []string
	for _, target := range targets {
		if !inspectedSet[target] {
			skipped = append(skipped, target)
		}
	}
	sort.Strings(skipped)

	var degraded []string
	if execRes.TimedOut {
		degraded = append(degraded, "graceful_timeout")
	}
	if execRes.ExitCode != 0 {
		degraded = append(degraded, fmt.Sprintf("exit_code_%d", execRes.ExitCode))
	}

	status := "complete"
	if len(targets) > 0 && len(inspected) == 0 {
		status = "blind"
	} else if len(skipped) > 0 || len(degraded) > 0 {
		status = "partial"
	}
	if len(targets) == 0 && len(degraded) > 0 {
		status = "partial"
	}

	if skipped == nil {
		skipped = []string{}
	}
	tools := execRes.ToolsExecuted
	if tools == nil {
		tools = []string{}
	}
	if degraded == nil {
		degraded = []string{}
	}

	return CoverageReport{
		Status:          status,
		TargetFiles:     targets,
		InspectedFiles:  inspected,
		SkippedFiles:    skipped,
		ToolsExecuted:   tools,
		DegradedReasons: degraded,
	}
}

func detectCLIVersion(ctx context.Context, cli string) string {
	vCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(vCtx, cli, "--version").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	for _, f := range fields {
		f = strings.TrimPrefix(f, "v")
		if len(f) > 0 && f[0] >= '0' && f[0] <= '9' && strings.Contains(f, ".") {
			return f
		}
	}
	return strings.TrimSpace(string(out))
}
