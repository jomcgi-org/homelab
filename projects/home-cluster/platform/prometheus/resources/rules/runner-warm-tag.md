# runner-warm-tag alerts

| Alert | Fires when |
| --- | --- |
| `RunnerWarmTagStale` | For 1 hour an `ate-ci-runner` pool has no ready warm tag (`ate_ci_runner_warm_tag_timestamp_seconds == 0`) or its active warm tag is older than 24 hours (warning). |

`tag-refresh` exits 0 without starting an actor when pre-flight disk, I/O, or
active-runner guards are tight. This alert catches prolonged skips or failed
promotions before warm CI runners drift far behind `main`.

Inspect the latest `tag-refresh` Jobs in namespace `ate-system`:

```bash
kubectl -n ate-system get jobs -l app.kubernetes.io/component=tag-refresh --sort-by=.metadata.creationTimestamp
kubectl -n ate-system logs -l app.kubernetes.io/component=tag-refresh --tail=50
```
