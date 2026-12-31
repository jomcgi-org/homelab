package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jomcgi/homelab/projects/factory/v2/artifacts/wake"
	"github.com/jomcgi/homelab/projects/factory/v2/evaluation"
)

// Resident mode (RFC 2 section 3.4) keeps this small process for the life of a
// work item. The model CLI runs for one bounded turn per wake, and then exits:
//
//	boot -> turn -> commit the wake -> drop caches -> park -> suspend
//	          ^                                        |         |
//	          |               work in the grace window |         | resume
//	          +---- attach, read the inbox, hydrate <--+---------+
//
// A park has a grace window, in which the actor stays in memory. Work that comes
// in this window starts the next turn at once, and the attach cancels the suspend.
//
// A wake has work when the inbox has a message, or when the workflow added a
// request to the inputs of the grant:
//
//	requests/NNNN/base.bundle        the current base, optional
//	requests/NNNN/patch.bundle       the commits of a change on it, optional
//	requests/NNNN/untracked.tar.gz   files besides the commits, optional
//	requests/NNNN/history.json       the latest explorer history, optional
//	requests/NNNN/target_files.json  the files that the turn must read, optional
//	requests/NNNN/prompt.md          the task, uploaded last
//
// The inputs of the assignment are request 1. The wake that carries request MMMM
// has the marker wakes/NNNN/request-MMMM. The workflow takes only that wake as
// the answer, because a wake for a message has its own number.
//
// It is opt-in and only for Systrap actors: a KVM fork seed always runs one turn.

const (
	defaultParkGrace     = 30 * time.Second
	maxParkGrace         = 2 * time.Minute
	defaultStripIdle     = time.Hour
	defaultInboxInterval = 20 * time.Second

	// parkMargin is how long after the grace window the process waits before it
	// reads the inbox. A suspend that comes in time freezes the process first.
	parkMargin = 15 * time.Second
	parkTick   = time.Second

	// The grace window ends while a wait is open, so each wait is short. The mesh
	// takes at most 10 s. A failed call and a poll have a pause after them.
	graceRequestWait = 20 * time.Second
	graceInboxWait   = 8 * time.Second
	graceMinPause    = 200 * time.Millisecond
	gracePoll        = 2 * time.Second

	// meshCallTimeout bounds one call. meshOutage bounds the retries: with no
	// mesh the actor can neither park nor wake.
	meshCallTimeout = 10 * time.Second
	meshOutage      = 5 * time.Minute
	maxInboxBytes   = 4 * 1024 * 1024

	// A message goes back to the model after a failed turn, up to this limit.
	// Without the limit a failure would repeat, and spend, without an end.
	maxDeliveries     = 3
	defaultRetryPause = 30 * time.Second
	maxRetryPause     = 5 * time.Minute
)

type residentOptions struct {
	meshURL       string
	parkGrace     time.Duration
	parkedTTL     time.Duration // 0 uses the default of the zone
	stripIdle     time.Duration
	inboxInterval time.Duration
}

// residentOptionsFor reports whether the turn runs in resident mode. The
// assignment or the process sets TURN_AGENT_RESIDENT. A turn that cannot be
// resident runs once, so its workflow still gets a commit.
func residentOptionsFor(cfg Config, a *Assignment) (residentOptions, bool) {
	on, _ := strconv.ParseBool(assignmentEnv(a, "TURN_AGENT_RESIDENT"))
	if !on {
		return residentOptions{}, false
	}
	meshURL, err := resolveSessionMeshURL(a)
	switch {
	case !strings.EqualFold(strings.TrimSpace(cfg.Mode), "direct"):
		err = fmt.Errorf("mode %q cannot suspend", cfg.Mode)
	case !cliUsesStdinPrompt(a):
		err = errors.New("the turn has no claude or codex session to resume")
	case err == nil && meshURL == "":
		err = errors.New("SESSION_MESH_URL is not set")
	}
	if err != nil {
		log.Printf("turn-agent: TURN_AGENT_RESIDENT ignored, one turn only: %v", err)
		return residentOptions{}, false
	}
	seconds := func(name string, fallback time.Duration) time.Duration {
		if n, err := strconv.Atoi(assignmentEnv(a, name)); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
		return fallback
	}
	grace := seconds("TURN_AGENT_PARK_GRACE_SEC", defaultParkGrace)
	if ms, err := strconv.Atoi(assignmentEnv(a, "TURN_AGENT_PARK_GRACE_MS")); err == nil {
		// The clamp comes before the conversion, which can overflow.
		grace = time.Duration(min(max(ms, 0), int(maxParkGrace.Milliseconds()))) * time.Millisecond
	}
	return residentOptions{
		meshURL:       meshURL,
		parkGrace:     min(grace, maxParkGrace),
		parkedTTL:     seconds("TURN_AGENT_PARKED_TTL_SEC", 0),
		stripIdle:     seconds("TURN_AGENT_STRIP_IDLE_SEC", defaultStripIdle),
		inboxInterval: seconds("TURN_AGENT_INBOX_POLL_SEC", defaultInboxInterval),
	}, true
}

