# Hindsight memory audit, 2026-12-12

This review covers the Homelab and Discord services at main revision `9fc68acec42b00466b6d09e577a2e3722aad9d8f`. The findings describe code paths. Production loss rates and retrieval precision remain unmeasured.

## Which bank can a caller reach?

```mermaid
flowchart LR
  H[Homelab MCP caller] -->|presents binding token| V[Homelab validator]
  V -->|checks bank and operation| B[homelab bank]
  C[Connector] -->|authenticated retain| B
  D[Discord MCP caller] -->|names bank on recall| W[Discord validator]
  W -->|checks bank membership| G[Allowed guild bank]
```

Homelab assigns separate policies for recall, retain and audit. `BindingTenant.authenticate_mcp` requires a known token. `BindingValidator.filter_mcp_tools` intersects the session tools with that binding. The engine hooks also check the operation and effective bank. The connector's separate HTTP route forwards retain to a fixed bank. [projects/hindsight/resources/hindsight.yaml:116-117](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/hindsight.yaml#L116-L117) [projects/hindsight/resources/bindings.py:75-117](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/bindings.py#L75-L117) [projects/hindsight/resources/bindings.py:331-347](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/bindings.py#L331-L347)

Discord grants its MCP binding recall on one configured bank. `RecallBoundary.on_call_tool` requires an explicit bank. `BindingValidator.validate` checks membership at the engine. Both services use the configured database schema during MCP authentication. The binding therefore matters even after authentication succeeds. [projects/hindsight-discord/resources/hindsight.yaml:136-142](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/resources/hindsight.yaml#L136-L142) [projects/hindsight-discord/resources/bindings.py:65-113](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/resources/bindings.py#L65-L113) [projects/hindsight-discord/resources/bindings.py:116-136](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/resources/bindings.py#L116-L136)

Regression coverage includes Homelab's `test_explicit_tool_bank_cannot_override_binding` and Discord's `test_recall_token_cannot_read_a_bank_outside_the_binding`. Discord also tests missing bank arguments and sessions fixed to an allowed bank. [projects/hindsight/boundary_test.py:375-391](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/boundary_test.py#L375-L391) [projects/hindsight-discord/boundary_test.py:267-297](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/boundary_test.py#L267-L297)

## Ranked remediation backlog

### High | Preserve Discord messages during a prolonged retain outage

When retain fails, `Ingestor.flush` returns the unsent groups to the channel. `requeue` prepends them, then calls `trimLocked`. Above the default 500-line limit, trimming discards the oldest lines, including messages that just failed delivery. Those facts can be missing from later recall even after the store recovers. [projects/factory/discord/ingest.go:16-27](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/discord/ingest.go#L16-L27) [projects/factory/discord/ingest.go:194-207](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/discord/ingest.go#L194-L207) [projects/factory/discord/ingest.go:256-268](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/discord/ingest.go#L256-L268) [projects/factory/discord/ingest.go:301-315](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/factory/discord/ingest.go#L301-L315)

Persist overflow by channel before eviction and replay it in message order. Test with a two-line buffer, a blocked retain and two new arrivals. Fail the blocked call, restore the store and verify delivery of every distinct message.

### High | Detect incompatible embeddings of equal width

Both preflights ask the provider for a vector and count stored vectors by column type. With occupied tables, `refused` rejects a different width. A model change that preserves width passes that comparison. If the two models use different vector spaces, new queries can rank old facts incorrectly across the affected bank. [projects/hindsight/resources/preflight.py:114-133](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/preflight.py#L114-L133) [projects/hindsight/resources/preflight.py:146-155](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/preflight.py#L146-L155) [projects/hindsight/resources/preflight.py:168-178](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/preflight.py#L168-L178) [projects/hindsight-discord/resources/preflight.py:114-133](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/resources/preflight.py#L114-L133) [projects/hindsight-discord/resources/preflight.py:146-155](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/resources/preflight.py#L146-L155)

Record the embedding model alongside each indexed corpus. Require a matching model or a verified re-embedding before serving that corpus. Test two model identifiers with identical dimensions against populated storage. Require refusal until the migration records the new identifier.

### Medium | Preserve Homelab retain capacity after transient failures

`prepare_retain` records a timestamp under the binding lock. `RecallBoundary.on_call_tool` then calls the downstream tool. A failed call consumes one of the ten hourly slots for the writable MCP binding. Repeated failures can delay ingestion after the dependency recovers. The quota lives in process memory and restarts clear its history. [projects/hindsight/resources/bindings.py:120-153](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/bindings.py#L120-L153) [projects/hindsight/resources/bindings.py:248-257](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/bindings.py#L248-L257) [projects/hindsight/resources/hindsight.yaml:116-117](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/hindsight.yaml#L116-L117)

Keep the reservation during the call. Release it on a confirmed rejection before enqueueing. With a one-slot binding, reject the first retain before acceptance. Verify that a retry succeeds and simultaneous successful calls still share one slot.

### Medium | Check recall rank against competing facts

Discord's image probe creates a fresh bank and retains one sign. Its `main` accepts the expected code anywhere in the results. An irrelevant first result therefore passes whenever the correct fact also appears. The probe establishes retrieval of the image content but gives no precision estimate. [projects/hindsight-discord/validation/image_probe.py:16-32](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/validation/image_probe.py#L16-L32) [projects/hindsight-discord/validation/image_probe.py:54-75](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/validation/image_probe.py#L54-L75)

Add a second sign for a different locker and ask a question that identifies the first locker. Require its code in the first result. Verify that swapping the two ranked results fails the assertion.

### Low | Keep upstream recall errors legible

Both implementations of `RecallBoundary.on_call_tool` parse the first text block as JSON when structured content is absent. An empty block list or plain-text error can raise a second exception and hide the original diagnostic. [projects/hindsight/resources/bindings.py:256-262](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight/resources/bindings.py#L256-L262) [projects/hindsight-discord/resources/bindings.py:124-136](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/hindsight-discord/resources/bindings.py#L124-L136)

Handle empty and non-JSON responses explicitly. Return a bounded tool error and keep successful recalls inside the untrusted-memory wrapper. Test empty content, plain text and a valid JSON result in each service.
