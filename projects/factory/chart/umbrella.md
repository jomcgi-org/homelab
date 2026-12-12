# Umbrella chart

Argo CD installs the factory chart with the homelab binding in `deploy/values.yaml`. The chart renders itsaplan, the broker, connector and reviewer, plus kagent resources for each repository binding. Substrate, Authentik, the edge gateway, Postgres and Garage run as separate installations.

Before removing the Git values source in #7909, render both the published cutover chart and its rollback target with each archive’s own `values-homelab.yaml`. A release without the bundled file cannot render after the switch.

A binding can hold new coder claims until the issue description contains a
countable Done when list. After Joe approves the hold and the supporting chart and connector are deployed, set
`connector.bindings.<name>.criteriaHoldFrom` to the UTC activation timestamp.
Keep the timestamp fixed across restarts. The connector checks claims at or after that timestamp using the reviewer's
parser and verifies the description editor against itsaplan history. Recorded
activation follow-ups and planner filings bypass this check. Removing the
setting releases criteria holds at the next admission poll subject to the
other admission checks. Existing tracker comments and run journals persist.

After rollout, verify the binding with a new ordinary coder claim created at
or after the cutoff. Use an otherwise eligible issue with a brief and no
countable criteria, and leave a coder slot free. Check that the run waits,
posts the criteria reason once across polls, and consumes no slot. Have a
trusted editor add a countable list. On the next admission poll, check that
the same run clears its hold and starts. Record the run and poll evidence in
the activation issue.

**Repository bindings.** kagent runs an Agent's actors in the atespace
named after its namespace, so the binding namespace is also the atespace that
Substrate's credential provider grants. A Harness needs a Substrate
WorkerPool in its own namespace, so each binding has one. Its replicas
are the agent's concurrency, with one actor per worker, unless
[autoscaling](../ARCHITECTURE.md#worker-pool-autoscaling) owns them. kagent sets
one CPU and memory limit for every runtime (`config.runtimeDefaults`), so
each agent's resource limits must equal it, and the chart refuses others. A
worker's capacity is its pod memory limit less a 64Mi reserve, and each actor
books its limit plus the gVisor sentry, so worker pods get 1Gi more memory
than their actor.
Substrate's egress gateway admits actors to the broker's relay and to
`github.com`. Its credential provider reads a binding namespace only through
the chart's RoleBinding and the namespace's `namespacePolicies` entry.

The chart installs CRDs and waits for database readiness before starting the API. It creates repository Agents after the controller is available.
