# INTSEC finding sync spec

`semgrep_sync.tla` models how [`semgrep_sync.py`](../files/semgrep_sync.py)
mirrors one Semgrep secret finding into the INTSEC project of the tracker and
sends its Discord alert.

**Nothing runs this script today.** Its CronJob went away with the v1 factory,
and the v2 pass `semgrep-sync` does nothing yet (HOME-2507). The model, the
tests and the script are the contract for the v2 port.

**A clean model check proves the model, not the script.**
[`semgrep_sync_replay_test.py`](../semgrep_sync_replay_test.py) runs the
counterexample of each bug config on the real script, and 150 random schedules.
It checks the invariants after every step. A change to the script updates the
model and the replay in the same PR.

## What is modelled

One run polls, sends the alert that it still owes, and then writes:

```mermaid
stateDiagram-v2
    [*] --> drain: Poll reads the listing and the board, saves the record
    drain --> save: Drain, the finding needs an issue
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
| An open secret needs an issue. So does an open SAST finding that is high or critical, and an open Supply Chain finding that is reachable, always reachable or conditionally reachable. | `test_mirror`, `test_sca_reachability_qualifies` |
| An alert goes out only after its issue exists. | `AlertNeedsIssue` |
| A new secret gets an outbox entry, on the disk, before the POST of its issue. The entry goes only when Alertmanager held the alert for `GROUP_WAIT`. An entry without an issue stays. | `AlertStaysOwed` |
| A run that Alertmanager answers leaves no alert unsent. A damaged entry gives an alert without details. | `CleanRunAlerts` |
| A secret with an outbox entry gets its issue and its alert, also when it is fixed, ignored or removed by then. The next run closes the issue. | `CleanRunAlerts`, `test_owed_alert_goes_out_in_each_closed_state` |
| A closed secret without an entry gets neither. A secret that no run saw open has no entry. | `test_state_opens_closes_or_keeps_an_issue` |
| An issue closes on a missing finding only when two polls, at least ten minutes apart, and each poll between them miss it. The retry of a failed run is too soon. | `CloseNeedsTwoPolls` |
| The ten minutes run from the last read of one poll to the first read of the next one. | `test_slow_reads_are_no_gap_between_two_polls` |
| A poll between them that lists the finding, in any state, starts the wait again. | `test_poll_that_lists_the_finding_starts_the_wait_again` |
| A Dependabot issue opens, opens again or closes only when two such polls agree. | `test_dependabot_issue_changes_when_two_polls_agree` |
| Each poll removes the old record and saves its own before any write. A run that cannot save it acts on no missing row. | `CloseNeedsTwoPolls` |
| The open, oldest issue of a finding counts. Its other open issues are twins, and they close at once, also without a listing. | `CleanRunMirrors`, `test_no_dependabot_answer_changes_no_dependabot_issue` |
| A failed write, a failed alert or a full disk stops no other finding. | `CleanRunMirrors` |
| An Alertmanager that does not answer costs a run one timeout, however many alerts it owes. | `test_owed_alert_waits_for_no_other_one` |
| A run that failed names each finding that failed. | `test_failed_run_names_each_failure` |
| A Semgrep or tracker read that fails stops the run before any write. | `test_unreadable_listing_writes_nothing`, `test_unreadable_board_writes_nothing` |
| A Supply Chain row, in any state and reachable or not, covers each Dependabot alert for the same ecosystem, package and advisory ID. A row without an ecosystem, a package or an ID covers nothing. | `test_supply_chain_row_covers_an_alert`, `test_ecosystem_names_match_semgrep`, `test_pypi_names_match_after_pep_503_normalisation` |
| An advisory needs one Dependabot issue while an open alert of it is high or critical and no Supply Chain row covers that alert. | `test_uncovered_high_alerts_give_one_issue_per_advisory`, `test_covered_alert_hides_no_other_alert_of_its_advisory` |
| No Dependabot issue changes when a GitHub read fails, or when the script cannot read one of the alerts or Supply Chain rows. | `test_no_dependabot_answer_changes_no_dependabot_issue` |
| A Semgrep row that the script cannot read keeps its issue as it is, and the run names it. | `test_unreadable_finding_keeps_its_issue`, `test_random_listings` |
| An open SAST row or a Dependabot alert whose severity is not `low`, `medium`, `high` or `critical` counts as unreadable, because it can be high. | `test_unreadable_finding_keeps_its_issue`, `test_no_dependabot_answer_changes_no_dependabot_issue` |
| A missing row closes nothing when its product lists no row on `main`, or a row without a readable ID. | `test_gone_findings_close_when_two_polls_agree`, `test_row_without_a_readable_key_closes_nothing` |
| Only a row that names this repository and `main` counts. | `test_mirror` |
| A secret in an unknown state is open. Another finding in a state that is neither open nor closed keeps its issue as it is. | `test_state_opens_closes_or_keeps_an_issue` |
| A Semgrep or tracker read goes again after a 5xx, a 429 or no answer. A write goes again only after a 429, which had no effect. | `test_only_a_safe_request_goes_again` |
| No key follows a redirect. | `test_no_key_follows_a_redirect` |
| An issue counts only when the sync created it, it has the label `semgrep`, and its first line names the finding. | `test_issue_of_somebody_else_does_not_count` |
| Refused Semgrep access gives one alert for each outage, and the run reads no board. A damaged outage file costs one more alert. | `test_auth_outage_alerts_once_before_board_access`, `test_damaged_outage_file_costs_one_alert` |
| Secrets go first. | `test_mirror` |

Discord gets each alert at least once. It can get the same alert again after a
restart of Alertmanager.

`TypeOK` and `NeverStuck` guard the model: a run can always start, and a run
that started can take its next step.

| Config | Broken rule | Expect |
| --- | --- | --- |
| `semgrep_sync.cfg` | none | pass, 71,671 distinct states |
| `semgrep_sync_witness.cfg` | none | `NoFullLife` violated |
| `..._bug_twins_stop_run.cfg` | A second issue stops every run. | `CleanRunMirrors` violated |
| `..._bug_error_stops_run.cfg` | A failed write stops the run. | `CleanRunMirrors` violated |
| `..._bug_outage_stops_run.cfg` | An alert that fails stops the run. | `CleanRunMirrors` violated |
| `..._bug_record_stops_run.cfg` | A run that cannot save its record stops. | `CleanRunMirrors` violated |
| `..._bug_damage_stops_run.cfg` | A damaged entry stops the run. | `CleanRunAlerts` violated |
| `..._bug_fixed_stays_silent.cfg` | The entry of a secret that is fixed by now gives no alert. | `CleanRunAlerts` violated |
| `..._bug_one_poll_closes.cfg` | One short listing closes an issue. | `CloseNeedsTwoPolls` violated |
| `..._bug_retry_counts.cfg` | The retry of a failed run counts as the second poll. | `CloseNeedsTwoPolls` violated |
| `..._bug_stale_record.cfg` | A poll that lists the finding leaves the old record. | `CloseNeedsTwoPolls` violated |
| `..._bug_no_fsync.cfg` | The entry is not on the disk. | `AlertStaysOwed` violated |
| `..._bug_drop_unposted.cfg` | A run drops an entry without an issue. | `AlertStaysOwed` violated |
| `..._bug_send_once.cfg` | The entry goes when Alertmanager accepts the alert. | `AlertStaysOwed` violated |
| `..._bug_confirm_early.cfg` | The entry goes when Alertmanager holds the alert, however short. | `AlertStaysOwed` violated |
| `..._bug_alert_first.cfg` | The alert goes out before the POST. | `AlertNeedsIssue` violated |

## Before the port runs

#10598 removed two settings that the alerts need. The port must add both for its
own pod.

| Setting | Without it |
| --- | --- |
| Port 9093 open to the pod, in the [policy of Alertmanager](../../../home-cluster/platform/prometheus/resources/network-policy.yaml) and in the egress policy of the pod | No alert goes out. |
| A [route](../../../home-cluster/platform/prometheus/stack/alertmanager.yml) for `SemgrepNewSecret` and `SemgrepAuthenticationFailed` to `relay-no-resolved`, with `group_by: ["..."]` | Assumption A1 is false. |

The default route puts all new secrets in one group, and a second secret there
can wait 5 minutes (`group_interval`). A run that comes after 2 minutes
(`GROUP_WAIT`) drops its entry. A restart of Alertmanager then loses the alert
silently.

A `GROUP_WAIT` of 7 minutes also makes A1 true on the default route. But Discord
then shows an open secret as resolved after `ALERT_LIFE`.

## Assumptions

[`tla-manifest.toml`](tla-manifest.toml) maps each ID and each action to its
symbol, and [`tla-manifest.lock.json`](tla-manifest.lock.json) holds the
hashes ([procedure](../../connector/specs/README.md#code-anchors)).

| ID | Assumption | Code |
| --- | --- | --- |
| A1 | Discord has an alert that Alertmanager held for `GROUP_WAIT`. This is false today ([why](#before-the-port-runs)). A relay that is down for longer, and then a restart of Alertmanager, can still lose the alert. | `send_alert` |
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
- An entry without an issue, when no listing shows its secret any more. It stays
  on the disk, because its POST can still commit, and its alert never goes out.
- A disk that is full on the first run, or when an outage starts. That run stops.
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