// assignmentEnv reads a setting from the assignment, then from the process.
func assignmentEnv(a *Assignment, name string) string {
	if v := strings.TrimSpace(a.Env[name]); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv(name))
}

type resident struct {
	cfg    Config
	client *ArtifactsClient
	base   *Assignment
	opts   residentOptions

	// now is the wall clock: the monotonic clock can stand still in a suspend.
	now   func() time.Time
	sleep func(context.Context, time.Duration)

	wake      int
	request   int       // the request of this turn, or 0 for a turn with only messages
	taken     int       // the last request that got a turn
	bundle    string    // the input that has the base of the workspace
	sessionID string    // the CLI session to resume, or ""
	brief     []byte    // the handoff brief of a session that cannot resume
	last      *Manifest // the last committed wake
	idleSince time.Time

	stripped    bool
	stripFailed bool

	deliveries  map[string]int      // failed turns that carried a message
	handled     map[string]struct{} // messages of a committed wake with no ack yet
	failedTurns int
}

func newResident(cfg Config, client *ArtifactsClient, a *Assignment, opts residentOptions) *resident {
	return &resident{
		cfg: cfg, client: client, base: a, opts: opts,
		request: 1, taken: 1, bundle: "base.bundle",
		now:        func() time.Time { return time.Now().Round(0) },
		sleep:      sleepWithContext,
		deliveries: map[string]int{},
		handled:    map[string]struct{}{},
	}
}

// stateDir holds what stays on the disk in a suspend. All else in the work
// directory is a scratch cache.
func (r *resident) stateDir() string    { return filepath.Join(r.cfg.WorkDir, "resident") }
func (r *resident) sessionPath() string { return filepath.Join(r.stateDir(), "cli_state.jsonl.gz") }
func (r *resident) scratchDir() string  { return filepath.Join(r.cfg.WorkDir, "scratch") }

