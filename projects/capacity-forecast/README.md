# Capacity forecast

Capacity forecast runs two read-only workloads on the factory cluster:

- A Timestral 5M worker publishes p90 memory forecasts for Hindsight pods
  (`hindsight`), and a rolling p90 baseline for comparison in Grafana.
- A weekly CronJob compares memory requests with seven days of use. It reports
  the changes that it recommends and applies none.

Read the last four weekly reports:

```sh
KUBECONFIG=~/.kube/factory-sessions.yaml kubectl -n capacity-forecast logs \
  -l app.kubernetes.io/component=recommender --tail=-1 --prefix
```

Each line is one container. Its `action` is `change`, `keep`, `hold` or
`error`, and `holds` gives the reason for the last two. `gate` says why the
Timestral shadow keeps a change out of the tracker, and `scores` has the
numbers. An `extra` score is Timestral minus the baseline, and
`extra_surplus_mib` is the upper 95% bound of that difference.

See [Architecture](ARCHITECTURE.md) for the data flow and rollout checks.
