# Read-only database federation for personal-mcp

Start with one named tool backed by one database view. Each database owner can then review the rows, fields and query cost before Bosun gains access. The recommendations below describe design choices. Live grants and network reachability were not verified.

## Current request path

```mermaid
flowchart LR
    G[Substrate egress gateway] -->|POST /mcp with actor JWT| M[personal-mcp]
    M -->|Fetch verification keys| I[Substrate identity provider]
    M -->|GET /api/states| H[Home Assistant]
```

The chart stages the service at zero replicas with an empty atespace allowlist. In `run`, the verifier receives the issuer, audience, CA and allowed atespaces. The only backend credentials passed to `Reader` belong to Home Assistant. [Chart defaults](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/chart/values.yaml#L13-L59), [run](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/cmd/personal-mcp/main.go#L115-L139).

`Handler.call` dispatches three typed tools. Each uses the Home Assistant reader. There is no SQL tool or database selector in the dispatch table. [Handler.call](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/mcp.go#L180-L217), [Reader.FetchStates](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/ha.go#L91-L119).

## High priority: isolate each database login

Give each source a dedicated login with CONNECT on its database, USAGE on a reporting schema and SELECT on named views. Keep view ownership separate from the login. Audit effective privileges through PUBLIC and inherited roles. Set a fixed source for each tool and bind its filter parameters. Each additional source then costs a credential and a migration, while revocation can target one source.

The archive's `Reader.SQL` already selects a connection from a configured map after checking the server. Reusing the connector's Bosun roles would carry different visibility rules. Its `grant_factory_sql_readers` grants relation access across much of the public schema. Its row policy distinguishes the two Bosun logins by session identity. [Reader.SQL](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/discord/archive/sql.go#L50-L62), [relation grants](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/connector/migrations/HOME-1770_outbox_error_grants.sql#L9-L30), [row policy](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/connector/migrations/HOME-1170_gloves_off_rows.sql#L20-L30).

Check a fresh database after applying migrations. Connect as the actual service login and read a permitted fixture through its view. Assert that base-table reads and writes fail. Verify that a second tenant's fixture stays absent. Repeat after creating a new table to catch broad default grants.

## High priority: constrain the returned schema

Publish explicit view columns and map each result to a typed MCP response. Read structured or free-text fields only when the tool needs them. The connector explicitly excludes `outbox.last_error` from a column grant. A table-wide grant would defeat that exclusion. [Column grants](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/connector/migrations/HOME-1770_outbox_error_grants.sql#L47-L52).

`Handler.render` redacts strings after serialization and caps the text response. A new field could contain private data that matches no redaction pattern. Explicit projection costs a view migration when callers need another field. It also keeps a newly added source column outside the response until reviewed. [Handler.render](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/mcp.go#L247-L277).

Add a fixture column with a distinctive value. Compare the login's readable columns with the expected inventory. Assert that both text and structured responses omit the value. Exercise an oversized response separately to cover truncation.

## High priority: allow Bosun's route at both ends

Bosun's homelab configuration names each MCP endpoint, JWT audience and tool list. The gateway has destination-specific egress rules. Forks also have an explicit host list. On the receiving side, the personal-mcp chart admits the gateway on its service port. Its egress rules select Home Assistant and the identity provider. [Bosun bindings](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/deploy/values.yaml#L1040-L1065), [gateway policy](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/substrate/resources/network-policy.yaml#L321-L340), [fork host list](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/home-cluster/platform/substrate/resources/kustomization.yaml#L220-L225), [personal-mcp policy](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/chart/templates/networkpolicy.yaml#L16-L44).

Bind only the homelab caller to the service with audience `personal-mcp` and the intended tool names. Pair gateway egress with the service's existing ingress selector. Set the matching atespace in the verifier. Keep fork access a separate decision. For each database, pair personal-mcp egress with database ingress on the selected endpoints and port. This requires coordination across both workload owners and limits which pods can reach the reader.

Render the caller binding and both policies. Compare namespace, pod labels, audience and ports. In staging, call one tool through the gateway. Check that a different atespace is refused and that an unrelated pod cannot connect to the database.

## Medium priority: bound work before rendering results

`Handler.call` sets a 30-second deadline. The default Home Assistant client sets 15 seconds and `FetchStates` limits the body to 16 MiB. These limits cover the HTTP path. A database backend needs a server-side budget and a bound on rows scanned into memory. [Handler.call](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/mcp.go#L180-L195), [Reader.httpClient and FetchStates](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/personal-mcp/ha.go#L79-L119).

Use the archive's 10-second statement timeout as a starting value. Its `Reader.SQL` begins a read-only transaction, sets the timeout locally and passes a cancellable context to the query. Bound rows and bytes while reading. Give each source a bounded pool and share the outer deadline across sources. Slow reports may time out, and busy callers may wait for a connection. [Archive limits](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/discord/archive/sql.go#L16-L26), [Reader.SQL](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/discord/archive/sql.go#L72-L106).

In a disposable database, run a slow fixture under a shortened timeout. Check that the server cancels it and the next call can reuse the pool. Hold one pool slot and verify the waiting caller respects its deadline. Test an oversized row as well as many small rows.

## Low priority: defer cross-source joins

Keep each first-generation tool scoped to one source, following the archive's per-server connection selection. This gives each result a single privilege boundary. It costs callers a second request for comparisons and provides no shared snapshot across databases. If a combined tool becomes necessary, expose the source and observation time per result. Test with one unavailable source and require the response to identify the missing data. [Archive SQLArgs and SQLResult](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/discord/archive/sql.go#L28-L42), [Reader.SQL](https://github.com/jomcgi-org/homelab/blob/0c802b6ce5fde8920deab1b42f02ebe7c7db38e5/projects/factory/discord/archive/sql.go#L50-L62).