// run does one turn, and then one more for each wake, until the grant ends.
func (r *resident) run(ctx context.Context) error {
	if err := r.boot(ctx); err != nil {
		return err
	}
	messages, err := r.attach(ctx)
	if err != nil {
		log.Printf("turn-agent: session-mesh is not ready, the first turn goes on without it: %v", err)
	}
	for {
		if err := r.turn(ctx, messages); err != nil {
			return fmt.Errorf("wake %d: %w", r.wake, err)
		}
		messages, err = r.parkUntilWork(ctx)
		if errors.Is(err, errRefused) {
			// The workflow revokes the grant when the work item ends. No model
			// runs without a grant (WAKE-5).
			log.Printf("turn-agent: the grant ended after wake %d: %v", r.wake, err)
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (r *resident) boot(ctx context.Context) error {
	postPhase(ctx, r.client, r.base.TurnID, "hydrating")
	if err := HydrateWorkspace(ctx, r.cfg.WorkspaceDir, r.cfg.WorkDir, r.base, r.client); err != nil {
		return fmt.Errorf("hydrate workspace: %w", err)
	}
	cliStateGz, err := fetchStagedInputs(ctx, r.client, r.base)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(r.stateDir(), 0o700); err != nil {
		return err
	}
	if r.base.Resume {
		r.sessionID = r.base.SessionID
	}
	return r.keepSession(cliStateGz)
}

func (r *resident) keepSession(gz []byte) error {
	if len(gz) == 0 {
		return removeIfPresent(r.sessionPath())
	}
	return os.WriteFile(r.sessionPath(), gz, 0o600)
}

func removeIfPresent(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// turn runs the CLI once and commits what it leaves. The CLI and its caches are
// gone when it returns (WAKE-2).
func (r *resident) turn(ctx context.Context, messages []meshMessage) error {
	r.wake++
	started := time.Now()
	r.client.giveUp = started.Add(startWindow)
	messages = promptMessages(messages)

	inbox, err := startInboxPoller(ctx, r, messages)
	if err != nil {
		return err
	}
	defer inbox.stop()

	if r.request > 1 {
		if err := r.loadRequest(ctx); err != nil {
			return fmt.Errorf("load request %d: %w", r.request, err)
		}
	}
	// Boot installs the first history. A message-only wake uses the last
	// request again, since shrink drops the snapshot before each park.
	if r.wake > 1 {
		dir := ""
		if r.taken > 1 {
			dir = fmt.Sprintf("requests/%04d/", r.taken)
		}
		if slices.Contains(r.base.Inputs, dir+evaluation.HistoryInput) {
			if err := hydrateHistory(ctx, r.cfg.WorkDir, r.base, requestInputs{r.client, dir}); err != nil {
				return err
			}
		}
	}
	if r.stripped {
		if err := r.rehydrate(ctx); err != nil {
			return fmt.Errorf("hydrate the stripped workspace: %w", err)
		}
	}

	a := *r.base
	a.Env = maps.Clone(r.base.Env)
	a.SessionID, a.Resume = r.sessionID, r.sessionID != ""
	a.Prompt = r.prompt(messages)
	a.TrustHooks, a.StopOnAbort = true, true

	cliStateGz, err := os.ReadFile(r.sessionPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ephCfg, err := PrepareEphemeralConfigDir(r.cfg.WorkDir, r.cfg.WorkspaceDir, a.CLI,
		a.StaticConfigPath, a.SessionID, cliStateGz, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("prepare ephemeral config dir: %w", err)
	}
	if strings.EqualFold(strings.TrimSpace(a.CLI), "claude") {
		factoryRunURL, err := resolveFactoryRunURL(&a)
		if err != nil {
			return err
		}
		if a.MCPConfigPath, err = WriteClaudeMCPConfig(ephCfg.ConfigDir, r.opts.meshURL, factoryRunURL, a.T3MCPURL); err != nil {
			return err
		}
	}
	if err := installInboxHook(ephCfg.ConfigDir, a.CLI, inbox.dir); err != nil {
		return fmt.Errorf("install the inbox hook: %w", err)
	}
	scratchEnv, err := r.makeScratch()
	if err != nil {
		return err
	}

	life := time.Duration(lifetimeSeconds(r.cfg, &a)) * time.Second
	deadline := started.Add(GracefulDeadline(int(life / time.Second)))
	budget := time.Until(deadline)
	if budget <= 0 {
		return fmt.Errorf("no time for the model: the start took %s of %s", time.Since(started).Round(time.Second), life)
	}
	postPhase(ctx, r.client, a.TurnID, "running")
	execRes, err := ExecuteTurnCommand(ctx, &a, r.cfg.WorkspaceDir,
		append(ephCfg.Env, scratchEnv...), budget, r.cfg.HeartbeatInterval, r.client)
	if err != nil {
		return fmt.Errorf("execute turn command: %w", err)
	}
	stopLeftovers(r.cfg.ProcRoot)
	r.client.giveUp = started.Add(life + uploadWindow)

	postPhase(ctx, r.client, a.TurnID, "capturing")
	captured, err := captureTurn(ctx, r.cfg, &a, ephCfg.ConfigDir, execRes, deadline)
	if err != nil {
		return err
	}
	delivered := append(messageIDs(messages), inbox.surfaced()...)
	if err := r.commit(ctx, captured); err != nil {
		return err
	}
	inbox.stop() // It reads what settle changes.
	if execRes.Aborted {
		if r.sessionID != "" {
			log.Printf("turn-agent: the control plane aborted wake %d, and the session stays", r.wake)
		} else {
			log.Printf("turn-agent: the control plane aborted wake %d, and the next turn starts from the handoff brief", r.wake)
		}
	}
	r.settle(delivered, execRes.ExitCode != 0 || execRes.TimedOut, execRes.Aborted)
	r.acknowledge(ctx)

	r.idleSince = r.now()
	return r.shrink()
}

// commit uploads the wake under wakes/NNNN/ with its manifest last. The blobs of
// a grant are write-once and POST /v1/commit ends the grant, so the manifest is
// the commit of one wake.
func (r *resident) commit(ctx context.Context, captured *capturedTurn) error {
	postPhase(ctx, r.client, r.base.TurnID, "uploading")
	prefix := fmt.Sprintf("wakes/%04d/", r.wake)
	entries, err := uploadBlobs(ctx, r.client, prefix, captured.blobs)
	if err != nil {
		return err
	}
	manifest := captured.manifest
	manifest.Artifacts = entries
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	if r.request > 0 {
		marker := fmt.Sprintf("request-%04d", r.request)
		if _, err := r.client.PutBlob(ctx, prefix+marker, []byte(marker)); err != nil {
			return fmt.Errorf("mark %s: %w", prefix, err)
		}
	}
	if _, err := r.client.PutBlob(ctx, prefix+"manifest.json", raw); err != nil {
		return fmt.Errorf("commit %s: %w", prefix, err)
	}

	r.last, r.stripFailed = &manifest, false
	r.sessionID, r.brief = "", captured.blobs["handoff_brief.md"]
	if manifest.SessionArchived {
		r.sessionID = manifest.SessionID
	}
	return r.keepSession(captured.blobs["session/cli_state.jsonl.gz"])
}

// settle decides which messages of a committed wake need no other turn. An
// aborted turn did not finish its messages, so they come again, and the next
// turn needs no pause: the parent aborts a turn to get another one soon.
func (r *resident) settle(delivered []string, failed, aborted bool) {
	if !failed || aborted {
		r.failedTurns = 0
	} else {
		r.failedTurns++
	}
	for _, id := range delivered {
		if failed {
			r.deliveries[id]++
			if r.deliveries[id] < maxDeliveries {
				continue
			}
			log.Printf("turn-agent: a message is acknowledged after %d failed turns", maxDeliveries)
		}
		delete(r.deliveries, id)
		r.handled[id] = struct{}{}
	}
}

// acknowledge tells the mesh about the messages of committed wakes. The mesh
// refuses a park while one of them is in the inbox. It runs again before each
// park, so one failure is only a log line.
func (r *resident) acknowledge(ctx context.Context) {
	if len(r.handled) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(r.handled))
	if err := r.callMesh(ctx, "ack", map[string]any{"msg_ids": ids}, nil); err != nil {
		log.Printf("turn-agent: session-mesh ack failed: %v", err)
		return
	}
	clear(r.handled)
}

// makeScratch gives the CLI a place for temporary files and caches that shrink
// removes.
func (r *resident) makeScratch() ([]string, error) {
	var env []string
	for name, dir := range map[string]string{"TMPDIR": "tmp", "XDG_CACHE_HOME": "cache"} {
		full := filepath.Join(r.scratchDir(), dir)
		if err := os.MkdirAll(full, 0o700); err != nil {
			return nil, err
		}
		env = append(env, name+"="+full)
	}
	return env, nil
}

// shrink drops all but the workspace and the state directory, and gives free
// memory back, so the checkpoint holds the minimal harness (WAKE-2).
func (r *resident) shrink() error {
	if r.base.historyDir != "" {
		if err := removeHistory(r.base.historyDir); err != nil {
			return fmt.Errorf("remove trial history: %w", err)
		}
		r.base.historyDir = ""
	}
	entries, err := os.ReadDir(r.cfg.WorkDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == filepath.Base(r.stateDir()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(r.cfg.WorkDir, entry.Name())); err != nil {
			log.Printf("turn-agent: a scratch cache stays: %v", err)
		}
	}
	debug.FreeOSMemory()
	return nil
}

// loadRequest replaces the task, and the workspace when the request has one. No
// file of the last workspace stays: the factory drops the changes of an
// orchestrator, and a reviewer must not see a file that the new head deleted. The
// CLI session stays.
func (r *resident) loadRequest(ctx context.Context) error {
	dir := fmt.Sprintf("requests/%04d/", r.request)
	var prompt bytes.Buffer
	found, err := r.client.GetInput(ctx, dir+"prompt.md", &prompt)
	if err == nil && !found {
		err = errors.New("its prompt.md is gone")
	}
	if err != nil {
		return err
	}
	r.base.Prompt = prompt.String()
	if r.base.TargetFiles, err = r.targetFiles(ctx, dir+"target_files.json"); err != nil {
		return err
	}

	var workspace StringOrNamedInputList
	for _, name := range []string{"base.bundle", "patch.bundle", "untracked.tar.gz"} {
		if slices.Contains(r.base.Inputs, dir+name) {
			workspace = append(workspace, name)
		}
	}
	if len(workspace) == 0 {
		return nil
	}

	if r.stripped {
		session, err := r.restoreSession(ctx)
		if err != nil {
			return err
		}
		if err := r.keepSession(session); err != nil {
			return err
		}
	}
	if err := removeContents(r.cfg.WorkspaceDir); err != nil {
		return err
	}
	r.stripped = false
	r.bundle, r.base.BaseSHA = dir+"base.bundle", ""
	a := *r.base
	a.Inputs = workspace
	if err := HydrateWorkspace(ctx, r.cfg.WorkspaceDir, r.scratchDir(), &a, requestInputs{r.client, dir}); err != nil {
		return err
	}
	if workspace[0] != "base.bundle" {
		return nil // files with no repository
	}
	// The patch of this request has the commits after its own base.
	head, err := runGit(ctx, r.cfg.WorkspaceDir, "rev-parse", "refs/factory/base")
	if err != nil {
		return err
	}
	r.base.BaseSHA = strings.TrimSpace(head)
	return nil
}

// targetFiles reads the list of the files that the turn must read. A request
// without the list has no target files: those of an earlier request are not its
// own.
func (r *resident) targetFiles(ctx context.Context, name string) ([]string, error) {
	if !slices.Contains(r.base.Inputs, name) {
		return nil, nil
	}
	var raw bytes.Buffer
	found, err := r.client.GetInput(ctx, name, &raw)
	if err == nil && !found {
		err = errors.New("it is gone")
	}
	var files []string
	if err == nil {
		err = json.Unmarshal(raw.Bytes(), &files)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return files, nil
}

// requestInputs reads the inputs of one request by their plain names.
type requestInputs struct {
	client *ArtifactsClient
	dir    string
}

func (q requestInputs) GetInput(ctx context.Context, name string, dst io.Writer) (bool, error) {
	return q.client.GetInput(ctx, q.dir+name, dst)
}

// parkUntilWork parks until the inbox has a message or the grant has a new
// request. Its error is errRefused when the grant ended.
func (r *resident) parkUntilWork(ctx context.Context) ([]meshMessage, error) {
	if r.failedTurns > 0 {
		r.pause(ctx, min(defaultRetryPause<<min(r.failedTurns-1, 4), maxRetryPause))
	}
	pending := 0
	for ctx.Err() == nil {
		r.acknowledge(ctx)
		postPhase(ctx, r.client, r.base.TurnID, "parking")
		parked, err := r.park(ctx)
		if err != nil {
			return nil, err
		}
		if parked {
			pending = 0
			r.awaitWake(ctx)
		} else if pending++; pending > 1 {
			// The mesh counts a message that it does not show yet.
			r.pause(ctx, time.Second<<min(pending, 6))
		}

		messages, err := r.attachWithRetry(ctx)
		if err != nil {
			return nil, err
		}
		r.client.giveUp = time.Now().Add(startWindow)
		a, err := r.client.GetAssignment(ctx)
		if err != nil && (len(messages) > 0 || errors.Is(err, errRefused)) {
			return nil, err
		}
		r.request = 0
		if err == nil {
			// An abort before this point is not for the next turn.
			r.base.AbortGeneration = a.AbortGeneration
			if n := wake.NewestRequest(a.Inputs); n > r.taken {
				r.request, r.taken, r.base.Inputs = n, n, a.Inputs
			}
		}
		if len(messages) > 0 || r.request > 0 {
			return messages, nil
		}
		r.stripIfIdle(ctx)
	}
	return nil, ctx.Err()
}

// pause waits, and reads the inbox so that the mesh keeps the session: it ends
// one that makes no call for about a minute, with its messages.
func (r *resident) pause(ctx context.Context, d time.Duration) {
	for d > 0 && ctx.Err() == nil {
		step := min(d, r.opts.inboxInterval)
		r.sleep(ctx, step)
		d -= step
		_, _ = r.readInbox(ctx)
	}
}

// park asks the mesh to suspend this actor. It returns false when the inbox has
// messages, and then the actor stays awake (WAKE-3).
func (r *resident) park(ctx context.Context) (bool, error) {
	args := map[string]any{"grace_ms": r.opts.parkGrace.Milliseconds()}
	if r.opts.parkedTTL > 0 {
		args["parked_ttl_s"] = int64(r.opts.parkedTTL / time.Second)
	}
	var parked bool
	err := r.retryMesh(ctx, "park", func() error {
		var answer struct {
			State string `json:"state"`
		}
		if err := r.callMesh(ctx, "park", args, &answer); err != nil {
			// The mesh can have ended an idle session.
			if _, attachErr := r.attach(ctx); attachErr != nil {
				return attachErr
			}
			return err
		}
		switch answer.State {
		case "parked":
			parked = true
		case "inbox_pending":
			parked = false
		default:
			return fmt.Errorf("unknown state %.40q", answer.State)
		}
		return nil
	})
	return parked, err
}

// awaitWake returns when there is work in the grace window, or when the actor runs
// after this window. A suspend freezes this process, so the wall clock is past the
// window when it resumes. It does not attach before that: an attach without work
// would cancel the suspend.
func (r *resident) awaitWake(ctx context.Context) {
	due := r.now().Add(r.opts.parkGrace)
	ctx, arrived := context.WithCancel(ctx)
	defer arrived()
	defer r.watchGrace(ctx, arrived)()

	probes := healthzProbes.Load()
	for ctx.Err() == nil {
		now := r.now()
		switch {
		case now.Before(due):
			probes = healthzProbes.Load()
		case healthzProbes.Load() != probes, !now.Before(due.Add(parkMargin)):
			return
		}
		r.sleep(ctx, parkTick)
	}
}

// watchGrace calls arrived when a message or a request comes in the grace window,
// or when the grant ended. Its calls change nothing, so the suspend stays due. The
// caller must call stop, which ends the calls.
func (r *resident) watchGrace(ctx context.Context, arrived func()) (stop func()) {
	ctx, cancel := context.WithTimeout(ctx, r.opts.parkGrace)
	var watches sync.WaitGroup
	watch := func(next func() (work bool, pause time.Duration)) {
		watches.Go(func() {
			for ctx.Err() == nil {
				work, pause := next()
				if work {
					arrived()
					return
				}
				sleepWithContext(ctx, pause)
			}
		})
	}
	if r.opts.meshURL != "" {
		watch(func() (bool, time.Duration) { return r.messageArrived(ctx) })
	}
	if r.client != nil {
		once := *r.client
		once.giveUp = time.Time{} // One try: the watch has its own pace.
		taken, polls := r.taken, false
		watch(func() (bool, time.Duration) {
			if !polls {
				newest, err := once.WaitRequest(ctx, taken, graceRequestWait)
				if err == nil {
					return newest > taken, graceMinPause
				}
				// An older factory-artifacts does not have the route. A grant that
				// ended refuses each call, and the assignment says so too.
				polls = errors.Is(err, errRefused)
				if !polls {
					return false, gracePoll
				}
			}
			a, err := once.GetAssignment(ctx)
			if err != nil {
				return errors.Is(err, errRefused), gracePoll
			}
			return wake.NewestRequest(a.Inputs) > taken, gracePoll
		})
	}
	return func() {
		cancel()
		watches.Wait()
	}
}

// messageArrived waits for a message to the parked session. An older session-mesh
// refuses this call, and then a message waits for the end of the grace window.
func (r *resident) messageArrived(ctx context.Context) (bool, time.Duration) {
	var answer struct {
		Messages []meshMessage `json:"messages"`
		Pending  int           `json:"pending_count"`
	}
	if err := r.callMesh(ctx, "mesh_inbox", map[string]any{"wait_ms": graceInboxWait.Milliseconds()}, &answer); err != nil {
		return false, gracePoll
	}
	return answer.Pending > 0 || len(answer.Messages) > 0, graceMinPause
}

// attach opens or refreshes the mesh session, with its topics, and reads the
// inbox.
func (r *resident) attach(ctx context.Context) ([]meshMessage, error) {
	if err := r.callMesh(ctx, "attach", map[string]any{}, nil); err != nil {
		return nil, fmt.Errorf("attach: %w", err)
	}
	topics, err := initialMeshTopics(r.base)
	if err != nil {
		log.Printf("turn-agent: SESSION_MESH_TOPICS ignored: %v", err)
	} else if len(topics) > 0 {
		if err := r.callMesh(ctx, "set_topics", map[string]any{"topics": topics}, nil); err != nil {
			return nil, fmt.Errorf("set_topics: %w", err)
		}
	}
	return r.readInbox(ctx)
}

func (r *resident) attachWithRetry(ctx context.Context) ([]meshMessage, error) {
	var messages []meshMessage
	err := r.retryMesh(ctx, "attach", func() (err error) {
		messages, err = r.attach(ctx)
		return err
	})
	return messages, err
}

// readInbox returns the messages that no committed wake had.
func (r *resident) readInbox(ctx context.Context) ([]meshMessage, error) {
	var answer struct {
		Messages []meshMessage `json:"messages"`
	}
	if err := r.callMesh(ctx, "mesh_inbox", map[string]any{}, &answer); err != nil {
		return nil, fmt.Errorf("mesh_inbox: %w", err)
	}
	return slices.DeleteFunc(answer.Messages, func(m meshMessage) bool {
		_, handled := r.handled[m.ID]
		return handled || m.ID == ""
	}), nil
}

func (r *resident) callMesh(ctx context.Context, tool string, args map[string]any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, meshCallTimeout)
	defer cancel()
	return callMeshToolInto(ctx, r.opts.meshURL, tool, args, maxInboxBytes, out)
}

// retryMesh tries call until it works or the mesh is out for meshOutage. The
// mesh answers a call during a suspend with an error, which passes by itself.
func (r *resident) retryMesh(ctx context.Context, name string, call func() error) error {
	end := r.now().Add(meshOutage)
	for attempt := 0; ; attempt++ {
		err := call()
		if err == nil {
			return nil
		}
		wait := min(time.Second<<min(attempt, 5), 30*time.Second)
		if ctx.Err() != nil || r.now().Add(wait).After(end) {
			return fmt.Errorf("session-mesh %s: %w", name, err)
		}
		if attempt == 0 {
			log.Printf("turn-agent: session-mesh %s failed, trying again: %v", name, err)
		}
		r.sleep(ctx, wait)
	}
}

// stripIfIdle removes the workspace after a long idle time, when a copy that
// factory-artifacts returns is equal to it. A frozen process cannot do this, so
// it runs on a wake without work or while the suspend does not come.
func (r *resident) stripIfIdle(ctx context.Context) {
	if r.stripped || r.stripFailed || r.now().Sub(r.idleSince) < r.opts.stripIdle {
		return
	}
	r.client.giveUp = time.Now().Add(startWindow)
	if err := r.strip(ctx); err != nil {
		// Without a proven copy the workspace stays. The next turn tries again.
		r.stripFailed = true
		log.Printf("turn-agent: the idle workspace stays on the disk: %v", err)
		return
	}
	log.Printf("turn-agent: stripped the workspace after %s idle", r.now().Sub(r.idleSince).Round(time.Second))
}

func (r *resident) strip(ctx context.Context) error {
	if r.last == nil || !slices.Contains(r.base.Inputs, r.bundle) {
		return errors.New("no base.bundle to restore it from")
	}
	keepAlive, err := startInboxPoller(ctx, r, nil)
	if err != nil {
		return err
	}
	defer keepAlive.stop()
	restored := filepath.Join(r.scratchDir(), "restored")
	defer os.RemoveAll(r.scratchDir())
	if err := os.MkdirAll(r.scratchDir(), 0o700); err != nil {
		return err
	}
	if err := r.restore(ctx, restored); err != nil {
		return err
	}
	if _, err := r.restoreSession(ctx); err != nil {
		return err
	}
	// The bundle has only the commits of HEAD: not a stash or another branch.
	other, err := runGit(ctx, r.cfg.WorkspaceDir, "rev-list", "--all", "--not", "HEAD", "--max-count=1")
	if err != nil {
		return err
	}
	if strings.TrimSpace(other) != "" {
		return errors.New("it has commits that HEAD does not have")
	}
	want, err := CaptureWorkspace(ctx, r.cfg.WorkspaceDir, r.scratchDir(), r.base.BaseSHA)
	if err != nil {
		return err
	}
	got, err := CaptureWorkspace(ctx, restored, r.scratchDir(), r.base.BaseSHA)
	if err != nil {
		return err
	}
	if want.HeadSHA == "" || got.HeadSHA != want.HeadSHA || !bytes.Equal(got.WIPPatch, want.WIPPatch) ||
		!bytes.Equal(got.UntrackedTarGz, want.UntrackedTarGz) {
		return errors.New("the restored copy differs from it")
	}

	// From here only a full rehydration makes the workspace whole again.
	r.stripped = true
	if err := removeContents(r.cfg.WorkspaceDir); err != nil {
		return err
	}
	return r.keepSession(nil)
}

func (r *resident) rehydrate(ctx context.Context) error {
	if err := removeContents(r.cfg.WorkspaceDir); err != nil {
		return err
	}
	if err := r.restore(ctx, r.cfg.WorkspaceDir); err != nil {
		return err
	}
	session, err := r.restoreSession(ctx)
	if err != nil {
		return err
	}
	if err := r.keepSession(session); err != nil {
		return err
	}
	r.stripped = false
	return nil
}

// restore builds the workspace of the last committed wake in dir. Each wake
// bundles all commits since the base, so the last one is enough.
func (r *resident) restore(ctx context.Context, dir string) error {
	a := *r.base
	a.Inputs = StringOrNamedInputList{"base.bundle"}
	for _, entry := range r.last.Artifacts {
		switch name := path.Base(entry.Name); name {
		case "patch.bundle", "wip.patch", "untracked.tar.gz":
			a.Inputs = append(a.Inputs, name)
		}
	}
	return HydrateWorkspace(ctx, dir, r.scratchDir(), &a, wakeInputs{r.client, r.last, r.bundle})
}

func (r *resident) restoreSession(ctx context.Context) ([]byte, error) {
	if !r.last.SessionArchived {
		return nil, nil
	}
	var buf bytes.Buffer
	found, err := wakeInputs{r.client, r.last, r.bundle}.GetInput(ctx, "cli_state.jsonl.gz", &buf)
	if err == nil && !found {
		err = errors.New("the CLI session is not in the last wake")
	}
	return buf.Bytes(), err
}

// wakeInputs reads the base bundle from the inputs of the turn, and all else
// from the blobs of one committed wake.
type wakeInputs struct {
	client   *ArtifactsClient
	manifest *Manifest
	bundle   string // the name of the base bundle in the inputs
}

func (w wakeInputs) GetInput(ctx context.Context, name string, dst io.Writer) (bool, error) {
	if name == "base.bundle" {
		return w.client.GetInput(ctx, w.bundle, dst)
	}
	for _, entry := range w.manifest.Artifacts {
		if path.Base(entry.Name) != name {
			continue
		}
		var buf bytes.Buffer
		found, err := w.client.GetBlob(ctx, entry.Name, &buf)
		if err != nil {
			return false, err
		}
		if !found {
			return false, fmt.Errorf("%s is gone", entry.Name)
		}
		if sum := sha256.Sum256(buf.Bytes()); hex.EncodeToString(sum[:]) != entry.SHA256 {
			return false, fmt.Errorf("%s has another SHA-256", entry.Name)
		}
		_, err = dst.Write(buf.Bytes())
		return true, err
	}
	return false, nil
}

func removeContents(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
