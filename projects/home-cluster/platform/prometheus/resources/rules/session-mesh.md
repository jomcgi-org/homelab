# session-mesh alerts

Alerts for the `session-mesh` control plane scraped in namespace `session-mesh`:

| Alert | Condition |
| --- | --- |
| `SessionMeshAuditOutage` | The audit sink returned `unavailable` during the last 5 minutes |
| `SessionMeshRevocationCutSlow` | p99 stream revocation latency exceeds 15 seconds |
| `SessionMeshEnvoyLeaseDown` | An Envoy sidecar has held no control lease for 1 minute |
| `SessionMeshIdpLagHigh` | Maximum identity propagation lag exceeds 10 seconds |
| `SessionMeshWakeCircuitOpen` | A broker opened its provisioner wake circuit |
| `SessionMeshMeterLedgerOutage` | A meter reservation returned `unavailable` during the last 5 minutes |
| `SessionMeshMeterBudgetLow` | A funded account prefix had less than $20 left to reserve for 5 minutes |
| `SessionMeshMeterBudgetExhausted` | `broker-meter` refused a call during the last 5 minutes because a tenant or atespace account is empty or missing. The limits of one turn, user or work item do not alert |
| `SessionMeshMeterOveragePending` | A charge above an estimate waited for the meter for 30 minutes |
| `SessionMeshMeterUsageBacklog` | More than 50 committed usage events waited for delivery for 5 minutes |
| `SessionMeshOverloadHigh` | Combined MCP and ingress HTTP 429 rate exceeds 5 per second |
