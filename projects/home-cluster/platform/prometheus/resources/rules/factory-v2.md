# factory-v2 alerts

Alerts for the Factory v2 control plane scraped in namespace `factory`:

| Alert | Condition |
| --- | --- |
| `FactoryV2WorkerDown` | Fewer than 6 `factory-v2-worker` targets are up for 5 minutes |
| `FactoryV2ArtifactsDown` | `factory-artifacts` target is down for 5 minutes |
| `FactoryV2ArtifactsIntsecDown` | `factory-artifacts-intsec` target is down for 5 minutes |
| `FactoryV2TemporalDown` | `temporal-server` target is down for 5 minutes |
