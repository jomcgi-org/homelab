# Steering and stopping a coder session

**No-go for mid-turn delivery on the configured runtime.** The connector sends
A2A JSON-RPC `SendMessage` to `/agents/{namespace}/{name}`. A second user
message with the active context ID, even one targeting the active task ID,
cannot take the occupied actor. It neither appends input nor starts a parallel
turn. After completion, a fresh message ID in that context with no task ID
requests a new task. A matching task waiting for input has a separate resume
path. The Codex driver uses `turn/start` for accepted input.
[Connector](kagent/a2a.go) · [Configured image](../chart/values-homelab.yaml) ·
[Runtime admission](https://github.com/jomcgi-org/kagent/blob/ce4e068bc4a044aee57da5e33d24b4f33db5a46c/go/harness/runtime/a2a/executor.go#L729-L754) ·
[Codex driver](https://github.com/jomcgi-org/kagent/blob/ce4e068bc4a044aee57da5e33d24b4f33db5a46c/go/harness/codex/internal/driver/process.go)

## Observed steering behavior

CI for kagent `ce4e068bc4a0` ran `TestBusyAndCancellation` in the A2A executor
package. The first message enters a runner that blocks until cancellation.
While it is running, a second `Execute` with a fresh task ID returns
`errBusy`. The runner is entered only once (a second entry would close the
same channel twice and fail the test). Canceling the first task lets that
runner return. This supports queuing steering for a **new turn** after
completion. The test uses a fake model runner and exercises the real
executor. [Passing job](https://github.com/jomcgi-org/kagent/actions/runs/46127430919/job/140925030386) ·
[Test selection](https://github.com/jomcgi-org/kagent/blob/ce4e068bc4a044aee57da5e33d24b4f33db5a46c/.github/workflows/jomcgi-images.yaml#L30-L38) ·
[Test assertions](https://github.com/jomcgi-org/kagent/blob/ce4e068bc4a044aee57da5e33d24b4f33db5a46c/go/harness/runtime/a2a/executor_test.go#L306-L331)

The admission probe run at the current `8ca835bb6927` pin printed
`active: both sends refused; idle: new task admitted` (exit 0). It also
checks the attempt to target the current task by ID. Both
`Executor.activate` and `TestBusyAndCancellation`
are byte-for-byte identical at the two revisions, so the active-task refusal
still applies.
[Factory pin](https://github.com/jomcgi-org/homelab/blob/d8633f7961bca8b6143a31cb2e06fd00900715c9/projects/factory/deploy/values.yaml) ·
[Admission method](https://github.com/jomcgi-org/kagent/blob/8ca835bb692734915f0562da656ac907f7c1a4d5/go/harness/runtime/a2a/executor.go#L729-L754) ·
[Busy test](https://github.com/jomcgi-org/kagent/blob/8ca835bb692734915f0562da656ac907f7c1a4d5/go/harness/runtime/a2a/executor_test.go#L306-L331)

## Reproduce the admission test

With Git, Go and a checkout of jomcgi-org/kagent as the working directory,
run the following in Bash. This exercises the pinned admission method with
in-memory state and an empty persistence stub. It does not exercise a cluster,
gateway transport or model. Removing the active-state refusal fails the test.

```bash
set -eu
probe=$(mktemp -d)
trap 'rm -rf "$probe"' EXIT
cat > "$probe/main.go" <<'GO'
package main
import ("errors"; "fmt"; "sync")
type taskRef struct { id string }
type activeTask struct { taskRef }
type continuedTurn struct { pending, origin string }
type parkedTask struct { taskRef; continuedTurn }
func (p *parkedTask) matches(r taskRef) bool { return p.taskRef == r }
type Executor struct { mu sync.Mutex; state any }
func (*Executor) restorePending() error { return nil }
var errBusy = errors.New("busy")
GO
git show 8ca835bb692734915f0562da656ac907f7c1a4d5:go/harness/runtime/a2a/executor.go > "$probe/source"
sed -n '/^func (e \*Executor) activate(/,/^}/p' "$probe/source" >> "$probe/main.go"
cat >> "$probe/main.go" <<'GO'
func main() {
    first := &activeTask{taskRef{"first"}}
    second := &activeTask{taskRef{"second"}}
    e := new(Executor)
    if _, err := e.activate(first, false); err != nil { panic(err) }
    for _, resume := range []bool{false, true} {
        target := second
        if resume { target = first }
        turn, err := e.activate(target, resume)
        if turn != nil || err != errBusy || e.state != first { panic("active task displaced") }
    }
    e.state = nil // simulate completion before another send
    if turn, err := e.activate(second, false); turn != nil || err != nil || e.state != second {
        panic("new task refused")
    }
    fmt.Println("active: both sends refused; idle: new task admitted")
}
GO
go run "$probe/main.go"
```

## Proposed connector actions

Authorize Joe's configured Authentik subject server-side. Compare the revision
shown to the operator with the current run revision before accepting either
action. Bind it to the HOME issue, coder attempt, context and task from connector
state. Reject stale actions, including actions racing with reviewer handoff.

For steering, journal the action ID and append the text to the bound HOME
issue once. Show it as queued until the connector confirms delivery. At a
coder turn boundary, recheck ownership and send the text as a user part with
a stable message ID. Reconcile ambiguous sends against task history before
retrying. Expire queued input when its coder attempt ends. Keep the private
comment and message body out of PR prose, reviewer sessions and review prompt
construction. The independent code reviewer already has an issue-text
exclusion test. [Review prompt test](../reviewer/review/issues_test.go)

For Stop, persist stop intent first so retries, queued steering and automatic
redispatch cannot revive the run. Call A2A `CancelTask` for the bound task,
then poll `GetTask` until terminal. On timeout retain stopping state and
reconcile. Cancellation settles a task; session cleanup releases the actor.
Journal cleanup and call gRPC `SessionService.DeleteSession` for the owned
context. Reconcile until the session is gone before reporting release.
The existing finished-session sweep retries deletion. A live worker-capacity
observation remains unverified. [Cancellation client](kagent/a2a.go) ·
[Deletion and reconciliation](dispatch/sessions.go)
