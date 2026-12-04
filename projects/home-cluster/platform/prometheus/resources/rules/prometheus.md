# `prometheus` alerts

| Alert | Fires when |
| --- | --- |
| `PrometheusRuleEvaluationFailures` | A rule group has failed at least one evaluation in the last 10 min, for 10 min (warning). A failing rule sends none of its alerts |
| `PrometheusMemoryNearLimit` | The Prometheus container's working set is above 85% of its memory limit for 15 min (warning). An out-of-memory kill stops every alert until the pod restarts |
