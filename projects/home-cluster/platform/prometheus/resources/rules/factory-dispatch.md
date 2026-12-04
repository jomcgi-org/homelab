# `factory-dispatch` alerts

| Alert | Fires when |
| --- | --- |
| `FactoryWorkerWaitNotHolding` | The connector's send wait recorded a `timeout` or `unknown` in the last 15 min: a send went with no free worker, or with no fresh capacity row. A pool at zero can then fail the send with "no worker has room". Check the reaper and the pool's HPA ([verify steps](../../../../../factory/ARCHITECTURE.md#worker-pool-autoscaling)). It stays on for 15 min more, so bursts with short gaps are one alert |
| `FactoryStuckTurnDeleteRefused` | kagent refused 3 or more force deletes of stuck turns in 30 min, for 15 min. Each such run keeps its coder slot. On 2026-12-04 the cause was Substrate `DeleteActor` failing with `no atelet pod found on node` (HOME-1516): check that an atelet runs on the actor's node |
| `FactorySessionDeletesRefused` | A kagent session delete has been refused for over an hour, for 15 min. The session keeps its actor and snapshot. Read the ate-api-server `DeleteActor` error for one session |
| `FactoryRecoveryHoldUnattested` | A recovery hold has waited over an hour for a fencing attestation, for 5 min. The connector attests a hold itself when every session it covers is deleted, or idle with only terminal tasks and no quiescence claim (HOME-1557). It gave up after 5 checks, so the evidence is not conclusive. Run `connector recovery inspect <issue>`, fence the session, then attest by hand with `connector recovery confirm-fenced` |
