# Alert rules

One file holds one rule group, and the group has the name of the file.
Prometheus loads every rule file: `rule_files` in
[`prometheus.yml`](../prometheus.yml) is a glob on the mounted
`prometheus-rules` ConfigMap. The
[Alerts section](../../../../README.md#alerts) of the factory cluster README
has the Discord path and the runbooks.

| File | Holds |
| --- | --- |
| `<group>.yml` | The rule group |
| `<group>_test.yml` | Its promtool tests, with one sample a minute |
| `<group>_30s_test.yml` | Optional tests on the production 30 s rule grid |
| `<group>.md` | The alerts of the group and when each one fires |

| Alert | Fires when |
| --- | --- |
| [FactoryReviewerGitHubFailing](reviewer-github.md) | A binding exceeds 30 failed pull request head reads per 15 minutes for 15 minutes. |
| [FactoryReviewStarved](reviewer-starved.md) | A green head has no review 2 hours after its push, past the reviewer's 45-minute aging, for 15 minutes. |

| Review session alert | Runbook |
| --- | --- |
| [FactoryReviewSessionDeletesFailing](review-session-deletes.md) | [Inspect sessions and actors](https://factory-runbooks.jomcgi.dev/FactoryReviewSessionDeletesFailing) |

## Add an alert

Add a new alert as a new group in new files. Two PRs that add alerts then
change different files and do not conflict. Put an alert in an existing file
only when it reads a recording rule of that group.

1. In the owning project’s subdirectory, write `<group>.yml` with one group named `<group>`. Follow
   [Writing an alert](../../../../README.md#writing-an-alert).
2. Write `<group>_test.yml` with `rule_files: [<group>.yml]`.
3. Add `<group>.yml` to that directory's `kustomization.yaml` in name order.
   For a new project, register its directory under `components` in
   [the parent kustomization](../kustomization.yaml).
4. Write `<group>.md` in this runbook directory with one table row for each alert.
5. Add the alert's JSON page to the Grafana runbooks ConfigMap and link its
   URL from the rule annotation and the [alert table](../../../../README.md#alerts).
   The page's `check` must say Fail while the alert's condition is true. It
   must not say Pass when Prometheus has no samples.

The Bazel targets take the new files from a glob.
`//projects/home-cluster/platform/prometheus/resources:rules_test` runs
promtool on every rule file and test file.
`//projects/home-cluster/platform/prometheus/stack:rollout_test` checks the
list, the mount, the group name, the annotations and the labels.
`//projects/home-cluster/platform/grafana/resources:runbook_checks_test`
replays every test file against the pages of its alerts.

The scrape group is staged in `../staged-rules/`. Move its rule and test to
`rules/home-cluster/` and register it in that component after all three Cilium scrape jobs are healthy.

| Scrape alert | Fires when |
| --- | --- |
| [`ScrapeTargetDown`](scrape.md) | A job has failing scrapes for 15 minutes. |
| [`ScrapeJobMissing`](scrape.md) | A required job has no discovered target for 15 minutes. |
