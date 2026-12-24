# session-mesh alerts

Alerts for the `session-mesh` control plane scraped in namespace `session-mesh`:

| Alert | Condition |
| --- | --- |
| `SessionMeshAuditOutage` | The audit sink returned `unavailable` during the last 5 minutes |
| `SessionMeshRevocationCutSlow` | p99 stream revocation latency exceeds 15 seconds |
| `SessionMeshIdpLagHigh` | Maximum identity propagation lag exceeds 10 seconds |
| `SessionMeshWakeCircuitOpen` | A broker opened its provisioner wake circuit |
| `SessionMeshMeterLedgerOutage` | A meter reservation returned `unavailable` during the last 5 minutes |
| `SessionMeshOverloadHigh` | Combined MCP and ingress HTTP 429 rate exceeds 5 per second |
