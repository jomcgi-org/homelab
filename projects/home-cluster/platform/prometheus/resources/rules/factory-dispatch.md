# `factory-dispatch` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryWorkerWaitNotHolding` | The connector's send wait recorded a `timeout` or `unknown` in the last 15 min: a send went with no free worker, or with no fresh capacity row. A pool at zero can then fail the send with "no worker has room". Check the reaper and the pool's HPA ([verify steps](../../../../../factory/ARCHITECTURE.md#worker-pool-autoscaling)). It stays on for 15 min more, so bursts with short gaps are one alert |
