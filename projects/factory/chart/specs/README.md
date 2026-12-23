# INTSEC finding sync spec

`semgrep_sync.tla` models how [`semgrep_sync.py`](../files/semgrep_sync.py)
mirrors one Semgrep secret finding into the INTSEC project of the tracker and
sends its Discord alert.

**Nothing runs this script today.** Its CronJob went away with the v1 factory,
and the v2 pass `semgrep-sync` does nothing yet (HOME-2507). The model, the
tests and the script are the contract for the v2 port.

**A clean model check proves the model, not the script.**
[`semgrep_sync_replay_test.py`](../semgrep_sync_replay_test.py) runs the
counterexample of each bug config on the real script. It checks the invariants
after every step. A change to the script updates the model and the replay in
the same PR.

## What is modelled

One run polls, sends the alert that it still owes, and then writes:

```mermaid
stateDiagram-v2
    [*] --> drain: Poll reads the listing and the board, saves the record
    drain --> save: Drain, the finding has no issue
    save --> post: SaveEntry
    post --> alert: Post
    alert --> [*]: AlertNew
    drain --> patch: Drain, the issue must open or close
    drain --> twins: Drain, two issues are open
    patch --> twins: Patch
    twins --> [*]: CloseTwin
    drain --> [*]: Drain, nothing to change
```

Two runs can overlap. A run can die at any step, the disk can be full, the node
can lose power, Alertmanager can restart, a listing can be short, and a POST can
commit after its run gave up on it. Nothing bounds how often.

## Rules

Invariants are in [`semgrep_sync.tla`](semgrep_sync.tla), tests in
[`semgrep_sync_test.py`](../semgrep_sync_test.py).

| Rule | Stated by |
| --- | --- |
| An alert goes out only after its issue exists. | `AlertNeedsIssue` |
| A new secret gets an outbox entry, on the disk, before the POST of its issue. The entry goes only when Alertmanager held the alert past `group_wait`. An entry without an issue stays. | `AlertStaysOwed` |
| A run that Alertmanager answers leaves no alert unsent. A damaged entry gives an alert without details. | `CleanRunAlerts` |
| An issue closes on a missing finding only when two polls, at least ten minutes apart, and each poll between them miss it. The retry of a failed run is too soon. | `CloseNeedsTwoPolls` |
| Each poll removes the old record and saves its own before any write. A run that cannot save it acts on no missing row. | `CloseNeedsTwoPolls` |
| The open, oldest issue of a finding counts, and its other open issues close. A failed write, a failed alert or a full disk stops no other finding. | `CleanRunMirrors` |
| An Alertmanager that does not answer costs a run one timeout, however many alerts it owes. | `test_owed_alert_waits_for_no_other_one` |
| A run that failed names each finding that failed. | `test_failed_run_names_each_failure` |
| A Dependabot alert that no Supply Chain row covers also needs two such polls. | `test_uncovered_high_alerts_give_one_issue_per_advisory` |
| A Semgrep or tracker read that fails stops the run before any write. A GitHub read that fails changes no Dependabot issue. | `test_unreadable_listing_writes_nothing`, `test_no_dependabot_answer_changes_no_dependabot_issue` |
| A product with no rows closes nothing. | `test_gone_findings_close_when_two_polls_agree` |
| Secrets go first. | `test_mirror` |

Discord gets each alert at least once. It can get the same alert again after a
restart of Alertmanager.

`TypeOK` and `NeverStuck` guard the model: a run can always start, and a run
that started can take its next step.

| Config | Broken rule | Expect |
| --- | --- | --- |
| `semgrep_sync.cfg` | none | pass, 69,067 distinct states |
| `semgrep_sync_witness.cfg` | none | `NoFullLife` violated |
| `..._bug_twins_stop_run.cfg` | A second issue stops every run. | `CleanRunMirrors` violated |
| `..._bug_error_stops_run.cfg` | A failed write stops the run. | `CleanRunMirrors` violated |
| `..._bug_outage_stops_run.cfg` | An alert that fails stops the run. | `CleanRunMirrors` violated |
| `..._bug_record_stops_run.cfg` | A run that cannot save its record stops. | `CleanRunMirrors` violated |
| `..._bug_damage_stops_run.cfg` | A damaged entry stops the run. | `CleanRunAlerts` violated |
| `..._bug_one_poll_closes.cfg` | One short listing closes an issue. | `CloseNeedsTwoPolls` violated |
| `..._bug_retry_counts.cfg` | The retry of a failed run counts as the second poll. | `CloseNeedsTwoPolls` violated |
| `..._bug_stale_record.cfg` | A poll that lists the finding leaves the old record. | `CloseNeedsTwoPolls` violated |
| `..._bug_no_fsync.cfg` | The entry is not on the disk. | `AlertStaysOwed` violated |
| `..._bug_drop_unposted.cfg` | A run drops an entry without an issue. | `AlertStaysOwed` violated |
| `..._bug_send_once.cfg` | The entry goes when Alertmanager accepts the alert. | `AlertStaysOwed` violated |
| `..._bug_confirm_early.cfg` | The entry goes when Alertmanager holds the alert, however short. | `AlertStaysOwed` violated |
| `..._bug_alert_first.cfg` | The alert goes out before the POST. | `AlertNeedsIssue` violated |

## Assumptions

[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its
symbol, and [`tla-manifest.lock.json`](tla-manifest.lock.json) holds the
hashes ([procedure](../../../../bazel/tla/README.md#code-anchors)).

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | Discord has an alert that Alertmanager held for `GROUP_WAIT`. A relay that is down for longer, and then a restart of Alertmanager, can still lose it. | `send_alert` |
| A2 | Two runs are less than `ALERT_LIFE` apart. After a longer gap Discord gets the alert twice. | `send_alert` |
| A3 | A file that was synced survives a power loss. | `save` |
| A4 | The board shows each issue that committed before the read. | `reconcile` |
| A5 | The clocks of two runs and of Alertmanager differ by less than a minute. | `reconcile`, `send_alert` |

## Not modelled

- Listings that stay short for ten minutes. They close a live issue, and the
  next full listing opens it again.
- A run that overlaps another one, or dies, inside `Poll`. The older listing
  can then count last, or not at all. So a close can come one poll late, or
  although a poll between the two short listings showed the finding.
- Two runs inside one alert. They send equal alerts, and Alertmanager merges
  them.
- A read that fails for ever, also for one issue. It stops every run.
- An entry whose issue never comes. It stays on the disk, because a run cannot
  tell that its POST is dead.
- Archived issues, the 409 of a linked issue, and the alert for refused
  Semgrep access. The unit tests cover them.
- Liveness.

## Run

```
ci test -- //projects/factory/chart/specs/...
ci test -- //projects/factory/chart:semgrep_sync_replay_test //projects/factory/chart:semgrep_sync_test
```

Each config has a `tlc_test` and an `_everystate` sibling. To replay a new
counterexample, write its actions as a schedule in
`semgrep_sync_replay_test.py`: `Poll 1 open, Drain 1, Post 1 lost`. The first
number is the run. The last word is the answer that the run gets, and
[`semgrep_sync_world.py`](../semgrep_sync_world.py) lists the answers.
