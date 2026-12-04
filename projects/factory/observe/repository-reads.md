# Verify repository reads after rollout

After Joe approves the repository-read rule and it merges, wait for CI to
pin the compatible chart and connector image serving /repository/mcp. Wait
for both pins to land on main, then enable observe.repositoryReads.homelab
in deploy and packaged homelab values through a reviewed change. On that
values PR, inspect the **Helm Manifest Diff** for the new observe bindings
on both Agents, their repository JWT audience, and removal of their
factory-db bindings. Confirm the planner retains its factory-db binding.
Check that `//projects/factory/chart:package_test` passes on the same head.
It compares the packaged and source renders with CI's image pins.
The manifest diff replaces the former render lock (see the Render diff
rule in [the factory review rules](../REVIEW.md)).

Once software-factory is Synced and Healthy with those values, start a
fresh homelab coder run and a fresh homelab reviewer run. In each run use
the observe binding for these checks.

- List tools. Expect metrics, alerts, rollout_status, k8s_get and logs.
  The coder also lists ci_log.
- Call k8s_get with kind pods and namespace factory. Use a returned running
  pod name and container in logs with namespace factory and tail 5. Expect
  pod metadata and an integer lineCount. For a factory connector pod,
  select container `connector`. Its lines array can contain fixed operational
  messages such as `writer acquired`. Use a window covering writer startup
  to verify that message. During a failed startup, `migrations failed; retrying`
  distinguishes a migration failure from a wait for API keys. Error attributes and unrecognized messages are
  omitted. Other containers return counts and an empty lines array.
- Call rollout_status with app software-factory. Expect the Application's
  revision and health. Call alerts with empty arguments and metrics with
  query kube_pod_info. Expect successful responses scoped to the allowed
  namespaces, including an empty alert list when appropriate.
  Request argocd_application_sync_status and rollout_status for factory-db.
  Expect both calls to be denied. Request rollout_status for factory and
  factory-root. Their notReady lists must omit child Applications, including factory-db.
- Call k8s_get for pods in factory-discord and in the other run’s namespace. Expect a namespace denial. Call
  factory_schema through observe. Expect an unknown-tool error. Repeat with
  factory_sql and triage. The reviewer also gets that error for ci_log.
- Confirm neither run lists factory-db, factory_schema or factory_sql. Record
  results without publishing row or log data. From the planner’s existing
  factory-db binding, verify the factory_reader embargo checks before
  recording the outcome.

Reverting the chart and image restores the previous bindings for fresh
runs. These reads create no persistent cluster objects or database rows.
