# `factory-dispatch` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryConnectorStalled` | Runnable runs of the v1 connector waited 30 min without an accepted send (critical) |

Factory v2 replaced the connector, and nothing exports its metrics now. So this
alert cannot fire. It stays until its invariant `HOME-571-1` is retired
([HOME-2513](https://factory-plan.jomcgi.dev/factory/issue/HOME-2513)). The
alerts for v2 are in [factory-v2](factory-v2.md),
[factory-v2-runs](factory-v2-runs.md) and [actor-starts](actor-starts.md).
