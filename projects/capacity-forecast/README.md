# Capacity forecast

A weekly CronJob on the factory cluster compares the memory requests of steady
services with seven days of use. It reports the changes that it recommends and
applies none.

Read the last four weekly reports:

```sh
KUBECONFIG=~/.kube/factory-sessions.yaml kubectl -n capacity-forecast logs \
  -l app.kubernetes.io/component=recommender --tail=-1 --prefix
```

Each line is one container. Its `action` is `change`, `keep`, `hold` or
`error`, and `holds` gives the reason for the last two. To add a container, add a
row to `recommender.workloads` in [values.yaml](chart/values.yaml).

See [Architecture](ARCHITECTURE.md) for the rules and their reasons.
