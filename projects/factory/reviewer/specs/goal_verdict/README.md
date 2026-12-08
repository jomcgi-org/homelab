# Goal-check role verdict extraction and retry

`goal_verdict.tla` models how the reviewer extracts a goal-check reply from
kagent task artifacts ([`report.go`](../../review/report.go)), parses mounted
role acceptance verdicts such as `CODER-1` ([`goal.go`](../../review/goal.go)),
and decides whether to publish a verdict or hold the head for retry.

`TestGoalVerdictReplaysTheModel` in
[`goal_verdict_replay_test.go`](../../review/goal_verdict_replay_test.go)
replays the same cases against the Go implementation.

## Invariants

| Invariant | Plain English | Broken config |
| --- | --- | --- |
| `NoFalseDefectOnPassingPR` | A PR that meets both issue and role criteria is never blocked as a PR defect by formatting or artifact narration. | `parse_as_defect` |
| `ValidReplyNotCorrupted` | A valid final text artifact (plain or punctuated) is never corrupted by an earlier narration artifact. | `concat_artifacts` |
| `RealBlockerNeverPasses` | Real issue and role blockers never pass, and a real issue blocker is never dropped into advisory unavailable when a role line is malformed. | |
| `RetriesBounded` | Retry holds never exceed `MaxGoalRetries`. | |
| `TypeOK` | Variables stay in their domains. | |

## Configs

| Config | `Bug` | Expect |
| --- | --- | --- |
| `goal_verdict.cfg` | `none` | pass |
| `goal_verdict_witness.cfg` | `none` | fail `NoPunctuatedPass` |
| `goal_verdict_bug_parse_as_defect.cfg` | `parse_as_defect` | fail `NoFalseDefectOnPassingPR` |
| `goal_verdict_bug_concat_artifacts.cfg` | `concat_artifacts` | fail `ValidReplyNotCorrupted` |
